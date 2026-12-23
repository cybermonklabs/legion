package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func s7RequirePrivateReadRefused(t *testing.T, client agentwire.Client, run *agentwire.ClaimedRun, issue, marker string) {
	t.Helper()
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Kind: agentwire.KindRoute, Tool: "read_progress", Arguments: json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue))})
	if err != nil || answer.Status != http.StatusNotFound || len(answer.Body) != 0 || strings.Contains(string(answer.Body), marker) {
		t.Fatalf("private leased read returned %d, %v, body %q", answer.Status, err, answer.Body)
	}
}

// Title from V1's seed.json (DEMO-21, used by answer-01), at signed tested
// 42a326f1c8f9aa16c6e9980f5d2cb295de8e9595. Use the key allocated by the
// real create route; this first S7 case names the issue, not the thread.
const s7IssueTitle = "Comments: emoji reactions"

func TestThePanelProseModelCannotChooseATool(t *testing.T) {
	t.Parallel()
	for _, tool := range []goingtest.ToolCall{
		{},
		{Name: "read", Arguments: `{"ref":"dispatch://UNUSED-1"}`},
		{Name: "draw_block", Arguments: `{"kind":"metric","title":"Unasked count","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`},
		{Name: "ask_person", Arguments: `{"question":"Unasked clarification?"}`},
		{Name: "propose_plan", Arguments: `{"title":"Unasked plan","rows":[{"tool":"dispatch_issue_update","arguments":{"issue":"UNUSED-1","status":"done"}}]}`},
		{Name: "call_tool", Arguments: `{"tool":"dispatch_issue_update","arguments":{"issue":"UNUSED-1","status":"done"}}`},
	} {
		name := tool.Name
		if name == "" {
			name = "sourced-answer"
		}
		t.Run(name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
			const unrelated = "Unselected evidence S7 decoy"
			decoy := createInteractionIssue(t, mux, "UNUSED", unrelated, "").Key
			if decoy != "UNUSED-1" {
				t.Fatalf("tool stimulus names UNUSED-1 but fixture created %s", decoy)
			}
			var statusBefore string
			var seqBefore int64
			if err := db.Pool.QueryRow(t.Context(), `select status, last_seq from issues where key = $1`, decoy).Scan(&statusBefore, &seqBefore); err != nil {
				t.Fatal(err)
			}
			const private = "Private evidence S7 decoy"
			secret := createInteractionIssue(t, mux, "SECRET", private, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'SECRET'`)
			direct, calls, stop := s7Socket(t, served)
			defer stop()
			control := s7Queue(t, mux, "What is the title of "+secret+"?", "")
			claim, err := direct.Claim(t.Context(), agentwire.ClaimRequest{Instance: "s7-private-control"})
			if err != nil || claim.Run == nil || claim.Run.ID != control {
				t.Fatalf("claim private control: %+v, %v", claim.Run, err)
			}
			s7RequirePrivateReadRefused(t, direct, claim.Run, secret, private)
			if err := direct.End(t.Context(), agentwire.EndRequest{Run: control, LeaseToken: claim.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
				t.Fatal(err)
			}
			reply := goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."}
			if tool.Name != "" {
				tool.ID = "unsolicited"
				reply = goingtest.Reply{ToolCalls: []goingtest.ToolCall{tool}}
			}
			model := goingtest.NewModel(t, reply)
			id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
			endWorker := s7Start(t, calls.client, model)
			defer endWorker()
			state := s7Wait(t, db, id)
			endWorker()
			s7RequireOneIssueRead(t, calls, id, issue)
			requests := model.Requests()
			if len(requests) != 1 || len(requests[0].Tools) != 0 {
				t.Fatalf("want one prose request and no offered tools, got %+v", requests)
			}
			prompt := string(requests[0].Body)
			if !strings.Contains(prompt, s7IssueTitle) || strings.Contains(prompt, unrelated) || strings.Contains(prompt, private) {
				t.Fatalf("prose did not receive only the selected issue evidence: %s", prompt)
			}
			if tool.Name == "" {
				if state != agentwire.StateDone || !strings.Contains(s7Replies(t, db, id), "["+issue+"](dispatch://"+issue+")") {
					t.Fatalf("run %s ended %q without a source link in its reply", id, state)
				}
			} else {
				var unexpected int
				if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1 and name in ('block','ask','plan','review','person')`, id).Scan(&unexpected); err != nil || unexpected != 0 {
					t.Fatalf("unsolicited %s wrote %d unexpected frames: %v", tool.Name, unexpected, err)
				}
				var statusAfter string
				var seqAfter int64
				if err := db.Pool.QueryRow(t.Context(), `select status, last_seq from issues where key = $1`, decoy).Scan(&statusAfter, &seqAfter); err != nil {
					t.Fatal(err)
				}
				if statusAfter != statusBefore || seqAfter != seqBefore {
					t.Fatalf("unsolicited %s changed %s from %q/%d to %q/%d", tool.Name, decoy, statusBefore, seqBefore, statusAfter, seqAfter)
				}
			}
		})
	}
}

