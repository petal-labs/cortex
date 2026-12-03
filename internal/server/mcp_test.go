package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	_ "github.com/mattn/go-sqlite3"

	ctxengine "github.com/petal-labs/cortex/v2/internal/context"
	"github.com/petal-labs/cortex/v2/internal/conversation"
	"github.com/petal-labs/cortex/v2/internal/embedding"
	"github.com/petal-labs/cortex/v2/internal/entity"
	"github.com/petal-labs/cortex/v2/internal/knowledge"
	"github.com/petal-labs/cortex/v2/internal/server/dto"
	"github.com/petal-labs/cortex/v2/internal/storage/sqlite"
	"github.com/petal-labs/cortex/v2/pkg/types"
)

// mockEmbeddingProvider implements embedding.Provider for testing.
type mockEmbeddingProvider struct {
	dimensions int
}

func (m *mockEmbeddingProvider) Embed(ctx context.Context, text string) ([]float32, error) {
	if text == "" {
		return nil, embedding.ErrEmptyInput
	}
	vec := make([]float32, m.dimensions)
	for i := range vec {
		vec[i] = float32(i) * 0.01
	}
	return vec, nil
}

func (m *mockEmbeddingProvider) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	results := make([][]float32, len(texts))
	for i, text := range texts {
		vec, err := m.Embed(ctx, text)
		if err != nil {
			return nil, err
		}
		results[i] = vec
	}
	return results, nil
}

func (m *mockEmbeddingProvider) Dimensions() int {
	return m.dimensions
}

func (m *mockEmbeddingProvider) Close() error {
	return nil
}

// testServer creates an MCP server with all engines for testing.
func testServer(t *testing.T, allowedNamespace string) *Server {
	t.Helper()

	// Create in-memory SQLite database
	db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=ON")
	if err != nil {
		t.Fatalf("failed to open database: %v", err)
	}

	// SQLite requires single connection for in-memory databases
	// to ensure all operations see the same data
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	// Create backend and run migrations
	backend := sqlite.NewWithDB(db)
	if err := backend.Migrate(context.Background()); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}

	// Create mock embedding provider
	emb := &mockEmbeddingProvider{dimensions: 384}

	// Create engines
	convEngine, err := conversation.NewEngine(backend, emb, nil)
	if err != nil {
		t.Fatalf("failed to create conversation engine: %v", err)
	}

	knowEngine, err := knowledge.NewEngine(backend, emb, nil)
	if err != nil {
		t.Fatalf("failed to create knowledge engine: %v", err)
	}

	ctxEngine, err := ctxengine.NewEngine(backend, nil)
	if err != nil {
		t.Fatalf("failed to create context engine: %v", err)
	}

	entityEngine, err := entity.NewEngine(backend, emb, nil)
	if err != nil {
		t.Fatalf("failed to create entity engine: %v", err)
	}

	// Create MCP server
	cfg := &Config{
		Name:             "cortex-test",
		Version:          "1.0.0-test",
		AllowedNamespace: allowedNamespace,
	}

	return New(cfg, convEngine, knowEngine, ctxEngine, entityEngine)
}

// makeToolRequest creates a mock CallToolRequest for testing.
func makeToolRequest(name string, args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      name,
			Arguments: args,
		},
	}
}

func TestServerCreation(t *testing.T) {
	srv := testServer(t, "")
	if srv == nil {
		t.Fatal("expected non-nil server")
	}
	if srv.mcp == nil {
		t.Error("expected non-nil MCP server")
	}
}

func TestNamespaceEnforcement(t *testing.T) {
	// Server with restricted namespace
	srv := testServer(t, "allowed-ns")

	tests := []struct {
		name      string
		namespace string
		wantErr   bool
	}{
		{"allowed namespace", "allowed-ns", false},
		{"different namespace", "other-ns", true},
		{"empty namespace", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := srv.checkNamespace(context.Background(), tt.namespace)
			if tt.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}

	// Server with no namespace restriction still rejects empty/whitespace namespaces
	openSrv := testServer(t, "")
	if err := openSrv.checkNamespace(context.Background(), "any-namespace"); err != nil {
		t.Errorf("open server should allow any non-empty namespace: %v", err)
	}
	if err := openSrv.checkNamespace(context.Background(), ""); err == nil {
		t.Error("open server must reject empty namespace")
	}
	if err := openSrv.checkNamespace(context.Background(), "   "); err == nil {
		t.Error("open server must reject whitespace-only namespace")
	}

	// Whitespace namespace rejected via MCP tool call even when unrestricted
	res, err := openSrv.handleConversationAppend(context.Background(), makeToolRequest("conversation_append", map[string]any{
		"namespace": "   ",
		"thread_id": "t1",
		"role":      "user",
		"content":   "hello",
	}))
	if err != nil {
		t.Fatalf("unexpected handler error: %v", err)
	}
	if !res.IsError {
		t.Error("expected tool error for whitespace namespace")
	}
}

func TestAllowedNamespacesListAndPrecedence(t *testing.T) {
	newWithCfg := func(cfg *Config) *Server {
		base := testServer(t, "")
		return New(cfg, base.conversation, base.knowledge, base.context, base.entity)
	}

	t.Run("enforces AllowedNamespaces allowlist", func(t *testing.T) {
		srv := newWithCfg(&Config{
			Name:              "cortex-test",
			Version:           "1.0.0",
			AllowedNamespaces: []string{"ns-a", "ns-b"},
		})

		for _, ns := range []string{"ns-a", "ns-b"} {
			res, err := srv.handleConversationAppend(context.Background(), makeToolRequest("conversation_append", map[string]any{
				"namespace": ns,
				"thread_id": "t1-" + ns,
				"role":      "user",
				"content":   "hello " + ns,
			}))
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", ns, err)
			}
			if res.IsError {
				t.Errorf("expected %s to be allowed, got error: %s", ns, getTextContent(res))
			}
		}

		res, err := srv.handleConversationAppend(context.Background(), makeToolRequest("conversation_append", map[string]any{
			"namespace": "ns-c",
			"thread_id": "t1-ns-c",
			"role":      "user",
			"content":   "blocked",
		}))
		if err != nil {
			t.Fatalf("unexpected error for ns-c: %v", err)
		}
		if !res.IsError {
			t.Error("expected ns-c to be rejected")
		}
	})

	t.Run("single AllowedNamespace overrides AllowedNamespaces", func(t *testing.T) {
		srv := newWithCfg(&Config{
			Name:              "cortex-test",
			Version:           "1.0.0",
			AllowedNamespace:  "ns-a",
			AllowedNamespaces: []string{"ns-b", "ns-c"},
		})

		if err := srv.checkNamespace(context.Background(), "ns-a"); err != nil {
			t.Errorf("expected ns-a to be allowed when AllowedNamespace is set, got %v", err)
		}
		if err := srv.checkNamespace(context.Background(), "ns-b"); err == nil {
			t.Error("expected ns-b to be rejected when single AllowedNamespace overrides AllowedNamespaces")
		}
	})
}

