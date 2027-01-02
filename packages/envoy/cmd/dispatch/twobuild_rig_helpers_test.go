//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const previousReferenceExcerptLease = "reference-excerpts"

func soloDatabase(t *testing.T, binary twoBuildExecutable) *store.Store {
	t.Helper()
	database := storetest.OpenBuilt(t, soloMigrationTemplate(t, binary))
	ctx := context.Background()
	var hasLegacyMark bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('owner_lock_legacy_mark') is not null`).Scan(&hasLegacyMark); err != nil {
		t.Fatalf("find the solo database's legacy owner lock mark: %v", err)
	}
	if hasLegacyMark {
		if _, err := database.Pool.Exec(ctx, `delete from owner_lock_legacy_mark`); err != nil {
			t.Fatalf("clear the solo database's legacy owner lock mark: %v", err)
		}
	}
	return database
}

func referenceIndexWakeEnv() map[string]string {
	env := referenceEnv()
	env[blockIndexWakeSetting] = "1"
	return env
}

func hasTable(t *testing.T, database *store.Store, table string) bool {
	t.Helper()
	var exists bool
	if err := database.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
		t.Fatalf("probe table %s: %v", table, err)
	}
	return exists
}

func holdIndexWorkerLeases(t *testing.T, label string, database *store.Store, processes ...*dispatchProcess) func() {
	t.Helper()
	release := holdWorkerLeases(t, label, database, append([]string{previousReferenceExcerptLease, docs.BlockIndexLease}, formsLeases...), processes...)
	return func() {
		release()
		wakeTwoBuildBlockIndex(t, database)
	}
}

func wakeTwoBuildBlockIndex(t *testing.T, database *store.Store) {
	t.Helper()
	notifyTwoBuildBlockIndex(testwait.Context(t), t, database)
}

func wakeTwoBuildBlockIndexUntil(t *testing.T, database *store.Store, what string, read func() (string, bool)) {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var woken time.Time
	testwait.Until(t, what, func() (string, bool) {
		if time.Since(woken) >= 100*time.Millisecond {
			notifyTwoBuildBlockIndex(reading, t, database)
			woken = time.Now()
		}
		return read()
	})
}

func notifyTwoBuildBlockIndex(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `select pg_notify('dispatch_test_block_index', '')`); err != nil {
		t.Fatalf("wake the block-index pass: %v", err)
	}
}

func together(t *testing.T, steps ...func()) {
	t.Helper()
	returned := make([]bool, len(steps))
	var running sync.WaitGroup
	for i, step := range steps {
		running.Go(func() {
			step()
			returned[i] = true
		})
	}
	running.Wait()
	if slices.Contains(returned, false) {
		t.FailNow()
	}
}

func createTwoBuildIssue(t *testing.T, p *dispatchProcess, project, title string) string {
	t.Helper()
	key, _ := p.createIssueIn(t, project, title, "")
	return key
}

type uploadedDoc struct {
	ID     string
	RefKey string
	Slug   string
}

func uploadBody(t *testing.T, p *dispatchProcess, ownerPath, name, content string) string {
	t.Helper()
	body := map[string]any{"name": name, "content": content}
	if base := p.uploadBase(t, ownerPath, name); base != nil {
		body["precondition"] = base
	}
	return jsonBody(t, body)
}

func decodeUpload(t *testing.T, issueKey, name string, answer httpAnswer) uploadedDoc {
	t.Helper()
	if answer.status != http.StatusCreated && answer.status != http.StatusOK {
		t.Fatalf("upload %s to %s: %s", name, issueKey, answer)
	}
	var decoded struct {
		Artifact struct {
			ID     string `json:"id"`
			RefKey string `json:"ref_key"`
			Slug   string `json:"slug"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &decoded); err != nil || decoded.Artifact.ID == "" {
		t.Fatalf("decode upload %s to %s: %v: %s", name, issueKey, err, answer.body)
	}
	return uploadedDoc{
		ID:     decoded.Artifact.ID,
		RefKey: decoded.Artifact.RefKey,
		Slug:   decoded.Artifact.Slug,
	}
}

func editDoc(t *testing.T, p *dispatchProcess, artifactID string, ops []map[string]any, summary string) int {
	t.Helper()
	return postEdit(t, p, artifactID, map[string]any{"ops": ops, "summary": summary}, summary)
}

func deleteFromDoc(t *testing.T, p *dispatchProcess, artifactID string, ops []map[string]any, summary string) int {
	t.Helper()
	precondition := map[string]string{"document": p.documentToken(t, artifactID)}
	return postEdit(t, p, artifactID, map[string]any{"ops": ops, "summary": summary, "precondition": precondition}, summary)
}

func postEdit(t *testing.T, p *dispatchProcess, artifactID string, body map[string]any, summary string) int {
	t.Helper()
	answer := p.call(t, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", jsonBody(t, body), http.StatusOK)
	return decodeEdit(t, artifactID, summary, answer)
}

func decodeEdit(t *testing.T, artifactID, summary string, answer []byte) int {
	t.Helper()
	var decoded struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if err := json.Unmarshal(answer, &decoded); err != nil || decoded.Version == nil || decoded.Version.Number == 0 {
		t.Fatalf("decode edit of %s (%s): %v: %s", artifactID, summary, err, answer)
	}
	return decoded.Version.Number
}

type orderedBlock struct {
	Position int
	ID       string
	Text     string
}

func readDocumentBlocks(t *testing.T, p *dispatchProcess, artifactID string) (map[string]orderedBlock, map[string]orderedBlock) {
	t.Helper()
	var document struct {
		Markdown string                `json:"markdown"`
		Blocks   []model.ArtifactBlock `json:"blocks"`
	}
	getJSON(t, p, "/api/v2/artifacts/"+artifactID+"?include=text,blocks", &document)
	byID := make(map[string]orderedBlock, len(document.Blocks))
	byText := make(map[string]orderedBlock, len(document.Blocks))
	for i, b := range document.Blocks {
		var slice string
		if b.From >= 0 && b.To <= len(document.Markdown) && b.From <= b.To {
			slice = document.Markdown[b.From:b.To]
		}
		ob := orderedBlock{Position: i, ID: b.ID, Text: slice}
		byID[b.ID] = ob
		if _, exists := byText[slice]; !exists {
			byText[slice] = ob
		}
	}
	return byID, byText
}