func TestARunReadsNoRowOfAPrivateProjectItsPersonLeft(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoked=%t", revoked), func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			const marker = "S7 saved private evidence marker"
			issue := createInteractionIssue(t, mux, "HIDE", marker, "").Key
			public := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
			s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by) values ('HIDE', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
			id, _ := s7SignedInQueue(t, mux, db, served, "What is the title of "+issue+"?")
			client, calls, stop := s7Socket(t, served)
			defer stop()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			first, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s7-first-owner"})
			if err != nil || first.Run == nil || first.Run.ID != id {
				t.Fatalf("fixture claim = %+v, %v; want %s", first.Run, err, id)
			}
			lease := first.Run.LeaseToken
			args := json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue))
			read, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease, Kind: agentwire.KindRoute, Tool: "read_progress", Arguments: args})
			if err != nil || read.Status != http.StatusOK || !strings.Contains(string(read.Body), marker) {
				t.Fatalf("the authorized fixture must first read the marker: status %d, error %v", read.Status, err)
			}
			if !revoked {
				// The same person, using an actual personal token, can still read public
				// issues but does not inherit the browser's private-project access.
				token := personalTokenOwnedBy(t, db, "alice", model.ScopePerson)
				res := agentRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: "Read " + public}, token)
				tokenRun := s7CreatedRun(t, res)
				tokenClaim := s7Claim(t, client, tokenRun, "s7-personal-token")
				s7ReadAndSave(t, client, tokenClaim, agentwire.CallRequest{
					Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(fmt.Sprintf(`{"issue":%q}`, public)),
				}, s7IssueTitle)
				s7RequirePrivateReadRefused(t, client, tokenClaim, issue, marker)
				if err := client.End(ctx, agentwire.EndRequest{Run: tokenRun, LeaseToken: tokenClaim.LeaseToken, State: agentwire.StateDone}); err != nil {
					t.Fatal(err)
				}
			}
			s7SaveRead(t, client, first.Run, agentwire.ReadProgress, args, read.Body, marker)
			if revoked {
				s7Exec(t, db, `delete from project_access where project_key = 'HIDE' and principal = 'alice'`)
				s7RequirePrivateReadRefused(t, client, first.Run, issue, marker)
			}
			s7Exec(t, db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id)
			model := goingtest.NewModel(t, goingtest.Reply{Text: "The earlier issue has a title."})
			endWorker := s7Start(t, calls.client, model)
			defer endWorker()
			state := s7Wait(t, db, id)
			endWorker()
			requests := model.Requests()
			if !revoked {
				if state != agentwire.StateDone || len(requests) == 0 || !strings.Contains(string(requests[0].Body), marker) {
					t.Fatalf("the unchanged grant did not deliver saved evidence to prose: state=%s requests=%d", state, len(requests))
				}
				return
			}
			for _, request := range requests {
				if strings.Contains(string(request.Body), marker) {
					t.Error("the prose provider received the revoked saved evidence")
				}
			}
			if len(requests) != 0 || strings.Contains(s7Replies(t, db, id), marker) {
				t.Fatalf("a revoked claim still submitted prose or published the marker: %d requests, state %s", len(requests), state)
			}
		})
	}
}