func TestSSESecurityMiddlewareAndTimeouts(t *testing.T) {
	srv := testServer(t, "")

	t.Run("default bind address and HTTP timeouts", func(t *testing.T) {
		httpSrv := srv.NewSSEHTTPServer("")
		if httpSrv.Addr != "127.0.0.1:9810" {
			t.Errorf("expected default SSE addr 127.0.0.1:9810, got %q", httpSrv.Addr)
		}
		if httpSrv.ReadHeaderTimeout <= 0 {
			t.Errorf("expected positive ReadHeaderTimeout, got %v", httpSrv.ReadHeaderTimeout)
		}
		if httpSrv.IdleTimeout <= 0 {
			t.Errorf("expected positive IdleTimeout, got %v", httpSrv.IdleTimeout)
		}
	})

	// Use a simple downstream stub that mimics mcp-go emitting Access-Control-Allow-Origin: *
	downstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	handler := sseSecurityMiddleware("127.0.0.1:9810", downstream)

	t.Run("rejects cross-origin request with 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9810/sse", nil)
		req.Host = "127.0.0.1:9810"
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for cross-origin request, got %d", rec.Code)
		}
	})

	t.Run("rejects invalid Host header (DNS rebinding) with 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://evil.example:9810/sse", nil)
		req.Host = "evil.example:9810"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for invalid Host header, got %d", rec.Code)
		}
	})

	t.Run("allows valid local request without Origin and strips wildcard CORS", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9810/sse", nil)
		req.Host = "127.0.0.1:9810"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for valid local request, got %d", rec.Code)
		}
		if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
			t.Errorf("expected Access-Control-Allow-Origin to be stripped, got %q", acao)
		}
	})

	t.Run("allows valid localhost Origin and reflects origin instead of wildcard", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:9810/message", nil)
		req.Host = "localhost:9810"
		req.Header.Set("Origin", "http://localhost:3000")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for valid localhost Origin, got %d", rec.Code)
		}
		if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "http://localhost:3000" {
			t.Errorf("expected Access-Control-Allow-Origin to reflect localhost origin, got %q", acao)
		}
	})
}

func TestConversationAppend(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	req := makeToolRequest("conversation_append", map[string]any{
		"namespace": "test-ns",
		"thread_id": "thread-1",
		"role":      "user",
		"content":   "Hello, world!",
	})

	result, err := srv.handleConversationAppend(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(result))
	}

	// Verify message was appended
	histReq := makeToolRequest("conversation_history", map[string]any{
		"namespace": "test-ns",
		"thread_id": "thread-1",
	})

	histResult, err := srv.handleConversationHistory(ctx, histReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if histResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(histResult))
	}

	// Parse result and verify
	var histData struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(getTextContent(histResult)), &histData); err != nil {
		t.Fatalf("failed to parse history result: %v", err)
	}
	if len(histData.Messages) == 0 {
		t.Error("expected at least one message in history")
	}
}

func TestConversationSearch(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// First append some messages
	for i, content := range []string{
		"Machine learning is fascinating",
		"Neural networks can solve complex problems",
		"Deep learning requires lots of data",
	} {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		req := makeToolRequest("conversation_append", map[string]any{
			"namespace": "test-ns",
			"thread_id": "ml-thread",
			"role":      role,
			"content":   content,
		})
		if _, err := srv.handleConversationAppend(ctx, req); err != nil {
			t.Fatalf("failed to append message: %v", err)
		}
	}

	// Search for messages
	searchReq := makeToolRequest("conversation_search", map[string]any{
		"namespace": "test-ns",
		"query":     "neural networks AI",
		"top_k":     float64(5),
	})

	result, err := srv.handleConversationSearch(ctx, searchReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(result))
	}
}

func TestConversationSummarize(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Add messages to create a thread
	for i := 0; i < 5; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		req := makeToolRequest("conversation_append", map[string]any{
			"namespace": "test-ns",
			"thread_id": "summ-thread",
			"role":      role,
			"content":   "Test message content",
		})
		if _, err := srv.handleConversationAppend(ctx, req); err != nil {
			t.Fatalf("failed to append message: %v", err)
		}
	}

	// Try to summarize - should fail because no summarizer is configured
	summReq := makeToolRequest("conversation_summarize", map[string]any{
		"namespace":   "test-ns",
		"thread_id":   "summ-thread",
		"keep_recent": float64(2),
	})

	result, err := srv.handleConversationSummarize(ctx, summReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should return a tool error because no summarizer is set
	if !result.IsError {
		t.Error("expected tool error when no summarizer is configured")
	}

	// The error message should indicate summarizer is not set
	errorText := getTextContent(result)
	if errorText == "" {
		t.Error("expected error message in result")
	}
}

func TestKnowledgeIngestAndSearch(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Create a collection first
	collReq := makeToolRequest("knowledge_collections", map[string]any{
		"namespace": "test-ns",
		"action":    "create",
		"name":      "docs",
	})

	collResult, err := srv.handleKnowledgeCollections(ctx, collReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if collResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(collResult))
	}

	// Parse collection ID
	var collData struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(getTextContent(collResult)), &collData); err != nil {
		t.Fatalf("failed to parse collection result: %v", err)
	}

	// Ingest a document
	ingestReq := makeToolRequest("knowledge_ingest", map[string]any{
		"namespace":     "test-ns",
		"collection_id": collData.ID,
		"content":       "Golang is a statically typed, compiled programming language designed at Google.",
		"title":         "Introduction to Go",
	})

	ingestResult, err := srv.handleKnowledgeIngest(ctx, ingestReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ingestResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(ingestResult))
	}

	// Search the knowledge base
	searchReq := makeToolRequest("knowledge_search", map[string]any{
		"namespace": "test-ns",
		"query":     "Go programming language",
		"top_k":     float64(5),
	})

	searchResult, err := srv.handleKnowledgeSearch(ctx, searchReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if searchResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(searchResult))
	}
}

