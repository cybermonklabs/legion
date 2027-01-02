//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	versionrows "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSurfaceTheWordsOfDocumentsInRows(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	database := storetest.Open(t)
	start := func(role string) *dispatchProcess {
		p := startTaggedRole(t, database, "surface-"+role, role, dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{"DISPATCH_PPROF_PORT": "0"}})
		p.waitHealthy(t)
		return p
	}
	api := start("api")
	start("rooms")
	api.createProject(t, "ROLE", "Roles")
	issue, _ := api.createIssueIn(t, "ROLE", "Words in rows", "The marlinspike lies in the locker.")
	save := func(name, content string) string {
		t.Helper()
		artifacts := "/api/v1/issues/" + issue + "/artifacts"
		upload := map[string]any{"name": name, "content": content}
		if base := api.uploadBase(t, artifacts, name); base != nil {
			upload["precondition"] = base
		}
		body, err := json.Marshal(upload)
		if err != nil {
			t.Fatal(err)
		}
		var answer struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(api.call(t, http.MethodPost, artifacts, string(body), http.StatusCreated), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Artifact.ID
	}
	state := func(when string) {
		t.Helper()
		rows, err := database.Pool.Query(testwait.Context(t), `
			select format('%s: version %s, rows of version %s under number %s, %s rows, of four words: %s', a.name, d.number, coalesce(d.words_version::text, 'none'), coalesce(d.words_no::text, 'none'),
			       (select count(*) from document_words w where w.no = d.words_no),
			       coalesce((select string_agg(w.word || ':' || w.places, ' ' order by w.word) from document_words w where w.no = d.words_no and w.word in ('marlinspik', 'sextant', 'belay', 'locker')), 'nothing'))
			  from document_search d join artifacts a on a.id = d.artifact_id
			 union all
			select format('rows of no document: %s', count(*)) from document_words w where not exists (select from document_search d where d.words_no = w.no)
			 order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		fmt.Println("SURFACE ==", when)
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			fmt.Println("SURFACE   ", line)
		}
	}
	until := func(what, sql string) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			var done bool
			if err := database.Pool.QueryRow(testwait.Context(t), sql).Scan(&done); err != nil {
				t.Fatal(err)
			}
			return what, done
		})
	}
	notes := save("notes.md", "# Notes\n\nThe marlinspike lies in the locker.\n")
	save("list.md", "# List\n\nA sextant and a marlinspike.\n")
	state("three documents, and no worker runs")
	worker := start("worker")
	const settled = `select not exists (select from document_search where words_version is distinct from number)`
	until("the first fill to end", settled)
	state("the worker has filled the table")
	save("notes.md", "# Notes\n\nThe marlinspike lies in the locker, beside the belaying pin.\n")
	until("the saved document to have its rows", settled)
	state("notes.md was saved again")
	empty := save("empty.md", "")
	until("the empty document to be settled", settled)
	state("empty.md was made and holds nothing")
	api.call(t, http.MethodDelete, "/api/v2/artifacts/"+empty, "", http.StatusNoContent)
	state("empty.md was removed through the API")
	api.call(t, http.MethodDelete, "/api/v2/artifacts/"+notes, "", http.StatusConflict)
	state("the API refused to remove notes.md, which holds writing")
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{versionrows.DeleteVersionsOf, `delete from document_search where artifact_id = $1`} {
		if _, err := tx.Exec(testwait.Context(t), statement, notes); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	state("the versions of notes.md were deleted by the statements of the route")
	for _, line := range strings.Split(worker.Output.String(), "\n") {
		if strings.Contains(line, "document_words") || strings.Contains(line, "version words") || strings.Contains(line, "in rows") {
			fmt.Println("SURFACE worker log:", line)
		}
	}
}