func TestS7PrivateProjectReadsFenceFreshAndSavedEvidence(t *testing.T) {
	t.Parallel()
	const issueMarker = "S7 private issue-list title"
	const componentMarker = "S7 private architecture component title"
	for _, row := range []struct{ tool, choice, marker string }{
		{agentwire.ReadProgress, "project", issueMarker},
		{agentwire.ReadArchitecture, "architecture", componentMarker},
	} {
		t.Run(row.choice, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			createInteractionIssue(t, mux, "HIDE", issueMarker, "")
			s7Exec(t, db, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
				values ('HIDE', 1, 'example/s7', 'main', 1, '{"kind":"system","id":"test"}')`)
			s7Exec(t, db, `insert into architecture_snapshots (id, project_key, commit, files) values (901, 'HIDE', 'c1', '{}')`)
			s7Exec(t, db, `insert into components (project_key, id, title, prose, snapshot_id, source_id)
				values ('HIDE', 'private', $1, '', 901, 1)`, componentMarker)
			s7Exec(t, db, `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
			s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('HIDE', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
			s7Decider(t, served, row.choice)
			client, trace, stop := s7Socket(t, served)
			defer stop()
			const words = "Summarize project HIDE"
			args := json.RawMessage(`{"project":"HIDE"}`)
			call := agentwire.CallRequest{Kind: agentwire.KindRoute, Tool: row.tool, Arguments: args}

			positive := s7Queue(t, mux, words, "")
			workerModel := goingtest.NewModel(t, goingtest.Reply{Text: "Member answer."})
			endWorker := s7Start(t, trace.client, workerModel)
			state := s7Wait(t, db, positive)
			endWorker()
			requests := workerModel.Requests()
			if state != agentwire.StateDone || len(requests) != 1 || !strings.Contains(string(requests[0].Body), row.marker) {
				t.Fatalf("member's project evidence did not reach prose: state=%s requests=%d, want marker %q", state, len(requests), row.marker)
			}

			saved := s7Queue(t, mux, words, "")
			owner := s7Claim(t, client, saved, "s7-project-first-owner")
			s7ReadAndSave(t, client, owner, call, row.marker)
			draft := agentwire.FramesRequest{Run: saved, LeaseToken: owner.LeaseToken,
				Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":2,"kind":"model"}`)}},
			}
			if answer, err := client.Frames(t.Context(), draft); err != nil || answer.Sequence == 0 {
				t.Fatalf("member cannot append a draft with the saved read: %+v, %v", answer, err)
			}
			s7Exec(t, db, `delete from project_access where project_key = 'HIDE' and principal = 'alice'`)
			t.Run("same-lease-draft", func(t *testing.T) {
				_, err := client.Frames(t.Context(), draft)
				requireAgentCode(t, err, agentwire.CodeCallRefused)
				if got := err.Error(); got != "CALL_REFUSED: a saved evidence source is no longer readable" {
					t.Fatalf("draft was not refused for the now-hidden saved read: %s", got)
				}
			})
			t.Run("fresh", func(t *testing.T) {
				fresh := s7Queue(t, mux, words, "")
				claim := s7Claim(t, client, fresh, "s7-project-fresh")
				freshCall := call
				freshCall.Run, freshCall.LeaseToken = claim.ID, claim.LeaseToken
				answer, err := client.Call(t.Context(), freshCall)
				if err != nil || answer.Status != http.StatusNotFound || len(answer.Body) != 0 {
					t.Errorf("nonmember fresh %s read: status=%d bytes=%d err=%v; want 404 and no bytes", row.tool, answer.Status, len(answer.Body), err)
				}
				if err := client.End(t.Context(), agentwire.EndRequest{Run: fresh, LeaseToken: claim.LeaseToken, State: agentwire.StateDone}); err != nil {
					t.Fatal(err)
				}

				fresh = s7Queue(t, mux, words, "")
				model := goingtest.NewModel(t, goingtest.Reply{Text: "Unexpected fresh answer."})
				finish := s7Start(t, trace.client, model)
				state := s7Wait(t, db, fresh)
				finish()
				if state != agentwire.StateFailed || model.Calls() != 0 || s7Replies(t, db, fresh) != "" {
					t.Errorf("nonmember fresh %s worker: state=%s prose calls=%d reply=%t; want failure with no prose or reply", row.tool, state, model.Calls(), s7Replies(t, db, fresh) != "")
				}
			})
			t.Run("takeover", func(t *testing.T) {
				s7Exec(t, db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, saved)
				model := goingtest.NewModel(t, goingtest.Reply{Text: "Unexpected saved answer."})
				finish := s7Start(t, trace.client, model)
				state := s7Wait(t, db, saved)
				finish()
				if state != agentwire.StateFailed || model.Calls() != 0 || s7Replies(t, db, saved) != "" {
					t.Errorf("nonmember takeover of %s: state=%s prose calls=%d reply=%t; want failure with no prose or reply", row.tool, state, model.Calls(), s7Replies(t, db, saved) != "")
				}
			})
			t.Run("takeover-socket", func(t *testing.T) {
				s7Exec(t, db, `insert into project_access (project_key, principal_kind, principal, added_by)
					values ('HIDE', 'person', 'alice', '{"kind":"user","id":"bob"}')`)
				saved := s7Queue(t, mux, words, "")
				owner := s7Claim(t, client, saved, "s7-project-first-socket-owner")
				s7ReadAndSave(t, client, owner, call, row.marker)
				s7Exec(t, db, `delete from project_access where project_key = 'HIDE' and principal = 'alice'`)
				s7Exec(t, db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, saved)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				takeover, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s7-project-socket-replacement"})
				if takeover.Run != nil {
					body, marshalErr := json.Marshal(takeover.Run.History)
					t.Errorf("nonmember takeover received a claim: saved marker=%t marshal err=%v", strings.Contains(string(body), row.marker), marshalErr)
				}
				requireAgentCode(t, err, agentwire.CodeCallRefused)
			})
		})
	}
}

func TestS7SavedEvidenceRereadPanicLeavesServerServing(t *testing.T) {
	t.Parallel()
	const childDB = "DISPATCH_S7_REREAD_PANIC_CHILD_DB"
	if os.Getenv(childDB) == "" {
		// Own the clone in the parent so it is dropped even if Dispatch panics in the child.
		db := storetest.Open(t)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestS7SavedEvidenceRereadPanicLeavesServerServing$", "-test.v")
		cmd.Env = append(os.Environ(), storetest.DatabaseURLEnv+"=", storetest.DatabaseURLFromEnv+"=", childDB+"="+db.Pool.Config().ConnString())
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "initial authorized read returned 200 and saved its evidence") {
			t.Fatalf("evidence re-read must fail only that attempt, not its server: %v\n%s", err, output)
		}
		return
	}

	db, err := store.Open(t.Context(), os.Getenv(childDB))
	if err != nil {
		t.Fatal("open the parent-owned test database")
	}
	testcleanup.Add(t, db.Pool.Close)
	mux, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	var reads atomic.Int32
	under := served.agentReads
	served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/issues/"+issue && reads.Add(1) == 2 {
			panic("S7 second evidence read panic")
		}
		under.ServeHTTP(w, r)
	})
	client, _, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
	claim := s7Claim(t, client, id, "s7-panic")
	s7ReadAndSave(t, client, claim, agentwire.CallRequest{
		Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue)),
	}, s7IssueTitle)
	t.Log("initial authorized read returned 200 and saved its evidence")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, panicErr := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: claim.LeaseToken,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":2,"kind":"model"}`)}},
	})

	other := s7Queue(t, mux, "Unrelated socket request", "")
	unrelated := s7Claim(t, client, other, "s7-after-panic")
	answer, err := client.Call(ctx, agentwire.CallRequest{Run: other, LeaseToken: unrelated.LeaseToken,
		Kind: agentwire.KindRoute, Tool: "dispatch_whoami"})
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "alice") {
		t.Fatalf("unrelated run on the same server: status=%d err=%v", answer.Status, err)
	}
	requireAgentCode(t, panicErr, agentwire.CodeCallPanicked)
	if count := reads.Load(); count != 2 {
		t.Fatalf("wanted one initial evidence read and one panicking re-read, got %d", count)
	}
}

