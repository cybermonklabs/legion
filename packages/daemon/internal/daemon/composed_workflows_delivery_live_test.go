//go:build e2e

package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedCloseBlocker struct {
	Rule  string   `json:"rule"`
	Keys  []string `json:"keys"`
	Count int      `json:"count"`
}

type composedCloseRecord struct {
	Issue            string       `json:"issue"`
	RequestID        string       `json:"request_id"`
	ExpectedRevision *int64       `json:"expected_revision"`
	Actor            scratchActor `json:"actor"`
	Outcome          string       `json:"outcome"`
	Code             *string      `json:"code"`
	Revision         *int64       `json:"revision"`
	AnsweredAt       time.Time    `json:"answered_at"`
}

type composedCloseState struct {
	Issue       string                 `json:"issue"`
	Revision    *int64                 `json:"revision"`
	State       string                 `json:"state"`
	Blockers    []composedCloseBlocker `json:"blockers"`
	Disposition *string                `json:"disposition"`
	Request     *composedCloseRecord   `json:"request"`
}

func (f *composedOutside) readClose(label, issue string) composedCloseState {
	f.t.Helper()
	path := "/api/v2/issues/" + issue + "/close"
	status, body := dispatchAnswerAs(f.t, f.board.base, http.MethodGet, path, nil, asPerson)
	var current composedCloseState
	if status != http.StatusOK || json.Unmarshal(body, &current) != nil || current.Issue != issue ||
		current.Revision == nil || *current.Revision < 0 || current.Blockers == nil ||
		(current.State != "open" && current.State != "closed") {
		composedCapture(f.t, f.name+"-"+label+".json", map[string]any{
			"issue": issue, "path": path, "status": status, "verified_close": "UNKNOWN", "body": string(body),
		})
		f.t.Fatalf("UNKNOWN: %s did not serve typed verified-close state for %s: HTTP %d %s", path, issue, status, body)
	}
	composedCapture(f.t, f.name+"-"+label+".json", json.RawMessage(body))
	return current
}

func (f *composedOutside) closeRequest(label string, team composedTeam, state composedCloseState, requestID string, want ...int) composedCloseRecord {
	f.t.Helper()
	client := f.clients[team.rig]
	session := dispatch.DaemonSession(team.rig.cfg.Project)
	answer := f.callWith(client, label, http.MethodPost, "/api/v2/issues/"+state.Issue+"/close", map[string]any{
		"request_id": requestID, "expected_revision": *state.Revision,
	}, want...)
	var receipt composedCloseRecord
	if err := json.Unmarshal(answer, &receipt); err != nil || receipt.Issue != state.Issue || receipt.RequestID != requestID ||
		receipt.ExpectedRevision == nil || *receipt.ExpectedRevision != *state.Revision || receipt.Revision == nil ||
		receipt.Actor != (scratchActor{Kind: "session", ID: session}) || receipt.AnsweredAt.IsZero() {
		f.t.Fatalf("close response does not identify %s's request, revision and daemon: %s (%v)", state.Issue, answer, err)
	}
	return receipt
}

func (f *composedOutside) refuseOpenChild(team composedTeam, child string) {
	f.t.Helper()
	for try := range 8 {
		state := f.readClose("open-child-close-basis", team.issue)
		named := slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
			return blocker.Rule == "CLOSE_CHILD_OPEN" && blocker.Count == 1 && slices.Equal(blocker.Keys, []string{child})
		})
		if state.State != "open" || !named {
			f.t.Fatalf("close basis omitted the original open child %s of %s: %+v", child, team.issue, state)
		}
		refusal := f.closeRequest("aggregate-close-refused-"+strconv.Itoa(try+1), team, state, uuid.NewString(), http.StatusConflict)
		if refusal.Outcome != "refused" || refusal.Code == nil {
			f.t.Fatalf("the aggregate close did not retain its refusal: %+v", refusal)
		}
		if *refusal.Code == "CLOSE_REVISION_STALE" && *refusal.Revision > *state.Revision {
			continue
		}
		if *refusal.Code != "CLOSE_CHILD_OPEN" {
			f.t.Fatalf("the aggregate close refused with %s, want CLOSE_CHILD_OPEN", *refusal.Code)
		}
		if after := f.readClose("aggregate-still-open", team.issue); after.State != "open" || after.Disposition != nil {
			f.t.Fatalf("refusing the aggregate close changed its disposition: %+v", after)
		}
		return
	}
	f.t.Fatal("the aggregate revision kept changing before the open-child refusal could be checked")
}

