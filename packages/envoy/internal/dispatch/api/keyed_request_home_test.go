package api

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// refuseIncompleteKeys puts the checks of the next release on database. That release finds the key fill ended, so the rows
// that the migrations wrote have their keys first.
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
