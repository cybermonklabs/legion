package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// This is the whole-daemon R8 driver. It runs off-pod: real Dispatch, PostgreSQL,
// NATS and Git, the normal outbox and intake, and the existing fake worker runtime.
// The agents' fuzzy decisions are played by the test, not inferred by the daemon.
func TestAForwardMergeAfterTheLastStep(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, kind                                    string
		conflict, request, rerun, returns, noReviewer bool
	}{
		{name: "01_clean", kind: "clean"},
		{name: "02_conflict_preserves_change", kind: "conflict", conflict: true, request: true},
		{name: "03_conflict_changes_check_input", kind: "conflict-fixture", conflict: true, rerun: true},
		{name: "04_behavioral_resolution_without_check_input", kind: "conflict-behavior", conflict: true},
		{name: "05_unsolicited_conflict", kind: "conflict", conflict: true},
		{name: "06_approval_identity", kind: "conflict", conflict: true},
		{name: "07_fault_returns_through_merger", kind: "fault", conflict: true, returns: true},
		{name: "08_single_parent_comment", kind: "comment"},
		{name: "09_single_parent_behavior_returns", kind: "behavior", returns: true},
		{name: "10_cached_github_verdict", kind: "conflict", conflict: true},
		{name: "11_edit_inside_clean_merge", kind: "edited"},
		{name: "12_single_parent_check_input", kind: "fixture", rerun: true},
		{name: "13_no_review_step", kind: "conflict", conflict: true, noReviewer: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := fixturegit.NewForwardHistory(t, tc.conflict)
			proof := newLiveProofOn(t, workflowNATS(t))
			if tc.noReviewer {
				prompt := filepath.Join(t.TempDir(), "checker.md")
				if err := os.WriteFile(prompt, []byte("Read the change and report pass or fail.\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				proof.cfg.Roles = []config.Role{{Name: "checker", Type: "testing", PromptFile: prompt, GitHubApp: config.RoleAppReview}}
			}
			r := newOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
			r.tune = func(o *overrides) {
				o.forwardOrigin = func(context.Context, ghrepo.Repository) workspace.ReviewOrigin {
					return workspace.OriginWithToken(f.Dir, func() (string, error) { return "fixture-read-lease", nil }, r.cfg.StateDir)
				}
			}
			r.restart()
			steps := []string{"implementer", "tester", "reviewer", "acceptance:owner"}
			if tc.noReviewer {
				steps = []string{"implementer", "checker"}
			}
			r.givePlan(steps...)
			r.document("verification.md", "# Verification\n\n:::check{#local-input surface=\"cli\" when=\"before_merge\" run=\"git show HEAD:fixture.txt\"}\nThe fixture starts with pass.\n:::\n\n:::check{#unchanged-input surface=\"cli\" when=\"before_merge\" run=\"git show HEAD:unchanged.txt\"}\nThe independent input is stable.\n:::\n")
			r.openGate(phase.Implementing)
			r.github.open("legion/"+r.key, r.number)
			setForwardGitHub(r, f.Old, false)
			next := phase.Testing
			if tc.noReviewer {
				next = phase.Step
			}
			r.work(claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: f.Old}, next)
			var reviewer *stepClaimant
			if tc.noReviewer {
				r.work("checker", "", api.HandoffCompleteRequest{Summary: "checked", Verdict: "pass", Commit: f.Old}, phase.Merging)
			} else {
				r.work(claim.RoleTester, "test", api.HandoffCompleteRequest{Summary: "tested", Verdict: "pass", Commit: f.Old}, phase.Reviewing)
				runForwardCheck(t, r, f, f.Old, "local-input", false)
				runForwardCheck(t, r, f, f.Old, "unchanged-input", false)
				reviewer = r.worker(claim.RoleReviewer)
				reviewer.take()
				reviewer.endTurn()
				r.approveAt(reviewer, r.number, f.Old)
				r.waitPhase(phase.Accepting)
				r.accept()
			}
			merger := r.worker(claim.RoleMerger)
			takeText(merger)
			merger.endTurn()
			// Complete and rate the phase-independent retro so no earlier turn can hold a return.
			r.retro()
			r.github.mu.Lock()
			r.github.requireCI, r.github.ciHead = true, f.Old
			r.github.mu.Unlock()
			r.waitSteps("the retro's final step record before the forward merge", func(got stepRecordsRead) error {
				if got.find("retro", 0, 1).EndedAt == nil {
					return fmt.Errorf("retro has not ended in the step records")
				}
				return nil
			})
			before, err := r.readSteps()
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(tc.name, "10_") && !readForwardGitHub(t, r) {
				t.Fatal("the cached old-head verdict was not clean")
			}
			// main moves only now, after the task's last step passed.
			head := f.MakeForwardHead(t, tc.kind)
			if strings.HasPrefix(tc.name, "05_") {
				setForwardGitHub(r, f.Old, true)
				if readForwardGitHub(t, r) {
					t.Fatal("the merger did not read DIRTY before its unsolicited merge")
				}
			}
			if tc.request {
				setForwardGitHub(r, f.Old, true)
				// A real head read queues the second conflicting read. The normal outbox
				// waits its minute, and only that second read asks the merger.
				r.publishSynchronizeOf(r.number, r.key, f.Old, "main", r.title(), time.Now().UTC())
				testwait.Eventually(t, "two GitHub reads to ask the merger for the forward merge", func() bool {
					return strings.Contains(forwardSaid(r, claim.RoleMerger), "a second read of GitHub confirmed it")
				})
			}
			if tc.noReviewer {
				for _, c := range r.d.claims() {
					if c.Token == r.token(claim.RoleReviewer) {
						t.Fatalf("a reviewer already ran: %+v", c)
					}
				}
			}
			setForwardGitHub(r, head, false)
			r.publishSynchronizeOf(r.number, r.key, head, "main", r.title(), time.Now().UTC())
			want := record.ForwardNeedsReview
			if tc.kind == "clean" {
				want = record.ForwardClean
			}
			waitForwardDecision(t, r, head, want)
			if tc.kind == "clean" {
				testwait.Eventually(t, "the clean-head instruction to the merger", func() bool { return strings.Contains(forwardSaid(r, claim.RoleMerger), "It needs no new review.") })
				if said := forwardSaid(r, claim.RoleReviewer); strings.Contains(said, "read the new head") {
					t.Fatalf("clean merge requested a read: %s", said)
				}
				if said := forwardSaid(r, claim.RoleMerger); strings.Contains(said, "waits for the reviewer's approval") {
					t.Fatalf("clean merge waits for an approval: %s", said)
				}
			} else {
				// A started reviewer's task is the read's only copy, and a live reviewer gets the
				// read as a kept role message.
				var request string
				if tc.noReviewer {
					// worker registers a genuinely new spawn. No old reviewer claim/session exists.
					reviewer = r.worker(claim.RoleReviewer)
					if request = takeText(reviewer); !strings.Contains(request, head) {
						t.Fatalf("the new reviewer got no read task: %s", request)
					}
					reviewer.endTurn()
				}
				testwait.Eventually(t, "the independent read and the merger's wait", func() bool {
					if reviewer != nil {
						if launch := lastLaunch(t, r.rt, reviewer.token); launch.BootToken != reviewer.bootToken {
							reviewer.attach(launch)
						}
					}
					return (tc.noReviewer || strings.Contains(forwardSaid(r, claim.RoleReviewer), "read the new head")) &&
						strings.Contains(forwardSaid(r, claim.RoleMerger), "waits for the reviewer's approval")
				})
				if !tc.noReviewer {
					request = forwardSaid(r, claim.RoleReviewer)
				}
				for _, fact := range []string{f.Old, head, "for both behavior and the inputs of each check", "Keep the other passes"} {
					if !strings.Contains(request, fact) {
						t.Fatalf("read request omits %q: %s", fact, request)
					}
				}
				// Reports are Dispatch comments, not review decisions. All three report cases
				// assert the persisted hold and the absence of a release after the report.
				report := "The resolution preserves the change."
				if tc.rerun {
					report = "The fixture input of check local-input changed. Keep check unchanged-input's earlier pass."
				}
				if strings.HasPrefix(tc.name, "04_") {
					report = "The resolution changes behavior but no check input. I reviewed the changed behavior."
				}
				if tc.returns {
					report = "Fault: the new head changes the required behavior."
				}
				r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/comments", map[string]any{"body": report}, http.StatusCreated, nil)
				r.waitProcessed(r.publishReviewBy(r.number, head, "COMMENTED", reviewAppLogin, legionFooter(reviewer.session, head)))
				assertForwardHeld(t, r, head)
				if strings.HasPrefix(tc.name, "06_") {
					for _, wrong := range []struct{ session, named, state, app string }{
						{merger.session, head, "APPROVED", reviewAppLogin},
						{r.worker(claim.RoleImplementer).session, head, "APPROVED", reviewAppLogin},
						{reviewer.session, f.Old, "APPROVED", reviewAppLogin},
						{reviewer.session, head, "COMMENTED", reviewAppLogin},
						{reviewer.session, head, "APPROVED", implementerLogin},
						{reviewer.session, head, "APPROVED", stepRecordsPerson},
					} {
						r.waitProcessed(r.publishReviewBy(r.number, wrong.named, wrong.state, wrong.app, legionFooter(wrong.session, wrong.named)))
						assertForwardHeld(t, r, head)
					}
				}
				if tc.returns {
					merger.ownTurn()
					status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: merger.grant(), To: phase.Implementing, Reason: report}, false)
					if status != http.StatusOK {
						t.Fatalf("return with the fault = %d %s", status, body)
					}
					merger.endTurn()
					r.waitPhase(phase.Implementing)
					if task := takeText(r.worker(claim.RoleImplementer)); !strings.Contains(task, report) {
						t.Fatalf("the return lost the fault: %s", task)
					}
					if pr := r.pullRequest(); pr.State != record.PullRequestOpen {
						t.Fatal("the faulty pull request merged")
					}
					assertNoForwardRound(t, r)
					return
				}
				if tc.rerun {
					// This is the tester's real check of the new head, outside CI, not a new
					// testing step. Its result is recorded through Dispatch before approval.
					if !strings.Contains(request, "run only that check again at the new head and record it") {
						// The fake reviewer follows the request. A request that omits
						// the rerun must not let an unread check input reach the merger.
						r.approveAt(reviewer, r.number, head)
						waitForwardDecision(t, r, head, record.ForwardApproved)
						testwait.Eventually(t, "the premature approval to reach the merger", func() bool {
							return strings.Contains(forwardSaid(r, claim.RoleMerger), "approval stands on the exact head "+head)
						})
						t.Fatal("approval stands before the affected check ran")
					}
					runForwardCheck(t, r, f, head, "local-input", false)
					runForwardCheck(t, r, f, head, "unchanged-input", true)
					assertForwardHeld(t, r, head)
				}
				r.approveAt(reviewer, r.number, head)
				waitForwardDecision(t, r, head, record.ForwardApproved)
				testwait.Eventually(t, "the exact-head approval to reach the merger", func() bool {
					return strings.Contains(forwardSaid(r, claim.RoleMerger), "approval stands on the exact head "+head)
				})
				if strings.HasPrefix(tc.name, "04_") && strings.Contains(forwardSaid(r, claim.RoleTester), head) {
					t.Fatal("the behavioral resolution asked for an unaffected check")
				}
				if pr := r.pullRequest(); pr.MergeForward.Read.Session != reviewer.session {
					t.Fatal("the approval lost its reviewer session")
				}
			}
			assertNoForwardRound(t, r)
			after, err := r.readSteps()
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("a forward read restarted a step:\nbefore %+v\nafter %+v", before, after)
			}
			if r.d.state().Issues[r.key].Phase != phase.Merging {
				t.Fatal("the read moved the task out of merging")
			}
			// The merger waits for the required check at this exact head. Only its later
			// settlement lets the fake GitHub merge, which the normal intake observes.
			r.publishSettlementOf(r.number, head, 9001, []string{"ci"}, nil)
			f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "main")
			f.Runner.Run(f.Dir, "git", "merge", "--quiet", "--no-ff", "-m", "merge approved change", head)
			r.github.mu.Lock()
			r.github.ciHead = head
			r.github.mu.Unlock()
			r.github.merged(r.number)
			r.waitProcessed(r.publishMergeOf(r.number, r.key, head, "main"))
			r.waitPhaseOf(r.key, phase.Verifying, phase.Done)
		})
	}
}

