package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// refuseIncompleteKeys makes database refuse each write that leaves a row without a complete protection key. The release
// that brings these checks starts on filled rows, and a link to a row that a migration stored before the keys existed is
// complete only then.
func refuseIncompleteKeys(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.FillKeys(t.Context(), testServerLogger(t)); err != nil {
		t.Fatalf("fill the stored keys: %v", err)
	}
	for _, table := range store.KeyedTablesForTest() {
		if name, complete, found := store.RowSecurityKeyCheck(store.RowSecurityClasses, table); found {
			seedExec(t, database, "the key check of "+table, "alter table "+table+" add constraint "+name+" check ("+complete+") not valid")
		}
	}
}

var requestKeysStamp = regexp.MustCompile(`(?s)create or replace function public\.request_keys_row_security_stamp\(\) returns trigger.*?\$\$;`)

// The row of a keyed request is stored before the request runs, so one that creates an issue names no item yet.
func TestAKeyedRequestThatCreatesAnIssueAlwaysHasAHome(t *testing.T) {
	t.Parallel()
	for _, owned := range []bool{true, false} {
		t.Run(fmt.Sprintf("the class has an owner=%t", owned), func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createTestIssue(t, handler, "KEYS", "Made without a key")
			if !owned {
				classes := maps.Clone(store.RowSecurityClasses)
				keys := classes["request_keys"]
				keys.Owner = ""
				classes["request_keys"] = keys
				rendered, err := store.RowSecuritySQL(classes, []string{"request_keys"})
				if err != nil {
					t.Fatal(err)
				}
				stamp := requestKeysStamp.FindString(rendered)
				if stamp == "" {
					t.Fatal("the rendered SQL holds no stamp of request_keys")
				}
				seedExec(t, database, "the stamp without an owner", stamp)
			}
			refuseIncompleteKeys(t, database)
			created := keyedRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "KEYS", "title": "Made under a key"}, "alice", "keyed-issue")
			if made := created.Code == http.StatusCreated; made != owned {
				t.Fatalf("the creation answered %d %s, want it made: %t", created.Code, created.Body.String(), owned)
			}
			if !owned {
				return
			}
			var project, owner string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(subject_project, ''), coalesce(owner, '') from request_keys
				where idempotency_key = 'keyed-issue'`).Scan(&project, &owner); err != nil {
				t.Fatal(err)
			}
			if project != "KEYS" || owner != "" {
				t.Errorf("the finished request belongs to project %q and owner %q, want the issue's project alone", project, owner)
			}
		})
	}
}

// A lens names its kind, a row that a migration stored before the keys existed.
func TestALensWrittenBeforeTheKeyFillIsCompleteAfterIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "LENS", "An issue with two lenses")
	invoke := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		return keyedRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/lenses",
			map[string]any{"on": "dispatch://" + issue + "/spec", "kind": "botec"}, "alice", key)
	}
	_, complete, found := store.RowSecurityKeyCheck(store.RowSecurityClasses, "graph_tuples")
	if !found {
		t.Fatal("graph_tuples has no key check")
	}
	incomplete := func() int64 {
		t.Helper()
		return countRows(t, database, "select count(*) from graph_tuples where from_kind = 'lens' and ("+complete+") is false")
	}

	requireTaken(t, "invoke a lens before the fill", invoke("lens-before-the-fill"), http.StatusCreated)
	if incomplete() == 0 {
		t.Fatal("every link of the first lens is complete before the fill, so this case shows nothing")
	}
	refuseIncompleteKeys(t, database)
	if got := incomplete(); got != 0 {
		t.Errorf("the fill left %d links of the first lens without complete keys", got)
	}

	second := invoke("lens-after-the-fill")
	requireTaken(t, "invoke a lens after the fill", second, http.StatusCreated)
	keyedReplaySameAnswer(t, second, invoke("lens-after-the-fill"), nil)
	if got := incomplete(); got != 0 {
		t.Errorf("the second lens has %d links without complete keys", got)
	}
}
