package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// creationHeldBody is a 409 CREATION_HELD as a caller reads it: its code, its words and the hold
// its write met, as raw JSON.
type creationHeldBody struct {
	Code  string          `json:"code"`
	Error string          `json:"error"`
	Held  json.RawMessage `json:"held"`
}

// creationHoldSpec is an issue's spec whose requirement holds a paragraph alone, so a heading
// inside it is the document's first widened content.
const creationHoldSpec = ":::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n"

// widenRequirement is an edit that puts a heading inside the spec's requirement r1.
var widenRequirement = []map[string]any{{"op": "insert", "into": "block:r1", "markdown": "## Latency"}}

// registerProcessAt registers a live server process of block schema version, whose heartbeat
// stands an hour ahead, and answers the statement that removes it.
func registerProcessAt(t *testing.T, database *store.Store, version int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', $1, $1, $2, now() + interval '1 hour')`, version, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a live process at %d: %v", version, err)
	}
}

// A write that would give a document its first widened content while a live process reads below
// this release's block schema answers 409 CREATION_HELD, retryable, whose held says the roll
// holds creation, and stores nothing: not DOC_NEWER_CONTENT, whose words say the document is
// newer. The read route answers the same hold; once the process leaves, the same edit is taken.
func TestAWriteRefusedByTheRollAnswersCreationHeld(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "HOLD", "The roll holds a list", creationHoldSpec)
	before := documentMarkdown(t, handler, issue.PrimaryArtifactID)
	registerProcessAt(t, database, 19)

	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": widenRequirement, "actor": sessionActor(),
	})
	const roll = `{"state":"held","roll":true,"daemons":[],"hidden":false}`
	held := decodeBody[creationHeldBody](t, response)
	if response.Code != http.StatusConflict || held.Code != "CREATION_HELD" || held.Error != creationHeldMessage || string(held.Held) != roll {
		t.Fatalf("a heading inside the requirement while the roll holds: %d %s, want 409 CREATION_HELD %q held by the roll", response.Code, response.Body.String(), creationHeldMessage)
	}
	if after := documentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("the refused edit left the document %q, want %q", after, before)
	}
	if read := dispatchRequest(t, handler, http.MethodGet, "/api/v2/block-schema/creation", nil, "alice"); read.Code != http.StatusOK || strings.TrimSpace(read.Body.String()) != roll {
		t.Fatalf("the read route answers %d %s, want %s", read.Code, read.Body.String(), roll)
	}

	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes`); err != nil {
		t.Fatal(err)
	}
	if status, code, refusal := postEdits(t, handler, issue.PrimaryArtifactID, widenRequirement); status != http.StatusOK {
		t.Fatalf("the same edit once the roll ended: %d %s %s, want 200", status, code, refusal)
	}
}

// The conflict and the read route name a holding daemon to a caller that sees its project, and
// to any other caller say only that a daemon it cannot see holds creation, with no project key
// and no number: alice, on the private project D1's list, sees D1; her broker token, whose own
// limit names BRK alone, and the shared token are told hidden. So for D1 with no record, D1 whose
// latest request carried no header (both none), and D1 below the contract widened content needs
// (below, with its number).
func TestTheConflictAndTheReadRouteWithholdAHiddenDaemon(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{settle: time.Hour})
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Held"}); created.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", created.Code, created.Body.String())
	}
	issue := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "A held list", "spec": creationHoldSpec})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", issue.Code, issue.Body.String())
	}
	document := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issue).PrimaryArtifactID
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('D1', 'D1', 'alice', 'private')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('D1', 'person', 'alice', '{"kind":"user","id":"alice"}')`,
		`insert into legion_settings (project, state_url, created_by) values ('D1', 'https://daemon.example', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := rig.database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("limited", liveNamedToken(caller.jkt))
	edits := "/api/v1/artifacts/" + document + "/edits"
	const route = "/api/v2/block-schema/creation"
	callers := []struct {
		name  string
		sees  bool
		write func() *httptest.ResponseRecorder
		read  func() *httptest.ResponseRecorder
	}{
		{name: "alice, on D1's list", sees: true,
			write: func() *httptest.ResponseRecorder {
				return rig.asPerson(t, http.MethodPost, edits, map[string]any{"ops": widenRequirement})
			},
			read: func() *httptest.ResponseRecorder { return rig.asPerson(t, http.MethodGet, route, nil) }},
		{name: "alice's token limited to BRK",
			write: func() *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodPost, edits, "limited", map[string]any{"ops": widenRequirement}))
			},
			read: func() *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, http.MethodGet, route, "limited", nil))
			}},
		{name: "the shared token",
			write: func() *httptest.ResponseRecorder {
				return sessionRequest(t, rig.handler, http.MethodPost, edits, map[string]any{"ops": widenRequirement, "actor": sessionActor()})
			},
			read: func() *httptest.ResponseRecorder { return dispatchRequestBearer(t, rig.handler, route) }},
	}
	const n = creationhold.GateBlocksFromDispatch
	for _, state := range []struct {
		name     string
		contract *int
		record   bool
		seen     string
	}{
		{name: "D1 with no record", seen: `{"project":"D1","cause":"none"}`},
		{name: "D1 whose latest request carried no header", record: true, seen: `{"project":"D1","cause":"none"}`},
		{name: "D1 below the contract", record: true, contract: new(n - 1), seen: fmt.Sprintf(`{"project":"D1","cause":"below","declared":%d}`, n-1)},
	} {
		if state.record {
			if err := creationhold.Record(context.Background(), rig.database.Pool, slog.New(slog.DiscardHandler), "test", "D1", state.contract, time.Now()); err != nil {
				t.Fatalf("%s: record D1's declaration: %v", state.name, err)
			}
		}
		for _, who := range callers {
			want := `{"state":"held","roll":false,"daemons":[],"hidden":true}`
			if who.sees {
				want = `{"state":"held","roll":false,"daemons":[` + state.seen + `],"hidden":false}`
			}
			written := who.write()
			held := decodeBody[creationHeldBody](t, written)
			if written.Code != http.StatusConflict || held.Code != "CREATION_HELD" || string(held.Held) != want {
				t.Fatalf("%s, %s: the edit answers %d %s, want 409 CREATION_HELD holding %s", state.name, who.name, written.Code, written.Body.String(), want)
			}
			read := who.read()
			if read.Code != http.StatusOK || strings.TrimSpace(read.Body.String()) != want {
				t.Fatalf("%s, %s: the read route answers %d %s, want %s", state.name, who.name, read.Code, read.Body.String(), want)
			}
			if !who.sees {
				for _, answer := range []string{written.Body.String(), read.Body.String()} {
					if strings.Contains(answer, "D1") || strings.Contains(answer, fmt.Sprint(n-1)) {
						t.Fatalf("%s, %s: the answer %s names D1's project or number", state.name, who.name, answer)
					}
				}
			}
		}
	}
}