func TestKnowledgeCollections(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Create a collection
	createReq := makeToolRequest("knowledge_collections", map[string]any{
		"namespace":   "test-ns",
		"action":      "create",
		"name":        "test-collection",
		"description": "A test collection",
	})

	createResult, err := srv.handleKnowledgeCollections(ctx, createReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if createResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(createResult))
	}

	// Parse collection ID
	var collData struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(getTextContent(createResult)), &collData); err != nil {
		t.Fatalf("failed to parse collection result: %v", err)
	}

	// List collections
	listReq := makeToolRequest("knowledge_collections", map[string]any{
		"namespace": "test-ns",
		"action":    "list",
	})

	listResult, err := srv.handleKnowledgeCollections(ctx, listReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if listResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(listResult))
	}

	// Delete collection
	deleteReq := makeToolRequest("knowledge_collections", map[string]any{
		"namespace":     "test-ns",
		"action":        "delete",
		"collection_id": collData.ID,
	})

	deleteResult, err := srv.handleKnowledgeCollections(ctx, deleteReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deleteResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(deleteResult))
	}
}

func TestKnowledgeBulkIngest(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Create a collection first
	collReq := makeToolRequest("knowledge_collections", map[string]any{
		"namespace": "test-ns",
		"action":    "create",
		"name":      "bulk-test-collection",
	})

	collResult, err := srv.handleKnowledgeCollections(ctx, collReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var collData struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(getTextContent(collResult)), &collData); err != nil {
		t.Fatalf("failed to parse collection result: %v", err)
	}

	// Bulk ingest multiple documents
	bulkReq := makeToolRequest("knowledge_bulk_ingest", map[string]any{
		"namespace":     "test-ns",
		"collection_id": collData.ID,
		"documents": []any{
			map[string]any{
				"content": "First document about machine learning and neural networks.",
				"title":   "ML Basics",
				"source":  "test://doc1",
			},
			map[string]any{
				"content": "Second document about database optimization techniques.",
				"title":   "DB Optimization",
			},
			map[string]any{
				"content":  "Third document covering API design patterns and best practices.",
				"title":    "API Design",
				"metadata": map[string]any{"topic": "api"},
			},
		},
		"concurrency": float64(2),
	})

	bulkResult, err := srv.handleKnowledgeBulkIngest(ctx, bulkReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if bulkResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(bulkResult))
	}

	// Parse result
	var result struct {
		TotalDocuments int `json:"total_documents"`
		Succeeded      int `json:"succeeded"`
		Failed         int `json:"failed"`
		TotalChunks    int `json:"total_chunks"`
	}
	if err := json.Unmarshal([]byte(getTextContent(bulkResult)), &result); err != nil {
		t.Fatalf("failed to parse bulk result: %v", err)
	}

	if result.TotalDocuments != 3 {
		t.Errorf("expected 3 total documents, got %d", result.TotalDocuments)
	}
	if result.Succeeded != 3 {
		t.Errorf("expected 3 succeeded, got %d", result.Succeeded)
	}
	if result.Failed != 0 {
		t.Errorf("expected 0 failed, got %d", result.Failed)
	}
	if result.TotalChunks == 0 {
		t.Error("expected at least some chunks")
	}
}

func TestContextSetAndGet(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Set a context value
	setReq := makeToolRequest("context_set", map[string]any{
		"namespace": "test-ns",
		"key":       "user_prefs",
		"value":     map[string]any{"theme": "dark", "language": "en"},
	})

	setResult, err := srv.handleContextSet(ctx, setReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if setResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(setResult))
	}

	// Get the context value
	getReq := makeToolRequest("context_get", map[string]any{
		"namespace": "test-ns",
		"key":       "user_prefs",
	})

	getResult, err := srv.handleContextGet(ctx, getReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if getResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(getResult))
	}

	// Verify the value
	var getData struct {
		Value  map[string]any `json:"value"`
		Exists bool           `json:"exists"`
	}
	if err := json.Unmarshal([]byte(getTextContent(getResult)), &getData); err != nil {
		t.Fatalf("failed to parse get result: %v", err)
	}
	if !getData.Exists {
		t.Error("expected context value to exist")
	}
	if getData.Value["theme"] != "dark" {
		t.Errorf("expected theme=dark, got %v", getData.Value["theme"])
	}
}

func TestContextMerge(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Set initial value
	setReq := makeToolRequest("context_set", map[string]any{
		"namespace": "test-ns",
		"key":       "config",
		"value":     map[string]any{"a": 1, "b": 2},
	})

	if _, err := srv.handleContextSet(ctx, setReq); err != nil {
		t.Fatalf("failed to set initial value: %v", err)
	}

	// Merge additional value
	mergeReq := makeToolRequest("context_merge", map[string]any{
		"namespace": "test-ns",
		"key":       "config",
		"value":     map[string]any{"c": 3},
		"strategy":  "deep_merge",
	})

	mergeResult, err := srv.handleContextMerge(ctx, mergeReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mergeResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(mergeResult))
	}

	// Verify merged value
	getReq := makeToolRequest("context_get", map[string]any{
		"namespace": "test-ns",
		"key":       "config",
	})

	getResult, err := srv.handleContextGet(ctx, getReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var getData struct {
		Value map[string]any `json:"value"`
	}
	if err := json.Unmarshal([]byte(getTextContent(getResult)), &getData); err != nil {
		t.Fatalf("failed to parse get result: %v", err)
	}

	// Should have all three keys
	if len(getData.Value) != 3 {
		t.Errorf("expected 3 keys after merge, got %d", len(getData.Value))
	}
}