func (f *composedOutside) verifyClose(team composedTeam) string {
	f.t.Helper()
	var state composedCloseState
	var receipt composedCloseRecord
	var requestID string
	for try := range 8 {
		state = f.readClose("pre-verified-close", team.issue)
		if state.State == "closed" {
			actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(team.rig.cfg.Project)}
			if state.Disposition == nil || *state.Disposition != "verified" || state.Request == nil ||
				(state.Request.Outcome != "closed" && state.Request.Outcome != "already_closed") || state.Request.Issue != team.issue || state.Request.Actor != actor ||
				state.Request.ExpectedRevision == nil || state.Request.Revision == nil || state.Request.RequestID == "" {
				f.t.Fatalf("the concurrent close did not keep the original verified receipt: %+v", state)
			}
			receipt = *state.Request
			requestID = receipt.RequestID
			state.Revision = receipt.ExpectedRevision
			break
		}
		if len(state.Blockers) != 0 {
			f.t.Fatalf("verified-close fixture is not ready at the writer: %+v", state)
		}
		requestID = uuid.NewString()
		receipt = f.closeRequest("verified-close-"+strconv.Itoa(try+1), team, state, requestID, http.StatusOK, http.StatusConflict)
		if (receipt.Outcome == "closed" || receipt.Outcome == "already_closed") && receipt.Code == nil {
			break
		}
		if receipt.Code == nil || *receipt.Code != "CLOSE_REVISION_STALE" || receipt.Outcome != "refused" ||
			*receipt.Revision <= *state.Revision {
			f.t.Fatalf("Dispatch refused close for a reason other than a newer revision: %+v", receipt)
		}
	}
	if (receipt.Outcome != "closed" && receipt.Outcome != "already_closed") || receipt.Code != nil {
		f.t.Fatalf("Dispatch did not verify the original close after repeated revision changes: %+v", receipt)
	}
	after := f.readClose("verified-close-current", team.issue)
	if after.State != "closed" || after.Disposition == nil || *after.Disposition != "verified" || after.Request == nil || after.Request.Actor != receipt.Actor ||
		after.Request.RequestID != requestID && (after.Request.Outcome != "already_closed" ||
			after.Request.Revision == nil || *after.Request.Revision != *receipt.Revision) {
		f.t.Fatalf("Dispatch did not retain the canonical verified close: %+v", after)
	}
	replay := f.closeRequest("verified-close-replay", team, state, requestID, http.StatusOK)
	if replay.Outcome != receipt.Outcome || !replay.AnsweredAt.Equal(receipt.AnsweredAt) || *replay.Revision != *receipt.Revision {
		f.t.Fatalf("replaying the original close changed its recorded answer: first %+v, replay %+v", receipt, replay)
	}
	if receipt.Outcome == "already_closed" {
		return f.verifiedCloseEvent(team.issue, "", receipt.Actor)
	}
	return f.verifiedCloseEvent(team.issue, requestID, receipt.Actor)
}

func (f *composedOutside) verifyRootClose(team composedTeam) string {
	f.t.Helper()
	root, ok := team.rig.architects[team.issue]
	if !ok || root.session == "" || root.secret == "" {
		f.t.Fatalf("UNKNOWN: no registered architect for root %s", team.issue)
	}
	before := len(f.proxy.landedSince(0))
	status, body := team.rig.d.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
		"grantId": sessionGrants(f.t, team.rig.d, root.session, root.secret, team.issue)(),
		"issue":   team.issue,
		"reason":  "The original document and its verification are complete.",
	}, false)
	if status != http.StatusOK {
		f.t.Fatalf("the original architect could not close %s: HTTP %d %s", team.issue, status, body)
	}
	var closed composedCloseState
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the root's verified close through the running daemon", func() bool {
		closed = f.readClose("root-verified-close", team.issue)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(team.rig.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Issue != team.issue || closed.Request.Outcome != "closed" || closed.Request.Actor != actor {
		f.t.Fatalf("the running daemon did not record a verified close for its original root: %+v", closed)
	}
	requests := f.proxy.landedSince(before)
	if !slices.ContainsFunc(requests, func(request proxyRecord) bool {
		return request.Method == http.MethodPost && request.Route == "/api/v2/issues/"+team.issue+"/close" &&
			request.Status == http.StatusOK
	}) {
		f.t.Fatalf("no actual verified-close POST reached Dispatch for %s: %+v", team.issue, requests)
	}
	return f.verifiedCloseEvent(team.issue, closed.Request.RequestID, actor)
}