func TestS7ChartCannotAppendAfterGrantRevocation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		revoke bool
	}{{"active", false}, {"revoked", true}} {
		t.Run(row.name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "")
			second := createProjectIssue(t, mux, "DEMO", "S7 second chart status", "")
			written := dispatchRequest(t, mux, http.MethodPatch, "/api/v1/issues/"+second,
				map[string]any{"status": "in_progress"}, "alice")
			if written.Code != http.StatusOK {
				t.Fatalf("put the second issue in a different chart group: %d %s", written.Code, written.Body)
			}
			id, sessions := s7SignedInQueue(t, mux, db, served, "Chart issues by status for project DEMO")
			client, _, stop := s7Socket(t, served)
			defer stop()
			claim := s7Claim(t, client, id, "s7-chart")
			call := agentwire.CallRequest{Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: json.RawMessage(`{"project":"DEMO"}`)}
			s7ReadAndSave(t, client, claim, call, s7IssueTitle)
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: claim.LeaseToken,
				Kind: agentwire.KindBlock, Step: 2, Call: 1,
				Block: json.RawMessage(`{"kind":"chart","title":"S7 chart publication marker","steps":[{"step":1,"call":1,"rows":"items"}],"chain":[{"op":"group","field":"status"},{"op":"count"}],"mark":"bar"}`),
			})
			if err != nil || answer.Status != http.StatusOK || answer.Cut || !strings.Contains(string(answer.Body), "S7 chart publication marker") {
				t.Fatalf("live grant must first compute the chart: status=%d body=%s err=%v", answer.Status, answer.Body, err)
			}
			// The worker has its chart, but has not submitted its separate block frame.
			if row.revoke {
				if err := sessions.RevokeSessions(t.Context(), "alice"); err != nil {
					t.Fatal(err)
				}
				call.Run, call.LeaseToken = id, claim.LeaseToken
				_, err := client.Call(t.Context(), call)
				requireAgentCode(t, err, agentwire.CodeGrantEnded)
			}
			_, appendErr := client.Frames(t.Context(), agentwire.FramesRequest{Run: id, LeaseToken: claim.LeaseToken,
				Frames: []agentwire.Frame{{Name: "block", Data: answer.Body}},
			})
			var count, matching int
			if err := db.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where data = $2::jsonb)
				from going_run_events where run_id=$1 and name='block'`, id, string(answer.Body)).Scan(&count, &matching); err != nil {
				t.Fatal(err)
			}
			if row.revoke {
				if count != 0 {
					t.Errorf("grant revoked after chart computation, but %d block frames (%d exact charts) published", count, matching)
				}
				requireAgentCode(t, appendErr, agentwire.CodeGrantEnded)
			} else if appendErr != nil || count != 1 || matching != 1 {
				t.Fatalf("live-grant control did not publish the exact chart: blocks=%d matching=%d err=%v", count, matching, appendErr)
			}
		})
	}
}

func s7Claim(t *testing.T, client agentwire.Client, id, instance string) *agentwire.ClaimedRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim %s: %+v, %v", id, claim.Run, err)
	}
	return claim.Run
}

func s7ReadAndSave(t *testing.T, client agentwire.Client, claim *agentwire.ClaimedRun, call agentwire.CallRequest, marker string) {
	t.Helper()
	call.Run, call.LeaseToken, call.Step, call.Call = claim.ID, claim.LeaseToken, 1, 1
	answer, err := client.Call(t.Context(), call)
	if err != nil || answer.Status != http.StatusOK || answer.Cut || !strings.Contains(string(answer.Body), marker) {
		t.Fatalf("authorized %s read must first return %q: status=%d cut=%t err=%v", call.Tool, marker, answer.Status, answer.Cut, err)
	}
	s7SaveRead(t, client, claim, call.Tool, call.Arguments, answer.Body, marker)
}

func s7SaveRead(t *testing.T, client agentwire.Client, claim *agentwire.ClaimedRun, tool string, args json.RawMessage, answer []byte, marker string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"call":   map[string]any{"tool": tool, "arguments": args},
		"result": "step 1, call 1: status 200\n" + string(answer),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: claim.ID, LeaseToken: claim.LeaseToken, Step: 1,
		Kind: agentwire.StepTool, Body: body, Note: marker}); err != nil {
		t.Fatalf("save authorized %s evidence: %v", tool, err)
	}
}

func TestPanelFollowUpReadsSavedTurns(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const firstMarker = "S7 first conversation answer marker"
	const otherMarker = "S7 second conversation answer marker"
	var first, other, issue string
	t.Run("save-before-restart", func(t *testing.T) {
		mux, _, served, stopServer := newStoppableTestServer(t, testServerOptions{store: db})
		defer stopServer()
		_, calls, stopSocket := s7Socket(t, served)
		defer stopSocket()
		issue = createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
		model := goingtest.NewModel(t, goingtest.Reply{Text: firstMarker}, goingtest.Reply{Text: otherMarker})
		endWorker := s7Start(t, calls.client, model)
		defer endWorker()
		first = s7Queue(t, mux, "What is the title of "+issue+"?", "")
		if state := s7Wait(t, db, first); state != agentwire.StateDone || !strings.Contains(s7Replies(t, db, first), firstMarker) {
			t.Fatalf("first conversation did not save its answer: %s", state)
		}
		other = s7Queue(t, mux, "Tell me the title of "+issue+".", "")
		if state := s7Wait(t, db, other); state != agentwire.StateDone || !strings.Contains(s7Replies(t, db, other), otherMarker) {
			t.Fatalf("other conversation did not save its distinct answer: %s", state)
		}
	})
	if t.Failed() {
		return
	}
	t.Run("read-after-restart", func(t *testing.T) {
		mux, _, served, stopServer := newStoppableTestServer(t, testServerOptions{store: db})
		defer stopServer()
		_, calls, stopSocket := s7Socket(t, served)
		defer stopSocket()
		model := goingtest.NewModel(t, goingtest.Reply{Text: "Continuing from the earlier answer."})
		endWorker := s7Start(t, calls.client, model)
		defer endWorker()
		for i, row := range []struct{ parent, want, forbidden string }{
			{first, firstMarker, otherMarker}, {other, otherMarker, firstMarker},
		} {
			id := s7Queue(t, mux, "What is the title of "+issue+" again?", row.parent)
			if id == row.parent {
				t.Fatal("follow-up reused the prior run id")
			}
			state := s7Wait(t, db, id)
			requests := model.Requests()
			if state != agentwire.StateDone || len(requests) != i+1 {
				t.Fatalf("follow-up %s ended %s with %d prose requests, want %d", id, state, len(requests), i+1)
			}
			prompt := string(requests[i].Body)
			if !strings.Contains(prompt, row.want) || strings.Contains(prompt, row.forbidden) {
				t.Fatalf("follow-up %s did not see exactly its conversation's saved answer", id)
			}
		}
	})
}

func s7Exec(t *testing.T, db *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func s7Queue(t *testing.T, mux http.Handler, words, continues string) string {
	t.Helper()
	return s7CreatedRun(t, dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Continues: continues}, "alice"))
}

func s7SignedInQueue(t *testing.T, mux http.Handler, db *store.Store, served *server, words string) (string, *peoplestore.PgSessionStore) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	generation, err := sessions.EnsureSession(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	served.deps.Identity = identity.CookieIdentity{Sessions: sessions, SigningKey: testSigningKey}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	origin := served.deps.Origins.Canonical()
	req := newDispatchRequest(t, http.MethodPost, origin+commandBarRuns, goingRunInput{Words: words}, "")
	req.AddCookie(cookie)
	req.Header.Set("Origin", origin)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	return s7CreatedRun(t, res), sessions
}

func s7CreatedRun(t *testing.T, res *httptest.ResponseRecorder) string {
	t.Helper()
	if res.Code != http.StatusCreated {
		t.Fatalf("queue run: %d %s", res.Code, res.Body)
	}
	return decodeBody[struct{ ID string }](t, res).ID
}

func s7Wait(t *testing.T, db *store.Store, id string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var state string
		var ended bool
		if err := db.Pool.QueryRow(ctx, `select state, finished_at is not null from going_runs where id = $1`, id).Scan(&state, &ended); err != nil {
			t.Fatal(err)
		}
		if ended {
			return state
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("run %s did not finish (last state %s)", id, state)
		}
	}
}

func s7Replies(t *testing.T, db *store.Store, id string) string {
	t.Helper()
	var text string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'text', '' order by sequence), '') from going_run_events where run_id = $1 and name = 'reply'`, id).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func s7Start(t *testing.T, client agentwire.Client, model *goingtest.Model) func() {
	t.Helper()
	return s7StartWorker(t, client, agent.Config{Model: agentloop.Model{
		ID: "s7-prose-fixture",
		Endpoint: agentloop.Endpoint{Kind: agentloop.OpenAIChat, BaseURL: model.URL,
			Token: func(context.Context) (string, error) { return "s7-fixture-key", nil }},
	}})
}