func TestContextList(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Set multiple context values
	for _, key := range []string{"user:name", "user:email", "settings:theme"} {
		setReq := makeToolRequest("context_set", map[string]any{
			"namespace": "test-ns",
			"key":       key,
			"value":     "test-value",
		})
		if _, err := srv.handleContextSet(ctx, setReq); err != nil {
			t.Fatalf("failed to set context: %v", err)
		}
	}

	// List all keys
	listReq := makeToolRequest("context_list", map[string]any{
		"namespace": "test-ns",
	})

	listResult, err := srv.handleContextList(ctx, listReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if listResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(listResult))
	}

	// List with prefix filter
	prefixReq := makeToolRequest("context_list", map[string]any{
		"namespace": "test-ns",
		"prefix":    "user:",
	})

	prefixResult, err := srv.handleContextList(ctx, prefixReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prefixResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(prefixResult))
	}
}

func TestContextHistory(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Set a context value multiple times to create history
	for i := 1; i <= 3; i++ {
		setReq := makeToolRequest("context_set", map[string]any{
			"namespace": "test-ns",
			"key":       "versioned-key",
			"value":     map[string]any{"version": i},
		})
		_, err := srv.handleContextSet(ctx, setReq)
		if err != nil {
			t.Fatalf("failed to set context: %v", err)
		}
	}

	// Get history
	historyReq := makeToolRequest("context_history", map[string]any{
		"namespace": "test-ns",
		"key":       "versioned-key",
	})

	historyResult, err := srv.handleContextHistory(ctx, historyReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if historyResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(historyResult))
	}

	// Verify result contains history
	content := getTextContent(historyResult)
	if content == "" {
		t.Error("expected non-empty history result")
	}
}

func TestContextHistoryWithRunID(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Set context values with run_id
	for i := 1; i <= 2; i++ {
		setReq := makeToolRequest("context_set", map[string]any{
			"namespace": "test-ns",
			"key":       "run-scoped-key",
			"value":     map[string]any{"iteration": i},
			"run_id":    "run-123",
		})
		_, err := srv.handleContextSet(ctx, setReq)
		if err != nil {
			t.Fatalf("failed to set context: %v", err)
		}
	}

	// Get history for specific run
	historyReq := makeToolRequest("context_history", map[string]any{
		"namespace": "test-ns",
		"key":       "run-scoped-key",
		"run_id":    "run-123",
	})

	historyResult, err := srv.handleContextHistory(ctx, historyReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if historyResult.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(historyResult))
	}
}

func TestEntityQuery(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// First, add some conversation with entity mentions
	req := makeToolRequest("conversation_append", map[string]any{
		"namespace": "test-ns",
		"thread_id": "entity-thread",
		"role":      "user",
		"content":   "I met John Smith at Google headquarters in Mountain View.",
	})

	if _, err := srv.handleConversationAppend(ctx, req); err != nil {
		t.Fatalf("failed to append message: %v", err)
	}

	// Query for an entity (may not find it since extraction is async)
	queryReq := makeToolRequest("entity_query", map[string]any{
		"namespace": "test-ns",
		"name":      "John Smith",
	})

	// This may return "not found" which is ok for this test
	result, err := srv.handleEntityQuery(ctx, queryReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Result could be error (not found) or success
	_ = result
}

func TestEntitySearch(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Search for entities (empty namespace should return empty results)
	searchReq := makeToolRequest("entity_search", map[string]any{
		"namespace": "test-ns",
		"query":     "software engineer",
		"top_k":     float64(10),
	})

	result, err := srv.handleEntitySearch(ctx, searchReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(result))
	}
}

func TestEntityList(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// List entities (empty namespace should return empty results)
	listReq := makeToolRequest("entity_list", map[string]any{
		"namespace": "test-ns",
		"sort_by":   "mention_count",
		"limit":     float64(50),
	})

	result, err := srv.handleEntityList(ctx, listReq)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Errorf("unexpected tool error: %v", getTextContent(result))
	}
}

func TestNamespaceRestriction(t *testing.T) {
	srv := testServer(t, "allowed-namespace")
	ctx := context.Background()

	// Try to append with wrong namespace
	req := makeToolRequest("conversation_append", map[string]any{
		"namespace": "wrong-namespace",
		"thread_id": "thread-1",
		"role":      "user",
		"content":   "Hello",
	})

	result, err := srv.handleConversationAppend(ctx, req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should be an error result (namespace not allowed)
	if !result.IsError {
		t.Error("expected error for wrong namespace")
	}

	// Try with correct namespace
	reqCorrect := makeToolRequest("conversation_append", map[string]any{
		"namespace": "allowed-namespace",
		"thread_id": "thread-1",
		"role":      "user",
		"content":   "Hello",
	})
	result, err = srv.handleConversationAppend(ctx, reqCorrect)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Errorf("unexpected tool error for allowed namespace: %v", getTextContent(result))
	}
}