func setForwardGitHub(r *ownerStepsRig, head string, conflict bool) {
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	p := r.github.find(r.number)
	p.head, p.conflict, p.updated = head, conflict, time.Now().UTC()
}

func forwardSaid(r *ownerStepsRig, role claim.Role) string {
	var body strings.Builder
	for _, said := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(role))) {
		body.WriteString(said.Payload)
		body.WriteByte('\n')
	}
	return body.String()
}

func waitForwardDecision(t *testing.T, r *ownerStepsRig, head, state string) {
	t.Helper()
	testwait.Eventually(t, "the head-specific decision "+state, func() bool {
		pr := r.pullRequest()
		if got := r.d.state().Issues[r.key].Phase; got != phase.Merging {
			t.Fatalf("head-specific decision left the task in %s", got)
		}
		if state != record.ForwardApproved && pr != nil && pr.HeadSHA == head && pr.MergeForward != nil && pr.MergeForward.Read != nil && pr.MergeForward.Read.State != "" &&
			pr.MergeForward.Read.State != state {
			t.Fatalf("head-specific decision = %s, want %s", pr.MergeForward.Read.State, state)
		}
		return pr != nil && pr.HeadSHA == head && pr.MergeForward != nil && pr.MergeForward.Read != nil && pr.MergeForward.Read.State == state
	})
}