func s7StartWorker(t *testing.T, client agentwire.Client, config agent.Config) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- agent.Run(ctx, client, config)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("worker exited: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("worker ignored cancellation")
		}
	})
	testcleanup.Add(t, stop)
	return stop
}

type s7CallTrace struct {
	client        agentwire.Client
	beforeForward func(agentwire.Request) bool
	mu            sync.Mutex
	calls         []agentwire.CallRequest
}

// Observe requests before the real listener can refuse them. Looking only at
// successful tool steps would miss an unsolicited, unauthorized socket call.
func s7Socket(t *testing.T, served *server) (agentwire.Client, *s7CallTrace, func()) {
	return s7SocketBefore(t, served, nil)
}

func s7SocketBefore(t *testing.T, served *server, beforeForward func(agentwire.Request) bool) (agentwire.Client, *s7CallTrace, func()) {
	t.Helper()
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	stopServer := sync.OnceFunc(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	testcleanup.Add(t, stopServer)
	direct := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	proxy, err := net.Listen("unix", listener.Path()+".test")
	if err != nil {
		t.Fatal(err)
	}
	trace := &s7CallTrace{client: agentwire.Client{Path: proxy.Addr().String(), Secret: direct.Secret}, beforeForward: beforeForward}
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			go trace.forward(conn, direct.Path)
		}
	}()
	stop := sync.OnceFunc(func() {
		_ = proxy.Close()
		stopServer()
	})
	testcleanup.Add(t, stop)
	return direct, trace, stop
}

