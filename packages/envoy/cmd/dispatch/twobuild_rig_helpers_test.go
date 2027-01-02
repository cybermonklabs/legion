//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	workerLeaseNamespace int32 = 0x4C4F4F50

	previousReferenceExcerptLease = "reference-excerpts"
	previousRefsFormsLease        = "refs-forms-result"
	storeRefsFormsLease           = "refs-forms-store"
	decisionsRefsFormsLease       = "refs-forms-decisions"
	legacyRefsFormsLease          = "refs-forms"
)

const unlockWorkerLeases = `select bool_and(pg_advisory_unlock($1, hashtext(n))) from unnest($2::text[]) n`

var formsLeases = []string{docs.RefsFormsLease, previousRefsFormsLease, storeRefsFormsLease, decisionsRefsFormsLease, legacyRefsFormsLease}

type processOutputs []*dispatchProcess

func (o processOutputs) String() string {
	var out strings.Builder
	for i, p := range o {
		if p == nil {
			continue
		}
		if i > 0 {
			out.WriteString("\n---\n")
		}
		out.WriteString(p.Output.String())
	}
	return out.String()
}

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

func holdWorkerLeases(t *testing.T, label string, database *store.Store, leases []string, processes ...*dispatchProcess) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s: acquire a connection to hold worker leases: %v", label, err)
	}
	var taken []string
	defer func() {
		if len(taken) == len(leases) {
			return
		}
		if len(taken) == 0 {
			conn.Release()
			return
		}
		_ = duty.FreeSessionLock(conn, unlockWorkerLeases, workerLeaseNamespace, taken)
	}()
	for _, name := range leases {
		testwait.Until(t, fmt.Sprintf("%s: the %q lease to come free", label, name), func() (withOutput[string], bool) {
			var held bool
			if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
				workerLeaseNamespace, name).Scan(&held); err != nil {
				t.Fatalf("%s: take the %q lease: %v", label, name, err)
			}
			return readWith("pg_try_advisory_lock answered false: another session holds it", processOutputs(processes)), held
		})
		taken = append(taken, name)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := duty.FreeSessionLock(conn, unlockWorkerLeases, workerLeaseNamespace, leases); err != nil {
				t.Errorf("%s: free held worker leases: %v", label, err)
			}
		})
	}
	t.Cleanup(release)
	return release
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
	body := jsonBody(t, map[string]any{"ops": ops, "summary": summary})
	answer := p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", body, http.StatusOK)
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
	var textResp struct {
		Markdown string `json:"markdown"`
	}
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/text", &textResp)
	var blocks []model.ArtifactBlock
	getJSON(t, p, "/api/v1/artifacts/"+artifactID+"/blocks", &blocks)
	byID := make(map[string]orderedBlock, len(blocks))
	byText := make(map[string]orderedBlock, len(blocks))
	for i, b := range blocks {
		var slice string
		if b.From >= 0 && b.To <= len(textResp.Markdown) && b.From <= b.To {
			slice = textResp.Markdown[b.From:b.To]
		}
		ob := orderedBlock{Position: i, ID: b.ID, Text: slice}
		byID[b.ID] = ob
		if _, exists := byText[slice]; !exists {
			byText[slice] = ob
		}
	}
	return byID, byText
}
