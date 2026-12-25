//go:build twobuild

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testcheckout"
)

// previousSchemaWrites holds, for each table a contraction changes and leaves in the schema, one
// write that the previous release makes to it. The change that contracts a table adds its case.
var previousSchemaWrites = map[string]func(t *testing.T, previous *dispatchProcess, project string){
	"projects": func(t *testing.T, previous *dispatchProcess, _ string) {
		previous.createProject(t, "PREVW", "Written after the contraction")
	},
	"issues": func(t *testing.T, previous *dispatchProcess, project string) {
		previous.createIssueIn(t, project, "Written after the contraction", "It writes a document too.")
	},
	"artifacts": func(t *testing.T, previous *dispatchProcess, project string) {
		previous.createIssueIn(t, project, "Written after the contraction", "It writes a document too.")
	},
}

// The previous release serves beside this tree's migrations while a release rolls, and it serves
// them alone after a rollback.
func TestThePreviousReleaseServesTheSchemaOfThisTree(t *testing.T) {
	began := time.Now()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPairOn(t, storetest.Open(t)), build: build}
	t.Logf("this tree's schema is there after %s", time.Since(began))
	previous := b.startPrevious(t, nil)
	waitReadyz(t, previous)
	t.Logf("the build of %s is ready after %s", shortCommit(build.commit), time.Since(began))
	const project = "PREV"
	previous.createProject(t, project, "Written by the previous release")
	issue, _ := previous.createIssueIn(t, project, "Written by the previous release", "It writes a document too.")
	for _, page := range []string{
		"/", "/api/v1/projects", "/api/v1/issues?project=" + project, "/api/v1/issues/" + issue,
		"/api/v1/search?q=release", "/api/v1/inbox", "/api/v1/priorities",
	} {
		previous.call(t, http.MethodGet, page, "", http.StatusOK)
	}
	for _, table := range readContractedTables(t) {
		write, ok := previousSchemaWrites[table]
		if !ok {
			t.Fatalf("an added migration contracts the table %s, and previousSchemaWrites holds no write of the previous release to it: add one beside the migration", table)
		}
		write(t, previous, project)
		t.Logf("the build of %s wrote the contracted table %s", shortCommit(build.commit), table)
	}
	t.Logf("the reads and the writes are done after %s", time.Since(began))
}

func readContractedTables(t *testing.T) []string {
	t.Helper()
	exe := os.Getenv("DISPATCH_EDITED_MIGRATIONS")
	baseState := os.Getenv("DISPATCH_MIGRATIONS_BASE")
	if exe == "" || baseState == "" {
		return nil
	}
	pgbin := os.Getenv("PGBIN")
	if pgbin == "" {
		t.Fatal("DISPATCH_EDITED_MIGRATIONS is set without PGBIN")
	}
	root := os.Getenv("LEGION_TEST_CHECKOUT")
	if root == "" {
		root = testcheckout.RepositoryRoot(t)
	}
	cmd := exec.Command(exe, "--base-state", baseState, "--postgres", filepath.Join(pgbin, "postgres"), "--contractions")
	cmd.Dir = root
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("read contracted tables: %v: %s", err, strings.TrimSpace(errBuf.String()))
	}
	var report struct {
		Head struct {
			Tables map[string]json.RawMessage `json:"Tables"`
		} `json:"head"`
		Migrations []struct {
			Changes []struct {
				Table string `json:"table"`
			} `json:"changes"`
		} `json:"migrations"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("decode contracted tables: %v: %s", err, strings.TrimSpace(out.String()))
	}
	seen := map[string]bool{}
	var tables []string
	for _, migration := range report.Migrations {
		for _, change := range migration.Changes {
			if change.Table == "" || seen[change.Table] {
				continue
			}
			if _, stays := report.Head.Tables[change.Table]; !stays {
				continue
			}
			seen[change.Table] = true
			tables = append(tables, change.Table)
		}
	}
	slices.Sort(tables)
	if len(tables) > 0 {
		t.Logf("contracted staying tables: %s", strings.Join(tables, ", "))
	}
	return tables
}