func assertForwardHeld(t *testing.T, r *ownerStepsRig, head string) {
	t.Helper()
	pr := r.pullRequest()
	if pr == nil || pr.MergeForward == nil || pr.MergeForward.Read == nil || pr.MergeForward.Read.State != record.ForwardNeedsReview {
		t.Fatalf("head %s no longer waits for approval: %+v", head, pr)
	}
	if strings.Contains(forwardSaid(r, claim.RoleMerger), "approval stands on the exact head "+head) {
		t.Fatal("a report or unrelated review released the merger")
	}
	if r.d.state().Issues[r.key].Phase != phase.Merging {
		t.Fatal("the waiting head left merging")
	}
}

func assertNoForwardRound(t *testing.T, r *ownerStepsRig) {
	t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		counts, err := r.records.ReturnCounts(ctx, tx, r.key, 1, "a")
		if err == nil && counts.Rounds != 0 {
			return fmt.Errorf("forward read counted %d review rounds", counts.Rounds)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func runForwardCheck(t *testing.T, r *ownerStepsRig, f fixturegit.ForwardHistory, head, check string, carried bool) {
	t.Helper()
	file, want := "fixture.txt", "pass"
	if check == "unchanged-input" {
		file, want = "unchanged.txt", "stable"
	}
	observed := "carried from " + f.Old + ": the independent input is unchanged"
	if !carried {
		got := strings.TrimSpace(f.Runner.Run(f.Dir, "git", "show", head+":"+file))
		if !strings.HasPrefix(got, want) {
			t.Fatalf("%s at %s = %q, want %q", check, head, got, want)
		}
		observed = "git read " + file + " at " + head + ": " + got
	}
	tester := r.worker(claim.RoleTester)
	status, answer := r.agent(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": tester.session}, "check": check, "role": "tester", "verdict": "pass", "commit": head,
		"surface": "cli", "run": "git show <head>:" + file, "observed": observed, "negative_control": "a different value fails the comparison",
	})
	if status != http.StatusCreated {
		t.Fatalf("record %s at %s = %d %s", check, head, status, answer)
	}
}

// readForwardGitHub is the merger's own read, independent of the daemon's two
// conflict reads. It reaches the fake's HTTP route, not the durable decision.
func readForwardGitHub(t *testing.T, r *ownerStepsRig) bool {
	t.Helper()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("%s/repos/%s/pulls/%d", r.github.url, liveRepo, r.number), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var read struct {
		Mergeable bool   `json:"mergeable"`
		State     string `json:"mergeable_state"`
	}
	if err := json.NewDecoder(response.Body).Decode(&read); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("merger's GitHub read = %d", response.StatusCode)
	}
	return read.Mergeable && read.State == "clean"
}