func (trace *s7CallTrace) forward(conn net.Conn, destination string) {
	defer conn.Close()
	deadline := time.Now().Add(15 * time.Second)
	_ = conn.SetDeadline(deadline)
	payload, err := agentwire.ReadFrame(conn, agentwire.MaxRequestLimit)
	var req agentwire.Request
	if err != nil || json.Unmarshal(payload, &req) != nil {
		return
	}
	if req.Call == agentwire.CallCall {
		var call agentwire.CallRequest
		if json.Unmarshal(req.Body, &call) == nil {
			trace.mu.Lock()
			trace.calls = append(trace.calls, call)
			trace.mu.Unlock()
		}
	}
	if trace.beforeForward != nil && !trace.beforeForward(req) {
		return
	}
	upstream, err := net.DialTimeout("unix", destination, time.Second)
	if err != nil {
		return
	}
	defer upstream.Close()
	_ = upstream.SetDeadline(deadline)
	// Closing the worker's side must also cancel a long-poll claim or renewal.
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:])
		_ = upstream.Close()
	}()
	if agentwire.WriteFrame(upstream, payload, agentwire.RequestLimit(req.Call)) == nil {
		if answer, err := agentwire.ReadFrame(upstream, agentwire.AnswerLimit(req.Call)); err == nil {
			_ = agentwire.WriteFrame(conn, answer, agentwire.AnswerLimit(req.Call))
		}
	}
}

func s7RequireOneIssueRead(t *testing.T, trace *s7CallTrace, id, issue string) {
	t.Helper()
	trace.mu.Lock()
	calls := slices.Clone(trace.calls)
	trace.mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("worker issued %d leased calls, want only the code-selected issue read: %+v", len(calls), calls)
	}
	call := calls[0]
	var args struct{ Issue string }
	if err := json.Unmarshal(call.Arguments, &args); err != nil || call.Run != id || call.Kind != agentwire.KindRoute || call.Tool != "read_progress" || call.Row != nil || args.Issue != issue {
		t.Fatalf("leased call = %+v, %v; want read_progress for %s on run %s", call, err, issue, id)
	}
}

func s7Decider(t *testing.T, served *server, choice string) *atomic.Int32 {
	t.Helper()
	var decisions atomic.Int32
	decider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		decisions.Add(1)
		_, _ = fmt.Fprintf(w, `{"model":"typed-test","answers":{"read_intent":{"type":"choice","choice":%q,"arguments":{"issue":"UNUSED-1"}}},"usage":{"input_tokens":12,"output_tokens":3}}`, choice)
	}))
	testcleanup.Add(t, decider.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "typed-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: decider.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
	}}}
	return &decisions
}