func (f *composedOutside) verifiedCloseEvent(issue, requestID string, actor scratchActor) string {
	f.t.Helper()
	var seen []scratchEvent
	for _, event := range scratchEventsOf(f.t, f.board.base, issue) {
		if event.Type != "issue.closed" {
			continue
		}
		var envelope struct {
			Close struct {
				Disposition string       `json:"disposition"`
				RequestID   string       `json:"request_id"`
				Actor       scratchActor `json:"actor"`
			} `json:"close"`
		}
		if err := json.Unmarshal(event.Payload, &envelope); err != nil {
			f.t.Fatal(err)
		}
		if envelope.Close.Disposition == "verified" && envelope.Close.Actor == actor &&
			envelope.Close.RequestID != "" && (requestID == "" || envelope.Close.RequestID == requestID) {
			seen = append(seen, event)
		}
	}
	if len(seen) != 1 || seen[0].ID <= 0 {
		f.t.Fatalf("UNKNOWN: expected exactly one verified issue.closed event for %s/%s, got %d", issue, requestID, len(seen))
	}
	composedCapture(f.t, f.name+"-verified-close-event.json", seen[0])
	return strconv.FormatInt(seen[0].ID, 10)
}

type composedFinalization struct {
	Repository string                  `json:"repository"`
	Number     int                     `json:"number"`
	Head       string                  `json:"head"`
	Merge      string                  `json:"merge"`
	State      string                  `json:"state"`
	Base       string                  `json:"base"`
	Protected  bool                    `json:"protected"`
	Evidence   string                  `json:"-"`
	Webhook    composedDeliveryWebhook `json:"-"`
}

type composedPull struct {
	issue, branch, head, base string
	number                    int
	object                    map[string]any
}

type composedDeliveryWebhook struct {
	id   string
	body string
}

