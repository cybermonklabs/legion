package intake

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A route's own status write says who asked for it (Requester), and the person who asked through
// the operator's grant (PersonActor), on the event OwnStatusWrite makes. Both reach the handlers
// when the fact api's recordOwnStatusWrite builds applies to a recorded issue, where the event the
// view was prepared in place of is what applies.
func TestAnOwnWriteSaysWhoAsked(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	ctx := context.Background()
	// ACME-1 stands done, as its close leaves it.
	recordtest.Seed(t, pool, record.Issue{Key: "ACME-1", Tree: "ACME-1", Project: "ACME", Title: "ACME-1",
		Generation: 1, Status: "done", Rank: "A", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}, phase.Done)
	var seen []DispatchIssue
	recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		seen = append(seen, fact.(DispatchIssue))
		return Result{}, nil
	})
	for i, tc := range []struct {
		name      string
		requester claim.Role
		person    string
	}{
		{"the controller's set_status", claim.RoleController, ""},
		{"an architect's rerun_child", claim.RoleArchitect, ""},
		{"the operator's legion issue status", record.RequesterPerson, "operator"},
	} {
		written := dispatch.Issue{Key: "ACME-1", Title: "ACME-1", Status: "todo", Rank: "A", HandedOver: true, LastSeq: int64(2 + i), ResolvedRepo: "acme/widgets"}
		event := OwnStatusWrite(written, tc.requester, tc.person)
		if event.Requester != tc.requester || event.PersonActor != tc.person || !event.DaemonActor || event.StatusMoveSeq != written.LastSeq {
			t.Fatalf("%s's event = %+v, want Requester %q and PersonActor %q on the daemon's own status move, proved at its sequence %d",
				tc.name, event, tc.requester, tc.person, written.LastSeq)
		}
		view := ObservedIssue(written)
		view.Delivered = &event
		seen = nil
		if _, err := ApplyFact(ctx, counted, "api", "own-write-"+string(rune('a'+i)), view, recorder); err != nil {
			t.Fatalf("apply %s: %v", tc.name, err)
		}
		if len(seen) != 1 || seen[0].Requester != tc.requester || seen[0].PersonActor != tc.person {
			t.Fatalf("the handlers saw %+v for %s, want one fact with Requester %q and PersonActor %q", seen, tc.name, tc.requester, tc.person)
		}
	}
}

// Without a personal bearer stamp, a decoded Dispatch issue event names a person only for a user
// actor with an ID. Each case replaces the actor of a captured update, creation or close.
func TestADecodedIssuePreservesItsPersonActor(t *testing.T) {
	t.Parallel()
	const captured = `"actor":{"kind":"user","id":"smoke"}`
	for _, file := range []string{"issue-updated.json", "issue-created.json", "issue-closed.json"} {
		data, err := os.ReadFile("testdata/dispatch/" + file)
		if err != nil {
			t.Fatalf("read the captured %s: %v", file, err)
		}
		var envelope map[string]any
		if err := json.Unmarshal(data, &envelope); err != nil {
			t.Fatalf("decode the captured %s: %v", file, err)
		}
		payload, subject := envelope["payload"].(string), envelope["topic"].(string)
		if !strings.Contains(payload, captured) {
			t.Fatalf("the captured %s has no %s", file, captured)
		}
		for _, tc := range []struct {
			name, actor, want string
		}{
			{"a user", captured, "smoke"},
			{"another user", `"actor":{"kind":"user","id":"alice"}`, "alice"},
			{"mixed-case user", `"actor":{"kind":"user","id":" ALIce\t"}`, "alice"},
			{"a session", `"actor":{"kind":"session","id":"ses-impl"}`, ""},
			{"the daemon's own session", `"actor":{"kind":"session","id":"legion-daemon:CAPTURE"}`, ""},
			{"Dispatch's system actor", `"actor":{"kind":"system","id":"dispatch"}`, ""},
			{"a user with no id", `"actor":{"kind":"user","id":""}`, ""},
			{"no actor", `"actor":null`, ""},
		} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				shaped := map[string]any{}
				for key, value := range envelope {
					shaped[key] = value
				}
				shapedPayload := strings.Replace(payload, captured, tc.actor, 1)
				shaped["payload"] = shapedPayload
				body, err := json.Marshal(shaped)
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, body, nil)
				if err != nil {
					t.Fatalf("decode: %v", err)
				}
				issue, ok := decoded.Fact.(DispatchIssue)
				if !ok {
					t.Fatalf("fact = %#v, want an issue fact", decoded.Fact)
				}
				if issue.PersonActor != tc.want {
					t.Fatalf("PersonActor = %q for %s, want %q", issue.PersonActor, tc.actor, tc.want)
				}
				change, err := StatusChangeOf(json.RawMessage(shapedPayload))
				if err != nil {
					t.Fatal(err)
				}
				if got := change.Person(); got != tc.want {
					t.Errorf("history person = %q for %s, want %q", got, tc.actor, tc.want)
				}
			})
		}
	}
}