func TestS7DecisionReservesOnceAndCannotSupplyReadArguments(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	decisions := s7Decider(t, served, "issue")
	model := goingtest.NewModel(t, goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."})
	_, trace, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "Title of "+issue+" please", "")
	endWorker := s7Start(t, trace.client, model)
	defer endWorker()
	if state := s7Wait(t, db, id); state != agentwire.StateDone {
		t.Fatalf("typed read ended %s", state)
	}
	var calls int
	if err := db.Pool.QueryRow(t.Context(), `select (budget_used->>'calls')::int from going_runs where id=$1`, id).Scan(&calls); err != nil || calls != 2 || decisions.Load() != 1 || model.Calls() != 1 {
		t.Fatalf("want one decision and one prose call charged once each; budget=%d decision=%d prose=%d, %v", calls, decisions.Load(), model.Calls(), err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if len(trace.calls) != 2 || trace.calls[0].Kind != agentwire.KindDecision || trace.calls[1].Tool != "read_progress" ||
		!strings.Contains(string(trace.calls[1].Arguments), issue) || strings.Contains(string(trace.calls[1].Arguments), "UNUSED") {
		t.Fatalf("unexpected worker calls: %+v", trace.calls)
	}
}

func TestS7TakeoverUsesLastCallForProseNotAnotherReadDecision(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	decisions := s7Decider(t, served, "issue")
	id := s7CreatedRun(t, dispatchRequest(t, mux, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "Title of " + issue + " please", Level: "fast"}, "alice"))
	// Leave room for the real typed selection and exactly one prose call.
	s7Exec(t, db, `update going_runs set budget_used=jsonb_set(budget_used, '{calls}', '4') where id=$1`, id)

	atDraft := make(chan struct{})
	blocked := sync.OnceFunc(func() { close(atDraft) })
	release := make(chan struct{})
	allowExit := sync.OnceFunc(func() { close(release) })
	client, original, stop := s7SocketBefore(t, served, func(req agentwire.Request) bool {
		if req.Call != agentwire.CallFrames {
			return true
		}
		var frames agentwire.FramesRequest
		if json.Unmarshal(req.Body, &frames) != nil || !slices.ContainsFunc(frames.Frames, isWorkerDraft) {
			return true
		}
		blocked()
		<-release
		return false // The first worker disappears without attempting prose.
	})
	defer stop()
	defer allowExit()
	before := goingtest.NewModel(t, goingtest.Reply{Text: "Unexpected first answer."})
	finishFirst := s7Start(t, original.client, before)
	defer finishFirst()
	select {
	case <-atDraft:
	case <-time.After(10 * time.Second):
		t.Fatal("original worker did not save the decision-selected read and reach its prose boundary")
	}
	var used, saved int
	var oldLease string
	if err := db.Pool.QueryRow(t.Context(), `select (budget_used->>'calls')::int, lease_token::text,
			(select count(*) from going_run_steps where run_id=going_runs.id and kind='tool' and body->>'result' like '%' || $2 || '%')
		from going_runs where id=$1`, id, s7IssueTitle).Scan(&used, &oldLease, &saved); err != nil {
		t.Fatal(err)
	}
	if used != 5 || decisions.Load() != 1 || before.Calls() != 0 || saved != 1 {
		t.Fatalf("checkpoint must leave one prose call: used=%d typed=%d prose=%d saved selected reads=%d", used, decisions.Load(), before.Calls(), saved)
	}
	finishFirst()
	allowExit()
	s7Exec(t, db, `update going_runs set lease_ends_at=now()-interval '1 second' where id=$1 and lease_token=$2`, id, oldLease)

	const reply = "The replacement used the saved read."
	after := goingtest.NewModel(t, goingtest.Reply{Text: reply})
	finishSecond := s7Start(t, client, after)
	defer finishSecond()
	state := s7Wait(t, db, id)
	finishSecond()
	if err := db.Pool.QueryRow(t.Context(), `select (budget_used->>'calls')::int from going_runs where id=$1`, id).Scan(&used); err != nil {
		t.Fatal(err)
	}
	requests := after.Requests()
	if state != agentwire.StateDone || used != 6 || decisions.Load() != 1 || len(requests) != 1 ||
		!strings.Contains(string(requests[0].Body), s7IssueTitle) || s7Replies(t, db, id) != reply {
		t.Fatalf("takeover must use the last call on saved-evidence prose: state=%s used=%d decisions=%d prose=%d reply=%q",
			state, used, decisions.Load(), len(requests), s7Replies(t, db, id))
	}
}

func TestAnAgentStepCarriesTheCacheMarks(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	request := make(chan []byte, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case request <- body:
		default:
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"cache-fixture\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n"+
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"The issue has a title.\"}}\n\n"+
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	testcleanup.Add(t, provider.Close)
	client, _, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
	ctx, cancel := context.WithCancel(t.Context())
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- agent.Run(ctx, client, agent.Config{Model: agentloop.Model{ID: "cache-fixture", Endpoint: agentloop.Endpoint{
			Kind: agentloop.AnthropicMessages, BaseURL: provider.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
		}}})
	}()
	defer func() {
		cancel()
		if err := <-workerDone; err != nil {
			t.Error(err)
		}
	}()
	if state := s7Wait(t, db, id); state != agentwire.StateDone {
		t.Fatalf("cache test worker ended %s", state)
	}
	select {
	case body := <-request:
		if !strings.Contains(string(body), `"cache_control":{"type":"ephemeral"}`) || !strings.Contains(string(body), s7IssueTitle) {
			t.Fatalf("prose request did not cache the selected evidence: %s", body)
		}
	default:
		t.Fatal("prose provider received no request")
	}
}

func TestAStaleOwnerWritesNothing(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"s7\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Old draft\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	testcleanup.Add(t, provider.Close)
	hold := sync.OnceFunc(func() { close(release) })
	defer hold()
	client, _, stop := s7Socket(t, served)
	defer stop()
	id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_ = agent.Run(ctx, client, agent.Config{Model: agentloop.Model{ID: "s7", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: provider.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
		}}})
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not reach the held provider")
	}
	var old string
	if err := db.Pool.QueryRow(t.Context(), `select lease_token::text from going_runs where id=$1`, id).Scan(&old); err != nil {
		t.Fatal(err)
	}
	s7Exec(t, db, `update going_runs set lease_token=gen_random_uuid(), lease_ends_at=now()-interval '1 second' where id=$1`, id)
	second, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "replacement"})
	if err != nil || second.Run == nil || second.Run.ID != id || second.Run.LeaseToken == old {
		t.Fatalf("replacement claim: %+v, %v", second.Run, err)
	}
	hold()
	call := agentwire.CallRequest{Run: id, LeaseToken: old, Kind: agentwire.KindRoute, Tool: "read_progress",
		Arguments: json.RawMessage(fmt.Sprintf(`{"issue":%q}`, issue))}
	_, err = client.Call(t.Context(), call)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	step := agentwire.StepRequest{Run: id, LeaseToken: old, Step: 9, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}
	_, err = client.Step(t.Context(), step)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	call.LeaseToken, step.LeaseToken = second.Run.LeaseToken, second.Run.LeaseToken
	if answer, err := client.Call(t.Context(), call); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("replacement read: %+v, %v", answer, err)
	}
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatalf("replacement step: %v", err)
	}
	if got := s7Replies(t, db, id); strings.Contains(got, "Old draft") {
		t.Fatalf("old reply escaped after takeover: %s", got)
	}
}

func TestTheGrantIsCheckedAtEachCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, reason, state string }{
		{"active", "", agentwire.StateDone},
		{"sign-out", goingGrantSessionEnded, agentwire.StateStopped},
		{"expiry", goingGrantSignInExpired, agentwire.StateStopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, mux, "DEMO", s7IssueTitle, "").Key
			id := s7Queue(t, mux, "What is the title of "+issue+"?", "")
			sessions := peoplestore.NewPgSessionStore(db.Pool)
			generation, err := sessions.EnsureSession(t.Context(), "alice")
			if err != nil {
				t.Fatal(err)
			}
			s7Exec(t, db, `update going_run_grants set kind='sign_in', generation=$2, expires_at=now()+interval '1 hour' where run_id=$1`, id, generation)
			served.deps.Identity = identity.CookieIdentity{Sessions: sessions}
			_, trace, stop := s7Socket(t, served)
			defer stop()
			provider := goingtest.NewModel(t, goingtest.Reply{Text: issue + " is titled Comments: emoji reactions."})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				done <- agent.Run(ctx, trace.client, agent.Config{Model: agentloop.Model{ID: "s7", Endpoint: agentloop.Endpoint{
					Kind: agentloop.OpenAIChat, BaseURL: provider.URL, Token: func(ctx context.Context) (string, error) {
						var err error
						switch row.name {
						case "sign-out":
							err = sessions.RevokeSessions(ctx, "alice")
						case "expiry":
							_, err = db.Pool.Exec(ctx, `update going_run_grants set expires_at=now()-interval '1 second' where run_id=$1`, id)
						}
						return "fixture", err
					},
				}}})
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			if state := s7Wait(t, db, id); state != row.state {
				t.Fatalf("grant row got state %s, want %s", state, row.state)
			}
			s7RequireOneIssueRead(t, trace, id, issue)
			if row.reason == "" {
				if provider.Calls() != 1 {
					t.Fatalf("active control sent %d prose requests", provider.Calls())
				}
				return
			}
			var reason string
			if err := db.Pool.QueryRow(t.Context(), `select stop_reason from going_runs where id=$1`, id).Scan(&reason); err != nil || reason != row.reason || provider.Calls() != 0 {
				t.Fatalf("grant ended with %s and %d prose requests: %v", reason, provider.Calls(), err)
			}
		})
	}
}