func (f *composedOutside) deliveryListener() *statesListener {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	head := f.gitHome.Head(f.t, "main")
	if _, err := conn.Exec(f.t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do nothing`, composedSourceRepo, head); err != nil {
		f.t.Fatal(err)
	}
	var recorded bool
	if err := conn.QueryRow(f.t.Context(), `select default_branch = 'main' and base_sha = $2
		from merge_window_repositories where repo = $1`, composedSourceRepo, head).Scan(&recorded); err != nil || !recorded {
		f.t.Fatalf("verify the isolated repository's default branch at %s: recorded=%t (%v)", head, recorded, err)
	}
	composedCapture(f.t, f.name+"-repository-default.json", map[string]string{
		"repository": composedSourceRepo, "default_branch": "main", "head": head,
	})
	dir := filepath.Join(composedEvidence(f.t), f.name+"-delivery")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	return startStatesListener(f.t, f.board.natsURL, dir)
}

func (f *composedOutside) openDeliveryPull(listener *statesListener, issue, branch, base string) composedPull {
	f.t.Helper()
	head := f.gitHome.Commit(f.t, branch, map[string]string{branch + ".txt": "work for " + issue + "\n"}, "Produce "+branch)
	return f.openDeliveryPullAt(listener, issue, branch, base, head)
}

// openDeliveryPullAt opens the pull request of branch, whose head the caller already made, into base.
func (f *composedOutside) openDeliveryPullAt(listener *statesListener, issue, branch, base, head string) composedPull {
	f.t.Helper()
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/pulls", map[string]string{
		"head": branch, "base": base, "title": issue + " " + branch, "body": issue,
	}, func(*http.Request) {})
	var object map[string]any
	if status != http.StatusCreated || json.Unmarshal(answer, &object) != nil {
		f.t.Fatalf("open %s pull request: HTTP %d %s", issue, status, answer)
	}
	number, _ := object["number"].(float64)
	if number < 1 {
		f.t.Fatalf("the Git repository opened no numbered pull request: %s", answer)
	}
	pull := composedPull{issue: issue, number: int(number), branch: branch, head: head, base: base, object: object}
	object["user"] = map[string]any{"login": "composed-worker", "type": "User"}
	object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	f.deliveryObservation(listener, "opened", pull, object)
	return pull
}

func (f *composedOutside) deliveryObservation(listener *statesListener, action string, pull composedPull, object map[string]any) composedDeliveryWebhook {
	f.t.Helper()
	base, _ := object["base"].(map[string]any)
	revision, _ := base["sha"].(string)
	commits, err := f.gitHome.PullCommits(revision, pull.head)
	if err != nil || len(commits) == 0 {
		f.t.Fatalf("read the original pull's commits at %s..%s: %v, %v", revision, pull.head, commits, err)
	}
	f.pullObservations.Store(pull.path()+"/commits", commits)
	f.pullObservations.Store(pull.path(), maps.Clone(object))
	body, err := json.Marshal(map[string]any{
		"action": action, "number": pull.number, "pull_request": object,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": "composed-worker", "type": "User"},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	notice := composedDeliveryWebhook{id: uuid.NewString(), body: string(body)}
	listener.postEncoded("pull_request", notice.id, body)
	return notice
}

func (p composedPull) path() string {
	return "/repos/" + composedSourceRepo + "/pulls/" + strconv.Itoa(p.number)
}

func (p composedPull) result() *report.ResultPullRequest {
	return &report.ResultPullRequest{Repository: composedSourceRepo, Number: p.number}
}

func (f *composedOutside) landDeliveryPull(listener *statesListener, label string, pull composedPull, protected bool) composedFinalization {
	f.t.Helper()
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/merges", map[string]string{
		"head": pull.branch, "base": pull.base,
	}, func(*http.Request) {})
	var landed struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &landed) != nil || len(landed.Parents) != 2 ||
		landed.Parents[1].SHA != pull.head || f.gitHome.Head(f.t, pull.base) != landed.SHA {
		f.t.Fatalf("the repository did not land the exact head %s into %s: HTTP %d %s", pull.head, pull.base, status, answer)
	}
	object := maps.Clone(pull.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, landed.SHA
	object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	webhook := f.deliveryObservation(listener, "closed", pull, object)
	want := composedFinalization{Repository: composedSourceRepo, Number: pull.number, Head: pull.head, Merge: landed.SHA,
		State: "merged", Base: pull.base, Protected: protected}
	var event scratchEvent
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		for _, seen := range scratchEventsOf(f.t, f.board.base, pull.issue) {
			if seen.Type != "pull_request.finalized" {
				continue
			}
			var payload composedFinalization
			if err := json.Unmarshal(seen.Payload, &payload); err != nil {
				f.t.Fatal(err)
			}
			if payload.Number == pull.number && payload.Repository == composedSourceRepo {
				if payload != want || seen.ID <= 0 || seen.Actor != (scratchActor{Kind: "system", ID: "pull-request-finalized"}) {
					f.t.Fatalf("finalization was not attributed to the exact protected delivery: got %+v, want %+v", payload, want)
				}
				event = seen
				return true
			}
		}
		return false
	}) {
		composedCapture(f.t, f.name+"-"+label+"-unknown.json", map[string]any{"issue": pull.issue, "git_merge": landed.SHA, "finalization": "UNKNOWN"})
		f.t.Fatalf("UNKNOWN: Dispatch did not publish an attributed pull_request.finalized for %s/%s#%d", pull.issue, composedSourceRepo, pull.number)
	}
	composedCapture(f.t, f.name+"-"+label+"-finalization.json", event)
	want.Evidence = strconv.FormatInt(event.ID, 10)
	want.Webhook = webhook
	return want
}

func assertComposedChildInput(t *testing.T, view composedOutsideWorkflow, consumer composedWorker, child, evidence string) {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt struct {
			ID         string `json:"id"`
			Definition struct {
				Inputs []struct {
					Issue    string `json:"issue"`
					Evidence string `json:"evidence"`
				} `json:"dependency_inputs"`
			} `json:"definition"`
		}
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID == consumer.start.Attempt {
			if len(attempt.Definition.Inputs) != 1 || attempt.Definition.Inputs[0].Issue != child || attempt.Definition.Inputs[0].Evidence != evidence {
				t.Fatalf("the resumed consumer did not receive the original child's verified close %s/%s: %+v", child, evidence, attempt.Definition.Inputs)
			}
			return
		}
	}
	t.Fatalf("UNKNOWN: Dispatch did not enumerate consuming attempt %s for %s", consumer.start.Attempt, view.Issue)
}

func composedDeliveryTasks(pull composedPull, workID, checkID string) []map[string]any {
	original := composedOutsideTask(workID)
	original["merges"], original["repository"], original["pull_request"] = true, composedSourceRepo, pull.number
	check := composedTaskAs(checkID, "tester", workID)
	check["attests"] = []string{workID}
	return []map[string]any{original, check}
}

func (f *composedOutside) passDeliveryCheck(pull composedPull, task string) (composedWorkerStart, report.Receipt) {
	f.t.Helper()
	checker := f.worker(f.home, pull.issue, "tester")
	f.assertStart(checker, pull.issue, f.workflow("delivery-check-start", pull.issue).slot(f.t, task))
	return checker.start, f.report(checker, report.Facts{Summary: "Independent pass on the original delivery head", Verdict: "pass", Commit: pull.head, Body: `{}`})
}