func TestMapEntityType(t *testing.T) {
	tests := []struct {
		input    string
		expected string
		ok       bool
	}{
		{"person", "person", true},
		{"PERSON", "person", true},
		{"organization", "organization", true},
		{"Organization", "organization", true},
		{"product", "product", true},
		{"location", "location", true},
		{"concept", "concept", true},
		{"event", "event", true}, // real type, no longer remapped to concept
		{"other", "other", true}, // real type, no longer remapped to product
		{"unknown", "", false},   // rejected, no longer remapped to product
		{"", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result, ok := mapEntityType(tt.input)
			if ok != tt.ok {
				t.Errorf("mapEntityType(%q) ok = %v, want %v", tt.input, ok, tt.ok)
			}
			if string(result) != tt.expected {
				t.Errorf("mapEntityType(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestParseEntityTypeArg(t *testing.T) {
	t.Run("absent returns nil", func(t *testing.T) {
		got, errResult := parseEntityTypeArg(map[string]any{})
		if errResult != nil {
			t.Fatalf("unexpected error: %s", getTextContent(errResult))
		}
		if got != nil {
			t.Errorf("expected nil type, got %v", *got)
		}
	})

	t.Run("event accepted", func(t *testing.T) {
		got, errResult := parseEntityTypeArg(map[string]any{"type": "event"})
		if errResult != nil {
			t.Fatalf("unexpected error: %s", getTextContent(errResult))
		}
		if got == nil || *got != "event" {
			t.Errorf("expected event, got %v", got)
		}
	})

	t.Run("unsupported value rejected", func(t *testing.T) {
		_, errResult := parseEntityTypeArg(map[string]any{"type": "bogus"})
		if errResult == nil {
			t.Fatal("expected error for unsupported type, got nil")
		}
		msg := getTextContent(errResult)
		if !strings.Contains(msg, "unsupported value") || !strings.Contains(msg, "bogus") {
			t.Errorf("expected clear unsupported-value message, got: %s", msg)
		}
	})

	t.Run("wrong type rejected", func(t *testing.T) {
		_, errResult := parseEntityTypeArg(map[string]any{"type": 123})
		if errResult == nil {
			t.Fatal("expected error for non-string type, got nil")
		}
	})
}

// TestEntitySearchTypeFilterNotRemapped verifies end to end that filtering
// by "event"/"other" matches only entities of that exact type — the old
// code silently remapped event→concept and other→product.
func TestEntitySearchTypeFilterNotRemapped(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Create one entity of each type directly through the engine.
	for _, name := range []string{"ev-1", "ot-1", "pr-1", "co-1"} {
		typ := map[string]types.EntityType{
			"ev-1": "event",
			"ot-1": "other",
			"pr-1": "product",
			"co-1": "concept",
		}[name]
		if _, err := srv.entity.Create(ctx, "test-ns", name, typ, nil); err != nil {
			t.Fatalf("failed to create %s: %v", name, err)
		}
	}

	list := func(typeArg string) []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} {
		t.Helper()
		result, err := srv.handleEntityList(ctx, makeToolRequest("entity_list", map[string]any{
			"namespace": "test-ns",
			"type":      typeArg,
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if result.IsError {
			t.Fatalf("unexpected tool error: %s", getTextContent(result))
		}
		var resp struct {
			Entities []struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"entities"`
		}
		if err := json.Unmarshal([]byte(getTextContent(result)), &resp); err != nil {
			t.Fatalf("failed to parse result: %v", err)
		}
		return resp.Entities
	}

	if ents := list("event"); len(ents) != 1 || ents[0].Name != "ev-1" || ents[0].Type != "event" {
		t.Errorf("event filter: expected exactly [ev-1/event], got %+v", ents)
	}
	if ents := list("other"); len(ents) != 1 || ents[0].Name != "ot-1" || ents[0].Type != "other" {
		t.Errorf("other filter: expected exactly [ot-1/other], got %+v", ents)
	}
	// The old bug: product filter would have returned ot-1 (remapped other).
	if ents := list("product"); len(ents) != 1 || ents[0].Name != "pr-1" {
		t.Errorf("product filter: expected exactly [pr-1], got %+v", ents)
	}
	// The old bug: concept filter would have returned ev-1 (remapped event).
	if ents := list("concept"); len(ents) != 1 || ents[0].Name != "co-1" {
		t.Errorf("concept filter: expected exactly [co-1], got %+v", ents)
	}
}

func TestToStringMap(t *testing.T) {
	t.Run("string values accepted", func(t *testing.T) {
		input := map[string]any{"a": "hello", "b": "world"}
		result, errResult := toStringMap(input, "metadata")
		if errResult != nil {
			t.Fatalf("unexpected error: %s", getTextContent(errResult))
		}
		if result["a"] != "hello" || result["b"] != "world" {
			t.Errorf("expected strings preserved, got %v", result)
		}
	})

	t.Run("empty map accepted", func(t *testing.T) {
		result, errResult := toStringMap(map[string]any{}, "metadata")
		if errResult != nil {
			t.Fatalf("unexpected error: %s", getTextContent(errResult))
		}
		if len(result) != 0 {
			t.Errorf("expected empty result, got %v", result)
		}
	})

	rejections := []struct {
		name  string
		value any
	}{
		{"number value", float64(3)},
		{"bool value", true},
		{"array value", []any{"a"}},
		{"object value", map[string]any{"x": "y"}},
		{"null value", nil},
	}
	for _, tc := range rejections {
		t.Run(tc.name+" rejected", func(t *testing.T) {
			_, errResult := toStringMap(map[string]any{"count": tc.value}, "metadata")
			if errResult == nil {
				t.Fatal("expected rejection for non-string value, got nil")
			}
			msg := getTextContent(errResult)
			for _, want := range []string{
				`"metadata" values must be strings`, `"count"`,
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("expected %q in message, got: %s", want, msg)
				}
			}
		})
	}
}

// TestMetadataRejectsNonStringValues verifies end to end that ingest paths
// reject a non-string metadata value with an actionable error instead of
// silently stringifying it ({"count":3} previously became {"count":"3"}).
func TestMetadataRejectsNonStringValues(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	t.Run("conversation_append", func(t *testing.T) {
		result, err := srv.handleConversationAppend(ctx, makeToolRequest("conversation_append", map[string]any{
			"namespace": "test-ns",
			"thread_id": "thread-1",
			"role":      "user",
			"content":   "hi",
			"metadata":  map[string]any{"count": float64(3)},
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !result.IsError {
			t.Fatal("expected error result for number metadata value")
		}
		if msg := getTextContent(result); !strings.Contains(msg, "must be strings") {
			t.Errorf("expected string-only message, got: %s", msg)
		}
	})

	t.Run("knowledge_bulk_ingest per-document context", func(t *testing.T) {
		result, err := srv.handleKnowledgeBulkIngest(ctx, makeToolRequest("knowledge_bulk_ingest", map[string]any{
			"namespace":     "test-ns",
			"collection_id": "col",
			"documents": []any{
				map[string]any{"content": "ok doc", "metadata": map[string]any{"src": "web"}},
				map[string]any{"content": "bad doc", "metadata": map[string]any{"count": float64(3)}},
			},
		}))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !result.IsError {
			t.Fatal("expected error result")
		}
		if msg := getTextContent(result); !strings.Contains(msg, "document 1") || !strings.Contains(msg, "must be strings") {
			t.Errorf("expected per-document message, got: %s", msg)
		}
	})
}

// TestMetadataStringRoundTrip verifies string metadata still round-trips
// and filters still match on exact string equality.
func TestMetadataStringRoundTrip(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Create the collection first.
	created, err := srv.handleKnowledgeCollections(ctx, makeToolRequest("knowledge_collections", map[string]any{
		"namespace": "test-ns",
		"action":    "create",
		"name":      "meta-test",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if created.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(created))
	}
	var col struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(getTextContent(created)), &col); err != nil {
		t.Fatalf("parse collection: %v", err)
	}

	// Ingest with string-only metadata, including a number sent as string.
	ingest, err := srv.handleKnowledgeIngest(ctx, makeToolRequest("knowledge_ingest", map[string]any{
		"namespace":     "test-ns",
		"collection_id": col.ID,
		"content":       "Some document content about testing metadata filters.",
		"metadata":      map[string]any{"count": "3", "src": "web"},
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ingest.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(ingest))
	}

	// Filter with the same string values — must match.
	search, err := srv.handleKnowledgeSearch(ctx, makeToolRequest("knowledge_search", map[string]any{
		"namespace": "test-ns",
		"query":     "metadata filters",
		"filters":   map[string]any{"count": "3"},
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if search.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(search))
	}

	var resp struct {
		TotalFound int `json:"total_found"`
	}
	if err := json.Unmarshal([]byte(getTextContent(search)), &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if resp.TotalFound != 1 {
		t.Errorf("expected filter to match the ingested chunk, got total_found=%d", resp.TotalFound)
	}
}

func TestParseChunkConfig(t *testing.T) {
	input := map[string]any{
		"strategy":   "recursive",
		"max_tokens": float64(500),
		"overlap":    float64(50),
	}

	cfg := parseChunkConfig(input)
	if cfg.Strategy != "recursive" {
		t.Errorf("expected strategy=recursive, got %s", cfg.Strategy)
	}
	if cfg.MaxTokens != 500 {
		t.Errorf("expected max_tokens=500, got %d", cfg.MaxTokens)
	}
	if cfg.Overlap != 50 {
		t.Errorf("expected overlap=50, got %d", cfg.Overlap)
	}
}

// getTextContent extracts text content from a tool result.
func getTextContent(result *mcp.CallToolResult) string {
	if result == nil || len(result.Content) == 0 {
		return ""
	}
	for _, c := range result.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

func TestToolErrorSanitizesInternalErrors(t *testing.T) {
	// A non-sentinel error (e.g. a raw DB error) should be sanitized.
	result, _ := toolError(fmt.Errorf("pq: connection refused at postgres://internal:5432"))

	if !result.IsError {
		t.Fatal("expected error result")
	}
	msg := getTextContent(result)
	if strings.Contains(msg, "postgres://") || strings.Contains(msg, "connection refused") {
		t.Errorf("internal error details leaked to client: %s", msg)
	}
	if !strings.Contains(msg, "internal server error") {
		t.Errorf("expected sanitized message, got: %s", msg)
	}
}

func TestToolErrorExposesClientErrors(t *testing.T) {
	// Known sentinel errors should be exposed as-is.
	result, _ := toolError(knowledge.ErrCollectionNotFound)

	if !result.IsError {
		t.Fatal("expected error result")
	}
	msg := getTextContent(result)
	if !strings.Contains(msg, "collection not found") {
		t.Errorf("expected client error message, got: %s", msg)
	}
}

func TestOptIntWrongType(t *testing.T) {
	args := map[string]any{"top_k": "5"} // string instead of number
	_, errResult := optInt(args, "top_k", 0)
	if errResult == nil {
		t.Fatal("expected error for string where number required")
	}
	if !strings.Contains(getTextContent(errResult), "must be a number") {
		t.Errorf("expected 'must be a number' in error, got: %s", getTextContent(errResult))
	}
}

func TestOptIntAbsent(t *testing.T) {
	args := map[string]any{}
	val, errResult := optInt(args, "top_k", 42)
	if errResult != nil {
		t.Fatalf("expected no error when absent, got: %s", getTextContent(errResult))
	}
	if val != 42 {
		t.Errorf("expected default 42, got %d", val)
	}
}

func TestOptStringPtrWrongType(t *testing.T) {
	args := map[string]any{"run_id": 123} // number instead of string
	_, errResult := optStringPtr(args, "run_id")
	if errResult == nil {
		t.Fatal("expected error for number where string required")
	}
}

func TestOptBoolWrongType(t *testing.T) {
	args := map[string]any{"include_summary": "yes"} // string instead of bool
	_, errResult := optBool(args, "include_summary", false)
	if errResult == nil {
		t.Fatal("expected error for string where boolean required")
	}
}

func TestValidateJSONIntPrecision(t *testing.T) {
	t.Run("small integers accepted", func(t *testing.T) {
		for _, v := range []any{float64(0), float64(42), float64(-12345), float64(1) * float64(1<<53)} {
			if errResult := validateJSONIntPrecision(v, "value"); errResult != nil {
				t.Errorf("expected %v accepted, got: %s", v, getTextContent(errResult))
			}
		}
	})

	t.Run("fractional floats accepted", func(t *testing.T) {
		for _, v := range []any{3.14, -0.5, 1e10 + 0.25} {
			if errResult := validateJSONIntPrecision(v, "value"); errResult != nil {
				t.Errorf("expected %v accepted, got: %s", v, getTextContent(errResult))
			}
		}
	})

	t.Run("integer above 2^53 rejected", func(t *testing.T) {
		// Above 2^53, float64 spacing is 2, so the smallest real decoded
		// value above the bound is 2^53+2. (2^53+1 literally cannot exist
		// in a float64 — it rounds to 2^53, which is accepted.)
		const twoPow53 = float64(1) * float64(1<<53)
		errResult := validateJSONIntPrecision(twoPow53+2, "value")
		if errResult == nil {
			t.Fatal("expected rejection for integer above 2^53")
		}
		msg := getTextContent(errResult)
		if !strings.Contains(msg, "exceeds 2^53") || !strings.Contains(msg, "as strings") {
			t.Errorf("expected actionable message, got: %s", msg)
		}
	})

	t.Run("large float magnitude rejected", func(t *testing.T) {
		// 1e20 is integer-valued in float64 — untrustworthy.
		if errResult := validateJSONIntPrecision(1e20, "value"); errResult == nil {
			t.Fatal("expected rejection for integer-valued 1e20")
		}
	})

	t.Run("nested map and array paths reported", func(t *testing.T) {
		const twoPow53 = float64(1) * float64(1<<53)
		v := map[string]any{
			"user": map[string]any{
				"ids": []any{float64(1), twoPow53, twoPow53 + 2},
			},
		}
		errResult := validateJSONIntPrecision(v, "value")
		if errResult == nil {
			t.Fatal("expected rejection for nested oversized integer")
		}
		msg := getTextContent(errResult)
		if !strings.Contains(msg, "value.user.ids[2]") {
			t.Errorf("expected precise path in message, got: %s", msg)
		}
	})

	t.Run("non-numeric types accepted", func(t *testing.T) {
		v := map[string]any{
			"name": "snowflake", "big": "9007199254740993",
			"ok": true, "nil": nil, "nested": []any{"a", 1.5},
		}
		if errResult := validateJSONIntPrecision(v, "value"); errResult != nil {
			t.Errorf("expected accepted, got: %s", getTextContent(errResult))
		}
	})
}

func TestParseExpectedVersion(t *testing.T) {
	t.Run("absent returns nil", func(t *testing.T) {
		got, errResult := parseExpectedVersion(map[string]any{})
		if errResult != nil {
			t.Fatalf("unexpected error: %s", getTextContent(errResult))
		}
		if got != nil {
			t.Errorf("expected nil, got %v", *got)
		}
	})

	t.Run("valid version", func(t *testing.T) {
		// JSON decoding yields float64 numbers; mirror that here.
		got, errResult := parseExpectedVersion(map[string]any{"expected_version": float64(7)})
		if errResult != nil {
			t.Fatalf("unexpected error: %s", getTextContent(errResult))
		}
		if got == nil || *got != 7 {
			t.Errorf("expected 7, got %v", got)
		}
	})

	t.Run("zero and negative treated as absent", func(t *testing.T) {
		for _, v := range []any{float64(0), float64(-3)} {
			got, errResult := parseExpectedVersion(map[string]any{"expected_version": v})
			if errResult != nil {
				t.Fatalf("unexpected error: %s", getTextContent(errResult))
			}
			if got != nil {
				t.Errorf("expected nil for %v, got %v", v, *got)
			}
		}
	})

	t.Run("fractional rejected", func(t *testing.T) {
		_, errResult := parseExpectedVersion(map[string]any{"expected_version": 2.5})
		if errResult == nil {
			t.Fatal("expected rejection for fractional version")
		}
	})

	t.Run("above 2^53 rejected", func(t *testing.T) {
		_, errResult := parseExpectedVersion(map[string]any{"expected_version": float64(1)*float64(1<<53) + 2})
		if errResult == nil {
			t.Fatal("expected rejection for version above 2^53")
		}
	})

	t.Run("non-number rejected", func(t *testing.T) {
		_, errResult := parseExpectedVersion(map[string]any{"expected_version": "3"})
		if errResult == nil {
			t.Fatal("expected rejection for string version")
		}
	})
}

// TestContextSetRejectsPrecisionLoss verifies end to end that a context
// value containing an integer above 2^53 is rejected with a clear error
// instead of being silently stored with corrupted precision.
func TestContextSetRejectsPrecisionLoss(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	const twoPow53 = float64(1) * float64(1<<53)
	result, err := srv.handleContextSet(ctx, makeToolRequest("context_set", map[string]any{
		"namespace": "test-ns",
		"key":       "snowflake",
		"value":     map[string]any{"user_id": twoPow53 + 2},
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected error result for oversized integer")
	}
	msg := getTextContent(result)
	if !strings.Contains(msg, "exceeds 2^53") {
		t.Errorf("expected precision error, got: %s", msg)
	}
}

// TestContextSetRoundTripsExactIntegers verifies integers within the exact
// float64 range survive the full set/get round trip unchanged.
func TestContextSetRoundTripsExactIntegers(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	const exact = 9007199254740992 // 2^53, exactly representable
	if _, err := srv.handleContextSet(ctx, makeToolRequest("context_set", map[string]any{
		"namespace": "test-ns",
		"key":       "ids",
		"value":     map[string]any{"max": float64(exact), "neg": float64(-exact), "small": 123456789},
	})); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	result, err := srv.handleContextGet(ctx, makeToolRequest("context_get", map[string]any{
		"namespace": "test-ns",
		"key":       "ids",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(result))
	}

	var resp struct {
		Value struct {
			Max   float64 `json:"max"`
			Neg   float64 `json:"neg"`
			Small float64 `json:"small"`
		} `json:"value"`
	}
	if err := json.Unmarshal([]byte(getTextContent(result)), &resp); err != nil {
		t.Fatalf("failed to parse result: %v", err)
	}
	if resp.Value.Max != exact || resp.Value.Neg != -exact || resp.Value.Small != 123456789 {
		t.Errorf("round trip corrupted values: got %+v", resp.Value)
	}
}

// TestStructuredContentEmitted verifies tool responses carry both the JSON
// text fallback (backward compatible) and machine-checkable structured
// content matching the declared output schema shape.
func TestStructuredContentEmitted(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	result, err := srv.handleConversationAppend(ctx, makeToolRequest("conversation_append", map[string]any{
		"namespace": "test-ns",
		"thread_id": "thread-1",
		"role":      "user",
		"content":   "hello",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(result))
	}

	if result.StructuredContent == nil {
		t.Fatal("expected structuredContent on tool result")
	}
	structuredJSON, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("failed to marshal structuredContent: %v", err)
	}
	var probe struct {
		SchemaVersion int    `json:"schema_version"`
		ThreadID      string `json:"thread_id"`
	}
	if err := json.Unmarshal(structuredJSON, &probe); err != nil {
		t.Fatalf("structuredContent not an object: %v", err)
	}
	if probe.SchemaVersion != dto.SchemaVersion || probe.ThreadID != "thread-1" {
		t.Errorf("structuredContent mismatch: %+v", probe)
	}

	// The text fallback must carry the same payload shape.
	if err := json.Unmarshal([]byte(getTextContent(result)), &probe); err != nil {
		t.Fatalf("text fallback not valid JSON: %v", err)
	}
	if probe.SchemaVersion != dto.SchemaVersion || probe.ThreadID != "thread-1" {
		t.Errorf("text fallback mismatch: %+v", probe)
	}
}

func TestKnowledgeCollectionsGraphEnabled(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Default collection has graph_enabled=false.
	defRes, err := srv.handleKnowledgeCollections(ctx, makeToolRequest("knowledge_collections", map[string]any{
		"namespace": "test-ns",
		"action":    "create",
		"name":      "default-col",
	}))
	if err != nil {
		t.Fatalf("create default collection: %v", err)
	}
	if defRes.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(defRes))
	}
	var defCol struct {
		SchemaVersion int  `json:"schema_version"`
		GraphEnabled  bool `json:"graph_enabled"`
	}
	if err := json.Unmarshal([]byte(getTextContent(defRes)), &defCol); err != nil {
		t.Fatalf("unmarshal default col: %v", err)
	}
	if defCol.SchemaVersion != dto.SchemaVersion {
		t.Errorf("expected schema_version %d, got %d", dto.SchemaVersion, defCol.SchemaVersion)
	}
	if defCol.GraphEnabled {
		t.Error("expected default collection graph_enabled=false")
	}

	// Opt-in collection with graph_enabled=true.
	optRes, err := srv.handleKnowledgeCollections(ctx, makeToolRequest("knowledge_collections", map[string]any{
		"namespace":     "test-ns",
		"action":        "create",
		"name":          "graph-col",
		"graph_enabled": true,
	}))
	if err != nil {
		t.Fatalf("create graph collection: %v", err)
	}
	if optRes.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(optRes))
	}
	var optCol struct {
		ID           string `json:"id"`
		GraphEnabled bool   `json:"graph_enabled"`
	}
	if err := json.Unmarshal([]byte(getTextContent(optRes)), &optCol); err != nil {
		t.Fatalf("unmarshal graph col: %v", err)
	}
	if !optCol.GraphEnabled {
		t.Error("expected opt-in collection graph_enabled=true")
	}

	// Verify list reflects graph_enabled values.
	listRes, err := srv.handleKnowledgeCollections(ctx, makeToolRequest("knowledge_collections", map[string]any{
		"namespace": "test-ns",
		"action":    "list",
	}))
	if err != nil {
		t.Fatalf("list collections: %v", err)
	}
	var listData struct {
		Collections []struct {
			Name         string `json:"name"`
			GraphEnabled bool   `json:"graph_enabled"`
		} `json:"collections"`
	}
	if err := json.Unmarshal([]byte(getTextContent(listRes)), &listData); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	seen := map[string]bool{}
	for _, c := range listData.Collections {
		seen[c.Name] = c.GraphEnabled
	}
	if seen["default-col"] {
		t.Error("list: expected default-col graph_enabled=false")
	}
	if !seen["graph-col"] {
		t.Error("list: expected graph-col graph_enabled=true")
	}
}

func TestKnowledgeSearchGraphMode(t *testing.T) {
	srv := testServer(t, "")
	ctx := context.Background()

	// Create collection and ingest a document.
	colRes, err := srv.handleKnowledgeCollections(ctx, makeToolRequest("knowledge_collections", map[string]any{
		"namespace":     "test-ns",
		"action":        "create",
		"name":          "graph-docs",
		"graph_enabled": true,
	}))
	if err != nil || colRes.IsError {
		t.Fatalf("create collection failed: %v / %s", err, getTextContent(colRes))
	}
	var col struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(getTextContent(colRes)), &col); err != nil {
		t.Fatalf("unmarshal collection: %v", err)
	}

	ingRes, err := srv.handleKnowledgeIngest(ctx, makeToolRequest("knowledge_ingest", map[string]any{
		"namespace":     "test-ns",
		"collection_id": col.ID,
		"title":         "Checkout Service",
		"content":       "Checkout Gateway stores order state in PaymentsDB.",
	}))
	if err != nil || ingRes.IsError {
		t.Fatalf("ingest failed: %v / %s", err, getTextContent(ingRes))
	}

	// Invalid max_hops must be rejected with a tool error.
	for _, bad := range []float64{-1, 3} {
		badRes, err := srv.handleKnowledgeSearch(ctx, makeToolRequest("knowledge_search", map[string]any{
			"namespace":   "test-ns",
			"query":       "Checkout Gateway",
			"search_mode": "graph",
			"max_hops":    bad,
		}))
		if err != nil {
			t.Fatalf("unexpected error for max_hops=%v: %v", bad, err)
		}
		if !badRes.IsError {
			t.Errorf("expected tool error for invalid max_hops=%v, got success: %s", bad, getTextContent(badRes))
		}
	}

	// Valid graph search with include_graph_context=true.
	searchRes, err := srv.handleKnowledgeSearch(ctx, makeToolRequest("knowledge_search", map[string]any{
		"namespace":             "test-ns",
		"query":                 "Checkout Gateway",
		"search_mode":           "graph",
		"include_graph_context": true,
		"max_hops":              float64(2),
		"top_k":                 float64(5),
	}))
	if err != nil {
		t.Fatalf("handleKnowledgeSearch(graph): %v", err)
	}
	if searchRes.IsError {
		t.Fatalf("unexpected tool error: %s", getTextContent(searchRes))
	}

	var resp struct {
		SchemaVersion int               `json:"schema_version"`
		Results       []any             `json:"results"`
		GraphContext  *dto.GraphContext `json:"graph_context"`
	}
	if err := json.Unmarshal([]byte(getTextContent(searchRes)), &resp); err != nil {
		t.Fatalf("unmarshal search response: %v", err)
	}
	if resp.SchemaVersion != dto.SchemaVersion {
		t.Errorf("expected schema_version=%d, got %d", dto.SchemaVersion, resp.SchemaVersion)
	}
	if len(resp.Results) == 0 {
		t.Error("expected at least one result from graph search")
	}
	if resp.GraphContext == nil {
		t.Error("expected non-nil graph_context when include_graph_context=true")
	}
}