func TestAStatusEventAndItsHistoryAgreeOnThePersonBehindABearer(t *testing.T) {
	t.Parallel()
	const key = "ACME-1"
	const session = `"kind":"session","id":"person-cli","owner":" A-PeRSON\t"`
	for _, tc := range []struct {
		name, typ, actor, fields, person, actorSession string
	}{
		{"personal todo", "issue.updated", session, `,"changed":["status"],"status_by_person":true`, "a-person", ""},
		{"personal done", "issue.closed", session, `,"status_by_person":true`, "a-person", ""},
		{"legacy personal done", "issue.closed", session, `,"closed_by_person":true`, "a-person", ""},
		{"Unicode long s remains distinct", "issue.closed", `"kind":"session","id":"person-cli","owner":" A-PERſON\t"`, `,"status_by_person":true`, "a-perſon", ""},
		{"unproved owner", "issue.updated", session, `,"changed":["status"]`, "", "person-cli"},
		{"unproved close", "issue.closed", session, "", "", "person-cli"},
		{"not a status change", "issue.updated", session, `,"changed":["title"],"status_by_person":true`, "", "person-cli"},
		{"legacy stamp on an update", "issue.updated", session, `,"changed":["status"],"closed_by_person":true`, "", "person-cli"},
		{"no owner", "issue.updated", `"kind":"session","id":"person-cli"`, `,"changed":["status"],"status_by_person":true`, "", "person-cli"},
		{"own daemon", "issue.updated", `"kind":"session","id":"legion-daemon:ACME","owner":" A-PeRSON\t"`, `,"changed":["status"],"status_by_person":true`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := "todo"
			if tc.typ == "issue.closed" {
				status = "done"
			}
			raw := json.RawMessage(`{"id":2,"issue_key":"` + key + `","seq":2,"type":"` + tc.typ +
				`","actor":{` + tc.actor + `},"notify":true,"payload":{"key":"` + key + `","status":"` + status + `"` + tc.fields + `}}`)
			fact, _, err := DecodeDispatchEvent("ACME", key, raw)
			if err != nil {
				t.Fatal(err)
			}
			issue, ok := fact.(DispatchIssue)
			if !ok {
				t.Fatalf("decoded %T, want DispatchIssue", fact)
			}
			if issue.PersonActor != tc.person || issue.ActorSession != tc.actorSession {
				t.Errorf("live person/session = %q/%q, want %q/%q", issue.PersonActor, issue.ActorSession, tc.person, tc.actorSession)
			}
			change, err := StatusChangeOf(raw)
			if err != nil {
				t.Fatal(err)
			}
			if got := change.Person(); got != tc.person {
				t.Errorf("history person = %q, want %q", got, tc.person)
			}
			if got, want := change.ByPerson(), tc.person != ""; got != want {
				t.Errorf("history is by a person = %t, want %t", got, want)
			}
		})
	}
}
