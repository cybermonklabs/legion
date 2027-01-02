package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestGroupedReturnPlanAndJoinReport(t *testing.T) {
	t.Parallel()
	setup := prepareGroupedReturn(t)
	t.Logf("Dispatch retained join attempt %s and report %s at %s#%d commit %s",
		setup.join.Run, setup.join.ID, liveRepo, setup.pull, setup.join.Commit)
}

func TestGroupedTaskReportsDoNotReturnWorkDuringDaemonOutage(t *testing.T) {
	t.Parallel()
	for _, first := range []int{0, 1} {
		t.Run([]string{"tester_first", "reviewer_first"}[first], func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			front := httptest.NewServer(mux)
			t.Cleanup(front.Close)
			setup := prepareGroupedReturnWith(t, groupedReturnOptions{ci: true, close: true}, "DISPATCH_PROOF_ORIGINS="+front.URL)
			r, client := setup.rig, setup.client
			a, b, j := setup.a, setup.b, setup.join
			joined, pull := j.Commit, setup.pull

			tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, pull)
			reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, pull)
			view := readTypedPlan(t, client, r.key)
			inputs := []dispatch.WorkflowInput{{Attempt: a.Run, Attests: true}, {Attempt: b.Run, Attests: true}, {Attempt: j.Run, Attests: true}}
			requireAttestationInputs(t, view, tester.start.Run, inputs)
			requireAttestationInputs(t, view, reviewer.start.Run, inputs)
			if tester.saved.Session == reviewer.saved.Session || tester.saved.Session == a.Session ||
				tester.saved.Session == b.Session || tester.saved.Session == j.Session ||
				reviewer.saved.Session == a.Session || reviewer.saved.Session == b.Session || reviewer.saved.Session == j.Session {
				t.Fatal("the tester and reviewer must have separate sessions from each other and from the three producers")
			}

			passGroupedReturnCI(t, setup, joined, 1)
			recordAttestationCheck(r, joined, "fail")
			check := awaitAttestationCheck(r, client, joined, "no", "fail")
			requireGroupedReturnOpen(t, setup, "while its check stands failed at the first join")
			checks := []struct {
				task  attestationTask
				facts report.Facts
			}{
				{tester, report.Facts{Summary: "Test found that A fails the joined-input check.", Commit: joined, FailedTasks: []string{"a"}, Body: "{}"}},
				{reviewer, report.Facts{Summary: "Review found that A omits the required input validation.", Commit: joined, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"}},
			}
			var receipts [2]report.Receipt
			var waiting dispatch.WorkflowSnapshot
			withheld := make(map[int64]bool)
			for _, i := range []int{first, 1 - first} {
				if i != first {
					r.d.stop()
					removeGroupedReportWakes(t, r, setup.provider, receipts[first], withheld)
				}
				candidate := checks[i]
				receipt, err := candidate.task.send(t, client, candidate.facts)
				if err != nil || !receipt.ForLaunch(r.key, candidate.task.start.Run, candidate.task.start.Launch, candidate.task.saved.Session) ||
					receipt.Status == report.Historical || !receipt.Facts.SameAs(candidate.facts) {
					t.Fatalf("submit checker %s on joined pull #%d at %s = %+v (%v)", candidate.task.start.Run, pull, joined, receipt, err)
				}
				receipts[i] = receipt
				if i == first {
					waiting = readTypedPlan(t, client, r.key)
					requireNoGroupedReturn(t, waiting, a.Run, "while the other checker was still running")
					candidate.task.worker.endTurn()
				}
			}

			view = readTypedPlan(t, client, r.key)
			for i, receipt := range receipts {
				kept, err := client.RunReportReceipt(t.Context(), r.key, receipt.Run, receipt.ID)
				attempt := attestationAttempt(t, view, receipt.Run)
				if err != nil || kept.ID != receipt.ID || !kept.ForLaunch(r.key, receipt.Run, receipt.Launch, receipt.Session) ||
					kept.Status == report.Historical || !kept.Facts.SameAs(checks[i].facts) || attempt.Report == nil ||
					attempt.Report.ID != receipt.ID || attempt.Decision != "fail" {
					t.Fatalf("Dispatch did not retain checker %s's failed report %s during the outage: receipt %+v (%v), attempt %+v", receipt.Run, receipt.ID, kept, err, attempt)
				}
			}
			if decision := attestationAttempt(t, view, tester.start.Run); decision.CheckSerial != check.Serial {
				t.Fatalf("Dispatch used check serial %d for the tester, want failed serial %d at %s", decision.CheckSerial, check.Serial, joined)
			}
			requireNoGroupedReturn(t, view, a.Run, "while the daemon was down after both reports")
			requireAttestationResult(t, view, "b", b)
			removeGroupedReportWakes(t, r, setup.provider, receipts[1-first], withheld)
			decided := decideGroupedReturn(t, r, waiting, view, a.Run, receipts)

			returns := interceptGroupedReturns(r, mux, front.URL)
			proxied := typedPlanDispatchClient(t, r.cfg)
			requireNoGroupedReturn(t, readTypedPlan(t, proxied, r.key), a.Run, "before the restarted daemon sends the return")
			r.restartAttestation()
			firstReturn := returns.await(t, "the restarted daemon's first return request", 1)[0]
			var sent report.TaskTake
			decidedPath := "/api/v2/issues/" + r.key + "/tasks/" + decided.Task + "/take"
			if json.Unmarshal([]byte(firstReturn.input), &sent) != nil || firstReturn.path != decidedPath || firstReturn.query != "return=true" ||
				sent.Retry == nil || sent.Retry.Attempt != decided.Attempt || sent.Retry.Round == nil || sent.Retry.Round.ID != decided.Retry.Round ||
				!slices.Equal(sent.Retry.Findings, decided.Retry.Findings) {
				t.Fatalf("the restarted daemon's first return request went to %s?%s with %s, want the decided return of task %s attempt %s in round %s with findings %v",
					firstReturn.path, firstReturn.query, firstReturn.input, decided.Task, decided.Attempt, decided.Retry.Round, decided.Retry.Findings)
			}
			returns.answers(t, "the committed answer to the lost return reply", 1)
			r.d.stop()
			returns.reopen()
			r.restartAttestation()
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "one return of A after daemon restart", func() bool {
				view = readTypedPlan(t, client, r.key)
				id := typedPlanSlot(t, view, "a").Attempt
				return id != "" && id != a.Run
			})
			replayed := returns.answers(t, "a replay of the daemon's lost committed return reply", 2)
			var grant report.TaskGrant
			original, replay := replayed[0], replayed[1]
			if len(replayed) != 2 || original.status != http.StatusOK || original.restarted || !replay.restarted ||
				original.path != replay.path || original.query != replay.query || original.input != replay.input ||
				original.answer != replay.answer || original.status != replay.status || original.input != firstReturn.input ||
				json.Unmarshal([]byte(original.answer), &grant) != nil || grant.Attempt != typedPlanSlot(t, view, "a").Attempt {
				t.Fatalf("the restarted daemon did not replay the identical saved request and committed answer: first %+v, then %+v", original, replayed[1:])
			}
			t.Logf("Replayed the original return request and exact committed answer for attempt %s after restarting the requesting daemon", grant.Attempt)
			view = readTypedPlan(t, client, r.key)
			repair := attestationAttempt(t, view, typedPlanSlot(t, view, "a").Attempt)
			if groupedReturnAttempts(view) != 2 || repair.Previous != a.Run || len(repair.Findings) != 2 ||
				!slices.Contains(repair.Findings, receipts[0].ID) || !slices.Contains(repair.Findings, receipts[1].ID) {
				t.Fatalf("restart did not return A once with both findings %s and %s: %+v", receipts[0].ID, receipts[1].ID, repair)
			}
			for i, receipt := range receipts {
				kept, err := client.RunReportReceipt(t.Context(), r.key, receipt.Run, receipt.ID)
				if err != nil || kept.ID != receipt.ID ||
					!kept.ForLaunch(r.key, receipt.Run, receipt.Launch, receipt.Session) ||
					kept.Status == report.Historical || !kept.Facts.SameAs(receipt.Facts) {
					t.Fatalf("return replay changed checker %s's report %s: %+v (%v)", receipt.Run, receipt.ID, kept, err)
				}
				requireAttestationDispatchBinding(r, checks[i].task.start, receipt.Session)
			}
			checks[1-first].task.worker.endTurn()
			requireAttestationResult(t, view, "b", b)
			requireGroupedReturnOpen(t, setup, "after the return of A")
			finishGroupedReturn(t, setup, repair.ID, receipts)
			for _, seen := range returns.all() {
				var take report.TaskTake
				if seen.path != decidedPath || json.Unmarshal([]byte(seen.input), &take) != nil || take.Retry == nil ||
					take.Retry.Attempt != a.Run || take.RequestID != sent.RequestID {
					t.Fatalf("the daemon sent the return %s?%s with %s for %s, want only request %s returning A's attempt %s",
						seen.path, seen.query, seen.input, r.key, sent.RequestID, a.Run)
				}
			}
		})
	}
}

func TestGroupedTaskReturnSurvivesReplacingThePreviousDaemon(t *testing.T) {
	t.Parallel()
	for _, takeBeforeUpgrade := range []bool{false, true} {
		name := "return_after_upgrade"
		if takeBeforeUpgrade {
			name = "take_before_upgrade"
		}
		t.Run(name, func(t *testing.T) {
			setup := prepareGroupedReturn(t)
			r, client := setup.rig, setup.client
			head, pull := setup.join.Commit, setup.pull
			tester := takeAttestationTask(r, client, "t", claim.RoleTester, head, 0, pull)
			reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, head, pull)
			recordAttestationCheck(r, head, "fail")
			check := awaitAttestationCheck(r, client, head, "no", "fail")
			r.d.stop()

			tested, err := tester.send(t, client, report.Facts{Summary: "Test found that A fails.", Commit: head, FailedTasks: []string{"a"}, Body: "{}"})
			if err != nil || tested.ID == "" {
				t.Fatalf("record the failed test: %+v (%v)", tested, err)
			}
			withheld := make(map[int64]bool)
			removeGroupedReportWakes(t, r, setup.provider, tested, withheld)
			reviewed, err := reviewer.send(t, client, report.Facts{Summary: "Review found that A fails.", Commit: head, Verdict: "fail", FailedTasks: []string{"a"}, Body: "{}"})
			if err != nil || reviewed.ID == "" {
				t.Fatalf("record the failed review: %+v (%v)", reviewed, err)
			}
			view := readTypedPlan(t, client, r.key)
			requireNoGroupedReturn(t, view, setup.a.Run, "before the previous daemon asks for work")
			if observed := attestationAttempt(t, view, tester.start.Run); observed.CheckSerial != check.Serial {
				t.Fatalf("the test settled at serial %d, want %d", observed.CheckSerial, check.Serial)
			}
			removeGroupedReportWakes(t, r, setup.provider, reviewed, withheld)

			identity := sharedScratchBroker().withDaemonIdentity(nil)
			transport, err := settledDispatch(t.Context(), r.cfg, func(key string) string {
				value, _ := envValue(identity, key)
				return value
			}, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			legacy := roundtrip.Func(func(request *http.Request) (*http.Response, error) {
				request = request.Clone(request.Context())
				request.Header.Del(report.TaskReturnModeHeader)
				return transport.RoundTrip(request)
			})
			release := "51.0.0"
			if takeBeforeUpgrade {
				release = "50.0.3"
			}
			previous := dispatch.New(r.cfg.DispatchURL, 481, legacy, dispatch.Release(release))
			ready := typedPlanSlot(t, readTypedPlan(t, previous, r.key), "a")
			if !ready.Ready || ready.Attempt != setup.a.Run || ready.TeamRun == "" {
				t.Fatalf("the previous daemon could not restart A: %+v", ready)
			}
			var expected string
			if takeBeforeUpgrade {
				grant, err := previous.TakeTask(t.Context(), r.key, ready.Key, dispatch.TaskTake{
					TeamRun: ready.TeamRun, RequestID: "c6d4ece0-bdf7-4ea0-bf80-498088b4b399",
					ReadinessRevision: ready.ReadinessRevision, DependencyInputs: ready.DependencyInputs,
				})
				if err != nil || grant.Attempt == "" || grant.Attempt == setup.a.Run {
					t.Fatalf("the previous daemon's ordinary take gave %+v (%v)", grant, err)
				}
				expected = grant.Attempt
				if replacement := typedPlanSlot(t, readTypedPlan(t, previous, r.key), "a"); replacement.Attempt != expected || !replacement.LaunchReady {
					t.Fatalf("the previous daemon could not launch its new grant: %+v", replacement)
				}
			}

			rebindHeldPorts(t, &r.cfg)
			r.boot()
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the replacement daemon's boot to recover the returned task", func() bool {
				view = readTypedPlan(t, client, r.key)
				slot := typedPlanSlot(t, view, "a")
				return slot.Attempt != "" && slot.Attempt != setup.a.Run
			})
			for _, worker := range r.claims {
				worker.reconnect()
			}
			worker := takeAttestationTask(r, client, "a", claim.RoleImplementer, r.repo.Head(t, "main"), 0)
			view = readTypedPlan(t, client, r.key)
			repair := attestationAttempt(t, view, worker.start.Run)
			if groupedReturnAttempts(view) != 2 || repair.Previous != setup.a.Run || len(repair.Findings) != 2 ||
				!slices.Contains(repair.Findings, tested.ID) || !slices.Contains(repair.Findings, reviewed.ID) ||
				expected != "" && repair.ID != expected {
				t.Fatalf("the upgrade did not keep exactly one return with both reports %s and %s: %+v", tested.ID, reviewed.ID, repair)
			}
			requireAttestationResult(t, view, "b", setup.b)
		})
	}
}

func removeGroupedReportWakes(t *testing.T, r *tasksRig, database *pgx.Conn, receipt report.Receipt, withheld map[int64]bool) {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Query(ctx, `
		select related.id, related.seq, related.type, related.actor, related.payload
		from events accepted
		join events related on related.xmin = accepted.xmin and related.issue_key = accepted.issue_key
		where accepted.issue_key = $1 and accepted.type = $2
			and accepted.payload = jsonb_build_object('run', $3::text, 'receipt', $4::text)
			and not exists (
				select from events other
				where other.issue_key = accepted.issue_key and other.type = accepted.type and other.id <> accepted.id
					and other.seq between least(related.seq, accepted.seq) and greatest(related.seq, accepted.seq))
		order by related.seq desc`, receipt.Issue, report.Event, receipt.Run, receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scratchEvent, error) {
		var event scratchEvent
		err := row.Scan(&event.ID, &event.Seq, &event.Type, &event.Actor, &event.Payload)
		return event, err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := report.Wake{Run: receipt.Run, Receipt: receipt.ID}
	reportEvents := 0
	for _, event := range committed {
		if event.Type == report.Event {
			var wake report.Wake
			if json.Unmarshal(event.Payload, &wake) != nil || wake != want ||
				event.Actor != (scratchActor{Kind: "session", ID: receipt.Session}) {
				t.Fatalf("the committed report wake does not name the stopped daemon's checker: %+v", event)
			}
			reportEvents++
		}
	}
	if reportEvents != 1 {
		t.Fatalf("found %d acceptance events for final report %s, want one: %+v", reportEvents, receipt.ID, committed)
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range committed {
		if withheld[event.ID] {
			continue
		}
		subject := dispatchSubject(r.cfg.Project+"."+receipt.Issue, event.Type)
		message := testwait.Until(t, "committed event "+event.factID()+" on "+subject, func() (*jetstream.RawStreamMsg, bool) {
			for next := uint64(1); ; {
				m, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
				if err != nil {
					return nil, false
				}
				var envelope struct {
					Source  string `json:"source"`
					EventID string `json:"event_id"`
					Payload string `json:"payload"`
				}
				var seen scratchEvent
				if json.Unmarshal(m.Data, &envelope) == nil && envelope.Source == "dispatch" &&
					envelope.EventID == event.factID() &&
					json.Unmarshal([]byte(envelope.Payload), &seen) == nil && seen.Type == event.Type &&
					seen.ID == event.ID && seen.Seq == event.Seq && seen.Actor == event.Actor {
					return m, true
				}
				next = m.Sequence + 1
			}
		})
		if err := stream.DeleteMsg(ctx, message.Sequence); err != nil {
			t.Fatalf("withhold committed event %d from %s at stream sequence %d: %v", event.ID, subject, message.Sequence, err)
		}
		if _, err := stream.GetMsg(ctx, message.Sequence); !errors.Is(err, jetstream.ErrMsgNotFound) {
			t.Fatalf("the withheld notification for %d on %s was still readable: %v", event.ID, subject, err)
		}
		t.Logf("Withheld report %s's %s event %d at revision %d from %s, stream sequence %d",
			receipt.ID, event.Type, event.ID, event.Seq, subject, message.Sequence)
		withheld[event.ID] = true
	}
}

type groupedReturnHTTP struct {
	path, query, input, answer string
	status                     int
	restarted                  bool
}

type groupedReturnProxy struct {
	mu        sync.Mutex
	sent      []groupedReturnHTTP
	answered  []groupedReturnHTTP
	release   chan struct{}
	restarted atomic.Bool
}

func interceptGroupedReturns(r *tasksRig, mux *http.ServeMux, front string) *groupedReturnProxy {
	r.t.Helper()
	origin, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatal(err)
	}
	type requestKey struct{}
	p := &groupedReturnProxy{release: make(chan struct{})}
	lost := errors.New("drop the committed grouped return reply")
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.ModifyResponse = func(response *http.Response) error {
		seen, monitored := response.Request.Context().Value(requestKey{}).(groupedReturnHTTP)
		if !monitored {
			return nil
		}
		answer, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(answer))
		seen.answer, seen.status = string(answer), response.StatusCode
		p.mu.Lock()
		defer p.mu.Unlock()
		p.answered = append(p.answered, seen)
		if len(p.answered) == 1 {
			return lost
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, request *http.Request, err error) {
		if errors.Is(err, lost) {
			conn, _, hijackErr := http.NewResponseController(w).Hijack()
			if hijackErr == nil {
				_ = conn.Close()
				return
			}
			r.t.Errorf("could not lose the committed return reply: %v", hijackErr)
		}
		http.Error(w, "test proxy could not reach Dispatch", http.StatusBadGateway)
	}
	prefix := "/api/v2/issues/" + r.key + "/tasks/"
	mux.HandleFunc("/", func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost && strings.HasPrefix(request.URL.Path, prefix) && strings.HasSuffix(request.URL.Path, "/take") {
			payload, err := io.ReadAll(request.Body)
			_ = request.Body.Close()
			if err != nil {
				http.Error(w, "test proxy could not read the task take", http.StatusBadRequest)
				return
			}
			request.Body = io.NopCloser(bytes.NewReader(payload))
			var input report.TaskTake
			if request.URL.Query().Has("return") || json.Unmarshal(payload, &input) == nil && input.Retry != nil {
				seen := groupedReturnHTTP{path: request.URL.Path, query: request.URL.RawQuery, input: string(payload), restarted: p.restarted.Load()}
				p.mu.Lock()
				p.sent = append(p.sent, seen)
				hold := len(p.answered) != 0
				p.mu.Unlock()
				if hold {
					select {
					case <-p.release:
					case <-request.Context().Done():
						return
					}
					seen.restarted = p.restarted.Load()
				}
				request = request.WithContext(context.WithValue(request.Context(), requestKey{}, seen))
			}
		}
		proxy.ServeHTTP(w, request)
	})
	r.cfg.DispatchURL = front
	return p
}

func (p *groupedReturnProxy) reopen() {
	p.restarted.Store(true)
	close(p.release)
}

func (p *groupedReturnProxy) all() []groupedReturnHTTP {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

func (p *groupedReturnProxy) await(t *testing.T, what string, count int) []groupedReturnHTTP {
	t.Helper()
	return testwait.Until(t, what, func() ([]groupedReturnHTTP, bool) {
		seen := p.all()
		return seen, len(seen) >= count
	})
}

func (p *groupedReturnProxy) answers(t *testing.T, what string, count int) []groupedReturnHTTP {
	t.Helper()
	return testwait.Until(t, what, func() ([]groupedReturnHTTP, bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return slices.Clone(p.answered), len(p.answered) >= count
	})
}

type groupedReturnSetup struct {
	rig      *tasksRig
	client   *dispatch.HTTPClient
	a, b     report.Receipt
	join     report.Receipt
	pull     int
	provider *pgx.Conn
	ci       bool
	listener *idleRigListener
}

type groupedReturnOptions struct{ ci, close bool }

const groupedBuildCheck = "build-proof"

func prepareGroupedReturn(t *testing.T, dispatchEnv ...string) groupedReturnSetup {
	t.Helper()
	return prepareGroupedReturnWith(t, groupedReturnOptions{}, dispatchEnv...)
}

func prepareGroupedReturnWith(t *testing.T, options groupedReturnOptions, dispatchEnv ...string) groupedReturnSetup {
	t.Helper()
	env := append([]string{"DISPATCH_TEST_CREATE_STAGED=1"}, dispatchEnv...)
	var listener *idleRigListener
	var configure func(*tasksRig)
	if options.close {
		configure = func(r *tasksRig) {
			listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "grouped-return", "ENVOY_WEBHOOKS=github",
				"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
			r.cfg.EnvoyURL = listener.url
			r.githubApp.mu.Lock()
			r.githubApp.exactMints = true
			r.githubApp.mu.Unlock()
		}
	}
	r, client := newConfiguredAttestationRig(t, configure, env...)
	branch := claim.IssueBranch(r.key)
	branchA, branchB, joinedBranch := branch+".a", branch+".b", branch+".join"
	base := r.repo.Head(t, "main")
	headA := r.repo.Commit(t, branchA, map[string]string{"a.txt": "broken input A\n"}, "Implement A")
	headB := r.repo.Commit(t, branchB, map[string]string{"b.txt": "working input B\n"}, "Implement B")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinedBranch, headA)
	joined := mergeAttestationInput(r, joinedBranch, branchB)
	if r.ancestor(headA, headB) || r.ancestor(headB, headA) || !r.ancestor(headA, joined) || !r.ancestor(headB, joined) {
		t.Fatalf("join %s does not contain both independent input commits %s and %s", joined, headA, headB)
	}
	provider, pull := attestationPull(r, joinedBranch, joined, base)
	checks := `:::check{#joined-proof when="before_merge" surface="cli" run="check joined inputs" negative_control="Broken input A fails the check."}
Both inputs work together in the joined tree.
:::
`
	if options.ci {
		if _, err := provider.Exec(t.Context(), `insert into ci_lane_controls
			(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
			values (1, 'activate', 'event-fixture', 'event-fixture', now() - interval '1 hour', 0, 0, 'lane-control:1:event-fixture', '{}', true, now())`); err != nil {
			t.Fatalf("activate the scratch CI event record: %v", err)
		}
		checks += `
:::check{#` + groupedBuildCheck + ` when="before_merge" surface="cli" negative_control="A broken build fails." ci_check="build"}
The joined tree builds.
:::
`
	}
	if options.ci || options.close {
		required := []string{}
		if options.ci {
			required = []string{"build"}
		}
		if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', $2, $3, now())`, liveRepo, base, required); err != nil {
			t.Fatalf("record main's required checks %v: %v", required, err)
		}
	}
	verification := r.document("verification.md", checks)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	planBlock := "dispatch://" + r.key + "/artifact/plan-md#b-"
	producerRefs := planBlock + "a " + planBlock + "b"
	checkRefs := producerRefs + " " + planBlock + "j"
	pullURL := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Implement A.
:::

:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Implement B.
:::

:::plan_task{#j role="joiner" needs=%[1]q merges="true" pull_request=%[2]q}
Join the reported revisions of A and B.
:::

:::plan_task{#t role="tester" needs=%[3]q attests=%[3]q}
Test A and B on J's revision.
:::

:::plan_task{#r role="reviewer" needs=%[3]q attests=%[3]q}
Review A and B on J's revision.
:::
`, producerRefs, pullURL, checkRefs))
	document, err := client.PlanDocument(t.Context(), artifact, 1)
	if err != nil || document.IssueKey != r.key {
		t.Fatalf("read saved joined plan %s for %s: issue %q, error %v", artifact, r.key, document.IssueKey, err)
	}
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register joined plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	view := readTypedPlan(t, client, r.key)
	if plan := view.Plan; plan == nil || plan.ArtifactID == nil || *plan.ArtifactID != artifact ||
		plan.Version == nil || *plan.Version != 1 || len(plan.Tasks) != 5 {
		t.Fatalf("Dispatch did not select joined plan %s at version 1: %+v", artifact, plan)
	}
	for id, role := range map[string]string{"a": "implementer", "b": "implementer", "j": "joiner", "t": "tester", "r": "reviewer"} {
		i := slices.IndexFunc(document.Blocks, func(block dispatch.DocumentBlock) bool {
			return block.Type == "plan_task" && block.ID == id
		})
		k := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == id })
		if i < 0 || k < 0 {
			t.Fatalf("authored task %s is missing from saved blocks %+v or selected tasks %+v", id, document.Blocks, view.Plan.Tasks)
		}
		saved, selected := document.Blocks[i], view.Plan.Tasks[k]
		if saved.BlockID == "" || saved.BlockID != selected.BlockID || saved.Attributes["role"] != role || selected.Role != role {
			t.Fatalf("saved and selected identities for %s disagree: saved %+v, selected %+v, want role %s", id, saved, selected, role)
		}
	}

	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	if a.placement.Workspace != "worktree" || b.placement.Workspace != "worktree" || a.placement.PlaceKey == b.placement.PlaceKey {
		t.Fatalf("A and B did not get their own worktrees: A %+v, B %+v", a.placement, b.placement)
	}
	firstA := a.submit(t, client, report.Facts{Summary: "Implemented A.", Commit: headA, Body: "{}"})
	a.worker.endTurn()
	firstB := b.submit(t, client, report.Facts{Summary: "Implemented B.", Commit: headB, Body: "{}"})
	b.worker.endTurn()
	j := reportGroupedReturnJoin(r, client, joined, pull, "", a.start.Run, b.start.Run)
	view = readTypedPlan(t, client, r.key)
	if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Repository == liveRepo && p.Number == pull && p.Head == joined && p.RepositoryID > 0 && p.PullID > 0
	}) {
		t.Fatalf("Dispatch did not retain the exact attributed pull %s#%d at %s: %+v", liveRepo, pull, joined, view.PullRequests)
	}
	if j.PullRequest == nil || j.PullRequest.Repository != liveRepo || j.PullRequest.Number != pull {
		t.Fatalf("join report %s did not name the attributed pull %s#%d: %+v", j.ID, liveRepo, pull, j.PullRequest)
	}
	requireAttestationResult(t, view, "a", firstA)
	requireAttestationResult(t, view, "b", firstB)
	requireAttestationResult(t, view, "j", j)
	return groupedReturnSetup{rig: r, client: client, a: firstA, b: firstB, join: j, pull: pull, provider: provider, ci: options.ci, listener: listener}
}

func finishGroupedReturn(t *testing.T, setup groupedReturnSetup, returned string, reports [2]report.Receipt) {
	t.Helper()
	r, client := setup.rig, setup.client
	worker := takeAttestationTask(r, client, "a", claim.RoleImplementer, r.repo.Head(t, "main"), 0)
	if worker.start.Run != returned {
		t.Fatalf("the implementer received %s, want the one returned attempt %s", worker.start.Run, returned)
	}
	requireGroupedReturnBrief(t, setup, worker, returned, reports)
	branch := claim.IssueBranch(r.key)
	repaired := r.repo.Commit(t, branch+".a", map[string]string{"a.txt": "corrected input A\n"}, "Correct A from both findings")
	joined := mergeAttestationInput(r, branch+".join", branch+".a")
	if joined == setup.join.Commit || !r.ancestor(repaired, joined) || !r.ancestor(setup.b.Commit, joined) {
		t.Fatalf("the fresh join %s did not combine corrected %s and retained %s", joined, repaired, setup.b.Commit)
	}
	moveAttestationPull(r, setup.provider, setup.pull, setup.join.Commit, joined)
	a := worker.submit(t, client, report.Facts{Summary: "Corrected A after both checker findings.", Commit: repaired, Body: "{}"})
	worker.worker.endTurn()
	j := reportGroupedReturnJoin(r, client, joined, setup.pull, setup.join.Run, a.Run, setup.b.Run)
	if j.Run == setup.join.Run || j.Commit != joined || j.PullRequest == nil || j.PullRequest.Number != setup.pull {
		t.Fatalf("the returned work did not produce a new report on the same joined pull: %+v", j)
	}
	tester := takeAttestationTask(r, client, "t", claim.RoleTester, joined, 0, setup.pull)
	reviewer := takeAttestationTask(r, client, "r", claim.RoleReviewer, joined, setup.pull)
	view := readTypedPlan(t, client, r.key)
	inputs := []dispatch.WorkflowInput{{Attempt: a.Run, Attests: true}, {Attempt: setup.b.Run, Attests: true}, {Attempt: j.Run, Attests: true}}
	for i, check := range []attestationTask{tester, reviewer} {
		if check.start.Run == reports[i].Run {
			t.Fatalf("the checker reused the failed attempt %s on the corrected join", check.start.Run)
		}
		requireAttestationInputs(t, view, check.start.Run, inputs)
	}
	t.Logf("Fresh checkers T=%s and R=%s bound corrected join %s at %s on pull %d",
		tester.start.Run, reviewer.start.Run, j.ID, joined, setup.pull)
	defer func() {
		if t.Failed() {
			snapshot := readTypedPlan(t, client, r.key)
			t.Logf("Check sets and pulls after the observation failed: checks %+v, pulls %+v", snapshot.Checks, snapshot.PullRequests)
		}
	}()
	if setup.ci {
		passGroupedReturnCI(t, setup, joined, 2)
	}
	recordAttestationCheck(r, joined, "pass")
	check := awaitAttestationCheck(r, client, joined, "yes", "")
	tested := tester.submit(t, client, report.Facts{Summary: "The exact corrected join passes its check.", Commit: joined, Body: "{}"})
	tester.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to show the verified corrected pull head", func() bool {
		view = readTypedPlan(t, client, r.key)
		return slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Repository == liveRepo && pull.Number == setup.pull && pull.State == "open" &&
				pull.Head == joined && pull.RepositoryID > 0 && pull.PullID > 0
		})
	})
	reviewed := reviewer.submit(t, client, report.Facts{Summary: "Corrected A and retained B pass review.", Commit: joined, Verdict: "pass", Body: "{}"})
	reviewer.worker.endTurn()
	view = readTypedPlan(t, client, r.key)
	for _, receipt := range []report.Receipt{tested, reviewed} {
		now := attestationAttempt(t, view, receipt.Run)
		if !now.PassStands || now.Report == nil || now.Report.ID != receipt.ID || now.Report.Commit != joined {
			t.Fatalf("the fresh check did not stand at %s: %+v", joined, now)
		}
	}
	if got := attestationAttempt(t, view, tested.Run).CheckSerial; got != check.Serial {
		t.Fatalf("the corrected tester used check serial %d, want %d at %s", got, check.Serial, joined)
	}
	if groupedReturnAttempts(view) != 2 || typedPlanSlot(t, view, "a").Attempt != a.Run {
		t.Fatalf("the corrected checks made another return of A: %+v", typedPlanSlot(t, view, "a"))
	}
	requireAttestationResult(t, view, "b", setup.b)
	t.Logf("Repaired %s, joined it with retained report %s at %s on pull %d, and recorded tester %s and reviewer %s",
		a.ID, setup.b.ID, joined, setup.pull, tested.ID, reviewed.ID)
	if setup.listener == nil {
		return
	}
	requireGroupedReturnOpen(t, setup, "after the corrected checks pass and before the corrected join is delivered")
	join := typedPlanSlot(t, view, "j").Key
	var merging dispatch.WorkflowTaskSlot
	var seen dispatch.WorkflowSnapshot
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		seen = readTypedPlan(t, client, r.key)
		i := slices.IndexFunc(seen.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == string(claim.RoleMerger) && slot.Serves != nil && *slot.Serves == join && !slot.Cancelled
		})
		if i >= 0 {
			merging = seen.Tasks[i]
		}
		return i >= 0 && (merging.Attempt != "" || merging.LaunchReady)
	}) {
		var slots []string
		for _, slot := range seen.Tasks {
			slots = append(slots, fmt.Sprintf("%s role=%s ready=%t launch=%t attempt=%s delivery=%v state=%s", slot.ID, slot.Role,
				slot.Ready, slot.LaunchReady, slot.Attempt, slot.DeliveryReady != nil && *slot.DeliveryReady, slot.State))
		}
		var attempts []string
		for _, attempt := range seen.Attempts {
			if !attempt.Current {
				continue
			}
			commit := ""
			if attempt.Report != nil {
				commit = attempt.Report.Commit
			}
			attempts = append(attempts, fmt.Sprintf("%s %s pass=%t delivered=%t commit=%s independent=%v inputs=%+v notpassed=%v",
				attempt.TaskKey, attempt.ID, attempt.PassStands, attempt.Delivered, commit, attempt.Independent, attempt.Inputs, attempt.ChecksNotPassed))
		}
		var closing, checks any
		r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/close", nil, http.StatusOK, &closing)
		r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/checks?at="+joined, nil, http.StatusOK, &checks)
		var carried []string
		if err := setup.provider.QueryRow(t.Context(), `select coalesce(array_agg(receipt_id::text || '@' || head_sha || '/' || base_sha), '{}')
			from workflow_task_carried_heads where issue_key = $1`, r.key).Scan(&carried); err != nil {
			t.Logf("read the carried heads: %v", err)
		}
		var gate []string
		for _, line := range strings.Split(r.dispatch.output.String(), "\n") {
			if strings.Contains(line, "joined") || strings.Contains(line, "gate") || strings.Contains(line, "carr") || strings.Contains(line, "evidence") {
				gate = append(gate, line)
			}
		}
		t.Fatalf("no merger of join %s became ready after the corrected checks passed: slots %q, attempts %q, carried %q, close %+v, checks at %s %+v, pulls %+v, Dispatch log %q",
			join, slots, attempts, carried, closing, joined, checks, seen.PullRequests, gate)
	}
	merger := takeAttestationTask(r, client, merging.ID, claim.RoleMerger, joined, setup.pull)
	merged, _ := finishFindingMerge(r, client, setup.listener, merger, branch+".join", joined, setup.pull)
	var closed dispatch.CloseState
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to close "+r.key+" as verified once the corrected join merged with passing checks", func() bool {
		var err error
		closed, err = client.ReadCloseState(t.Context(), r.key)
		if err != nil {
			t.Fatal(err)
		}
		return closed.State == "closed" && closed.Disposition == "verified" && closed.Request != nil
	})
	t.Logf("Dispatch closed %s as verified at revision %d after merge %s of pull %d at %s: request %+v",
		r.key, closed.Revision, merged, setup.pull, joined, closed.Request)
}

func passGroupedReturnCI(t *testing.T, setup groupedReturnSetup, head string, run int) {
	t.Helper()
	r := setup.rig
	recordRetroCI(t, setup.provider, r.key, head, claim.IssueBranch(r.key)+".join", run, "success")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the passing build at "+head, func() bool {
		return slices.ContainsFunc(readTypedPlan(t, setup.client, r.key).Checks, func(set dispatch.WorkflowCheckSet) bool {
			return set.Current && set.Repository == liveRepo && set.Head == head && slices.ContainsFunc(set.Checks, func(check dispatch.WorkflowCheck) bool {
				return check.ID == groupedBuildCheck && check.State == "yes" && check.CI == "success" && check.Cursor > 0
			})
		})
	})
	t.Logf("The required build %s passed at head %s (provider run %d)", groupedBuildCheck, head, run)
}

func requireGroupedReturnOpen(t *testing.T, setup groupedReturnSetup, when string) {
	t.Helper()
	key := setup.rig.key
	state, err := setup.client.ReadCloseState(t.Context(), key)
	if err != nil || state.Issue != key || state.State != "open" || state.Disposition != "" ||
		!slices.ContainsFunc(state.Blockers, func(blocker dispatch.CloseBlocker) bool { return blocker.Rule == "CLOSE_PULL_REQUEST_OPEN" }) {
		t.Fatalf("Dispatch did not keep %s open %s while its joined pull was undelivered: %+v (%v)", key, when, state, err)
	}
	t.Logf("%s stays open %s: blockers %+v", key, when, state.Blockers)
}

func requireGroupedReturnBrief(t *testing.T, setup groupedReturnSetup, worker attestationTask, returned string, reports [2]report.Receipt) {
	t.Helper()
	r := setup.rig
	view := readTypedPlan(t, setup.client, r.key)
	var once []string
	for _, receipt := range reports {
		source := attestationAttempt(t, view, receipt.Run)
		once = append(once, fmt.Sprintf("Report %s from task %s at revision %s.", receipt.ID, source.TaskKey, receipt.Facts.Commit),
			fmt.Sprintf("Report receipt %s (attempt %s, launch %d).", receipt.ID, receipt.Run, receipt.Launch), receipt.Facts.Summary)
	}
	for _, text := range once {
		if n := strings.Count(worker.message, text); n != 1 {
			t.Errorf("the implementer session %s of A got %q %d times, want exactly one:\n%s", worker.saved.Session, text, n, worker.message)
		}
	}
	brief, encoded, _ := strings.Cut(worker.message, "\n\nTask report identity: ")
	encoded, _, _ = strings.Cut(encoded, "\n")
	var identity reportTaskIdentity
	if err := json.Unmarshal([]byte(encoded), &identity); err != nil || identity.Issue != "" && identity.Issue != r.key ||
		identity.Run != returned || !strings.Contains(brief, " of "+r.key+" as implementer.") ||
		worker.worker.issue != r.key || worker.saved.Issue != r.key {
		t.Fatalf("the brief of A does not name returned attempt %s in source issue %s: %+v (%v)\n%s", returned, r.key, identity, err, worker.message)
	}
	t.Logf("The implementer session %s of A got each of the two findings one time in %s for returned attempt %s", worker.saved.Session, r.key, returned)
}

func reportGroupedReturnJoin(r *tasksRig, client *dispatch.HTTPClient, head string, pull int, previous, a, b string) report.Receipt {
	t := r.t
	t.Helper()
	var worker *stepClaimant
	var start reportTaskIdentity
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the joiner's confirmed delivery", func() bool {
		r.attach(claim.RoleImplementer)
		view := readTypedPlan(t, client, r.key)
		id := typedPlanSlot(t, view, "j").Attempt
		if id == "" || id == previous {
			return false
		}
		attempt := attestationAttempt(t, view, id)
		for _, launch := range attempt.Launches {
			if launch.Retired || launch.Session == "" || launch.ReportWriteRoute != report.DurableWriteRoute || launch.Placement == nil {
				continue
			}
			place := launch.Placement
			if !attempt.Current || attempt.Definition.Role != "joiner" || place.Repository != liveRepo || place.PullRequest != pull || place.Revision != head {
				t.Fatalf("J lacks its confirmed joined pull #%d at %s: attempt %+v, placement %+v", pull, head, attempt, place)
			}
			for _, c := range r.claims {
				if c.issue != r.key || c.session != launch.Session || c.role != claim.RoleImplementer {
					continue
				}
				select {
				case prompt := <-c.prompts:
					text, body, found := strings.Cut(prompt.Message, "\n\nTask report identity: ")
					if !found || !strings.HasPrefix(text, "Work on task ") || !strings.Contains(text, "as joiner.") {
						continue
					}
					if err := json.Unmarshal([]byte(body), &start); err != nil || start.Run != id ||
						start.Launch != launch.Number || start.BindingID != prompt.DeliveryID {
						t.Fatalf("the joined prompt names a different durable launch: %+v (%v)", start, err)
					}
					requireAttestationDispatchBinding(r, start, c.session)
					saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, attempt.TaskKey, id)
					if err != nil || !found || saved.Launch != start.Launch || saved.BindingID != start.BindingID ||
						saved.Claim != c.token || saved.Session != c.session || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
						t.Fatalf("the joined prompt lacks its exact saved process: %+v (%v)", saved, err)
					}
					if before, begun := c.begunAt(prompt); begun {
						c.awaitTurn(prompt, before)
					} else {
						c.startTurn(prompt)
					}
					worker = c
					requireAttestationInputs(t, view, id, []dispatch.WorkflowInput{{Attempt: a}, {Attempt: b}})
					return true
				default:
				}
			}
		}
		return false
	})
	receipt := submitTypedPlanReport(t, client, worker, start, report.Facts{
		Summary: "Joined the exact reported revisions of A and B.", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull},
	})
	worker.endTurn()
	return receipt
}

func requireNoGroupedReturn(t *testing.T, view dispatch.WorkflowSnapshot, original, when string) {
	t.Helper()
	if current, count := typedPlanSlot(t, view, "a").Attempt, groupedReturnAttempts(view); current != original || count != 1 {
		t.Fatalf("Dispatch returned A %s: original attempt %s, selected attempt %s, total A attempts %d", when, original, current, count)
	}
}

func groupedReturnAttempts(view dispatch.WorkflowSnapshot) int {
	count := 0
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == "a" {
			count++
		}
	}
	return count
}

func decideGroupedReturn(t *testing.T, r *tasksRig, waiting, settled dispatch.WorkflowSnapshot, failed string, receipts [2]report.Receipt) taskgraph.Action {
	t.Helper()
	ctx := t.Context()
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, records: record.NewStore(), dispatchProject: r.cfg.Project,
		projectID: string(r.project), log: quietLogger(), now: time.Now}
	team, err := r.st.TaskTeamRun(ctx, r.key)
	if err != nil || team == "" {
		t.Fatalf("read the team run of %s: %q (%v)", r.key, team, err)
	}
	returns := func(snapshot dispatch.WorkflowSnapshot) []taskgraph.Action {
		local, err := w.readTaskIssueFacts(ctx, snapshot, team)
		if err != nil {
			t.Fatal(err)
		}
		facts, _, _ := taskGraphInputs(snapshot, local, team, time.Now())
		return slices.DeleteFunc(taskgraph.Decide(facts), func(action taskgraph.Action) bool { return action.Kind != taskgraph.Return })
	}
	if early := returns(waiting); len(early) != 0 {
		t.Fatalf("with one checker still running at revision %d the daemon's decision returned %+v", waiting.Revision, early)
	}
	decided := returns(settled)
	findings := []string{receipts[0].ID, receipts[1].ID}
	slices.Sort(findings)
	if len(settled.FailureRounds) != 1 || len(decided) != 1 || decided[0].Task != typedPlanSlot(t, settled, "a").Key ||
		decided[0].Attempt != failed || decided[0].Retry == nil || decided[0].Retry.Round != settled.FailureRounds[0].ID ||
		!slices.Equal(slices.Sorted(slices.Values(decided[0].Retry.Findings)), findings) || len(decided[0].Retry.CI) != 0 {
		t.Fatalf("the daemon's decision on revision %d returned %+v, want only A's attempt %s in round %+v with findings %v",
			settled.Revision, decided, failed, settled.FailureRounds, findings)
	}
	t.Logf("The daemon's decision on the outage snapshots: nothing at revision %d, then %+v at revision %d",
		waiting.Revision, *decided[0].Retry, settled.Revision)
	return decided[0]
}

func TestARefusedTaskReturnTellsTheExecutingArchitectWhyAndIsNotSentAgain(t *testing.T) {
	t.Parallel()
	const reason = "the task's saved authority or readiness is no longer current: the failed attempt's holder changed"
	for _, row := range heldReturnHolders {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newHeldReturnRig(t, row.outside, func(take dispatch.TaskTake) (int, any) {
				if take.ReadinessRevision == 4 {
					return http.StatusConflict, map[string]string{"code": "RUN_REPORT_CONFLICT", "error": reason}
				}
				return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
			})
			w := g.daemon(nil)
			if err := g.reconcile(w, g.source); err != nil {
				t.Fatalf("reconcile the settled failure round: %v", err)
			}
			sent := g.dispatch.requests()
			if len(sent) != 1 || sent[0].status != http.StatusConflict {
				t.Fatalf("Dispatch received %+v, want one refused return", sent)
			}
			g.requireReturn(sent[0], 4)
			refused := sent[0].take.RequestID
			if takes := g.returnTakes(); !slices.Equal(takes, []heldReturnTake{{request: refused, refused: true}}) {
				t.Fatalf("saved returns after the refusal = %+v, want request %s refused with no attempt", takes, refused)
			}
			g.requireRefusalMessage(reason)
			g.requireCustody()
			for _, again := range []struct {
				name string
				w    *workflowRuntime
			}{{name: "the next reconcile", w: w}, {name: "a restart", w: g.daemon(nil)}} {
				if err := g.reconcile(again.w, g.source); err != nil {
					t.Fatalf("%s returned %v", again.name, err)
				}
				if sent := g.dispatch.requests(); len(sent) != 1 {
					t.Fatalf("%s sent the refused return again: %+v", again.name, sent)
				}
				g.requireRefusalMessage(reason)
				g.requireCustody()
			}
			current := g.source
			current.Tasks = slices.Clone(g.source.Tasks)
			current.Tasks[0].ReadinessRevision = 5
			if err := g.reconcile(w, current); err != nil {
				t.Fatalf("reconcile the changed facts: %v", err)
			}
			sent = g.dispatch.requests()
			if len(sent) != 2 || sent[1].take.RequestID == refused || sent[1].status != http.StatusOK {
				t.Fatalf("Dispatch received %+v, want one new granted request after the facts changed", sent)
			}
			g.requireReturn(sent[1], 5)
			if takes := g.returnTakes(); !slices.Equal(takes, []heldReturnTake{
				{request: refused, refused: true}, {request: sent[1].take.RequestID, attempt: heldReturnRepaired},
			}) {
				t.Fatalf("saved returns after the fresh decision = %+v", takes)
			}
			g.requireRefusalMessage(reason)
		})
	}
}

func TestALostTaskReturnReplyIsRetriedWithTheSameRequestAfterARestart(t *testing.T) {
	t.Parallel()
	for _, row := range heldReturnHolders {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newHeldReturnRig(t, row.outside, func(take dispatch.TaskTake) (int, any) {
				return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
			})
			lost := &lostTakeResponse{RoundTripper: g.server.Client().Transport}
			if err := g.reconcile(g.daemon(lost), g.source); err == nil || !lost.lost {
				t.Fatalf("the committed return's reply reached the daemon: lost %v, error %v", lost.lost, err)
			}
			sent := g.dispatch.requests()
			if len(sent) != 1 || sent[0].status != http.StatusOK {
				t.Fatalf("Dispatch received %+v, want one committed return", sent)
			}
			g.requireReturn(sent[0], 4)
			request := sent[0].take.RequestID
			if takes := g.returnTakes(); !slices.Equal(takes, []heldReturnTake{{request: request}}) {
				t.Fatalf("saved returns after the lost reply = %+v, want request %s still unanswered", takes, request)
			}
			restarted := g.daemon(nil)
			granted := heldReturnGranted(g.source)
			if err := g.reconcile(restarted, granted); err != nil {
				t.Fatalf("reconcile after the restart: %v", err)
			}
			sent = g.dispatch.requests()
			if len(sent) != 2 || sent[1].body != sent[0].body || sent[1].take.RequestID != request ||
				sent[1].status != sent[0].status || sent[1].answer != sent[0].answer {
				t.Fatalf("the restarted daemon did not resend the saved request: first %+v, then %+v", sent[0], sent[1:])
			}
			if takes := g.returnTakes(); !slices.Equal(takes, []heldReturnTake{{request: request, attempt: heldReturnRepaired}}) {
				t.Fatalf("saved returns after the replay = %+v, want request %s granted %s", takes, request, heldReturnRepaired)
			}
			for _, snapshot := range []dispatch.WorkflowSnapshot{g.source, granted} {
				if err := g.reconcile(restarted, snapshot); err != nil {
					t.Fatal(err)
				}
			}
			if sent := g.dispatch.requests(); len(sent) != 2 {
				t.Fatalf("the restarted daemon sent another return: %+v", sent[2:])
			}
		})
	}
}

func TestAnUnansweredOrdinaryTakeSurvivesADaemonUpgrade(t *testing.T) {
	t.Parallel()
	g := newHeldReturnRig(t, false, func(take dispatch.TaskTake) (int, any) {
		return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
	})
	saved, err := g.st.ReserveTaskTakeWithBasis(t.Context(), g.source.Issue, "a", 3, `[]`)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.reconcile(g.daemon(nil), g.source); err != nil {
		t.Fatalf("reconcile an unanswered ordinary take: %v", err)
	}
	sent := g.dispatch.requests()
	if len(sent) != 1 || sent[0].take.RequestID != saved.RequestID || sent[0].take.ReadinessRevision != 3 ||
		sent[0].take.TeamRun != saved.TeamRun || sent[0].take.Retry != nil || sent[0].marker != "" {
		t.Fatalf("Dispatch received %+v, want the original ordinary take %s", sent, saved.RequestID)
	}
}

func TestThePreviousDaemonCanDecodeAnUnansweredTaskReturn(t *testing.T) {
	t.Parallel()
	g := newHeldReturnRig(t, false, func(take dispatch.TaskTake) (int, any) {
		return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
	})
	g.source.Tasks[0].DependencyInputs = []dispatch.WorkflowDependencyInput{{Issue: heldReturnSource, TaskKey: "input", Attempt: heldReturnTeamPlan}}
	lost := &lostTakeResponse{RoundTripper: g.server.Client().Transport}
	if err := g.reconcile(g.daemon(lost), g.source); err == nil || !lost.lost {
		t.Fatalf("the return reply was delivered: lost %v, error %v", lost.lost, err)
	}
	sent := g.dispatch.requests()
	if len(sent) != 1 {
		t.Fatalf("Dispatch received %+v, want one grouped return", sent)
	}
	saved, pending, err := g.st.PendingTaskTake(t.Context(), g.source.Issue, "a")
	if err != nil || !pending || saved.RequestID != sent[0].take.RequestID {
		t.Fatalf("the previous daemon would read %+v, pending %v, error %v", saved, pending, err)
	}
	var inputs []dispatch.WorkflowDependencyInput
	if saved.TakeBasis != "" {
		if err := json.Unmarshal([]byte(saved.TakeBasis), &inputs); err != nil {
			t.Fatalf("the previous daemon cannot decode the stored take basis %s: %v", saved.TakeBasis, err)
		}
	}
	if !slices.Equal(inputs, g.source.Tasks[0].DependencyInputs) {
		t.Fatalf("the previous daemon would send inputs %+v, want %+v", inputs, sent[0].take.DependencyInputs)
	}
}

func TestAnEarlierDispatchRefusalLeavesIndependentTaskWorkRunnable(t *testing.T) {
	t.Parallel()
	g := newHeldReturnRig(t, false, func(take dispatch.TaskTake) (int, any) {
		if take.Retry != nil {
			return http.StatusBadRequest, map[string]string{"code": "QUERY_KEY_UNKNOWN", "error": "unknown return query"}
		}
		return http.StatusOK, dispatch.TaskGrant{Task: "independent", Attempt: heldReturnTeamPlan, TeamRun: take.TeamRun}
	})
	_ = g.reconcile(g.daemon(nil), g.source)
	sent := g.dispatch.requests()
	if len(sent) != 1 || sent[0].take.Retry == nil {
		t.Fatalf("Dispatch received %+v, want one unanswered grouped return", sent)
	}
	request := sent[0].take.RequestID
	snapshot := g.source
	snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, dispatch.WorkflowTask{ID: "independent", Role: "reviewer"})
	snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{
		ID: "independent", Key: "independent", Role: "reviewer", Ready: true, ReadinessRevision: 1,
	})
	snapshot.FailureRounds = nil
	err := g.reconcile(g.daemon(nil), snapshot)
	sent = g.dispatch.requests()
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Code != "QUERY_KEY_UNKNOWN" ||
		len(sent) != 3 || sent[1].take.RequestID != request || sent[1].take.Retry == nil ||
		sent[2].take.Retry != nil || !strings.HasSuffix(sent[2].path, "/tasks/independent/take") {
		t.Fatalf("reconcile after refusal: %v; Dispatch received %+v, want the same return and a take for the independent task", err, sent)
	}
	if takes := g.returnTakes(); !slices.Equal(takes, []heldReturnTake{{request: request}}) {
		t.Fatalf("saved grouped returns = %+v, want %s still unanswered", takes, request)
	}
}

func TestOnlyTheOutsideHoldersDaemonReturnsATaskItsTeamHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	g := newHeldReturnRig(t, true, func(take dispatch.TaskTake) (int, any) {
		return http.StatusOK, dispatch.TaskGrant{Task: "a", Attempt: heldReturnRepaired, TeamRun: take.TeamRun}
	})
	sourceStore := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := sourceStore.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'SOURCE', $1, 'Source issue', 'implementing', 1, 'in_progress', 'A', 1)`, heldReturnSource); err != nil {
		t.Fatal(err)
	}
	if _, err := sourceStore.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, heldReturnSource); err != nil {
		t.Fatal(err)
	}
	checkers, err := sourceStore.ReserveTaskTake(ctx, heldReturnSource, "t", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := sourceStore.RecordTaskTake(ctx, checkers, heldReturnTester); err != nil {
		t.Fatal(err)
	}
	server := g.dispatch.serve(t, "source")
	sourceDaemon := &workflowRuntime{pool: sourceStore.Pool(), bootStore: sourceStore, records: record.NewStore(),
		dispatch: dispatch.New(server.URL, 1, server.Client().Transport), dispatchProject: "SOURCE", projectID: "source",
		log: quietLogger(), now: time.Now}
	sourceTeam := heldReturnCustody{run: checkers.TeamRun, project: "SOURCE"}
	held := heldReturnSnapshot(heldReturnSource, "SOURCE", heldReturnCustody{run: g.run, project: "LEGION", issue: g.team}, sourceTeam)
	team := g.daemon(nil)
	for _, step := range []struct {
		name     string
		snapshot dispatch.WorkflowSnapshot
	}{{name: "settled round", snapshot: held}, {name: "granted return", snapshot: heldReturnGranted(held)}} {
		if err := reconcileHeldReturn(t, sourceDaemon, heldReturnPlans{}, step.snapshot); err != nil {
			t.Fatalf("the source daemon reconciled the %s: %v", step.name, err)
		}
		if err := g.reconcile(team, step.snapshot); err != nil {
			t.Fatalf("the executing team's daemon reconciled the %s: %v", step.name, err)
		}
		if sent := g.dispatch.requests(); len(sent) != 1 || sent[0].daemon != "executing" || sent[0].status != http.StatusOK {
			t.Fatalf("after the %s Dispatch received %+v, want only the executing team daemon's one return", step.name, sent)
		}
	}
	sent := g.dispatch.requests()
	g.requireReturn(sent[0], 4)
	var teamIssue string
	if err := g.st.Pool().QueryRow(ctx, `select return_basis->>'team_issue' from task_take_requests where request_id = $1::uuid`,
		sent[0].take.RequestID).Scan(&teamIssue); err != nil || teamIssue != g.team {
		t.Fatalf("the executing daemon saved its return for team issue %q, want %s: %v", teamIssue, g.team, err)
	}
	if takes := g.returnTakes(); !slices.Equal(takes, []heldReturnTake{{request: sent[0].take.RequestID, attempt: heldReturnRepaired}}) {
		t.Fatalf("the executing daemon's saved returns = %+v", takes)
	}
	own := heldReturnSnapshot(heldReturnSource, "SOURCE", sourceTeam, sourceTeam)
	if err := reconcileHeldReturn(t, sourceDaemon, heldReturnPlans{}, own); err != nil {
		t.Fatal(err)
	}
	if sent := g.dispatch.requests(); len(sent) != 2 || sent[1].daemon != "source" || sent[1].take.TeamRun != checkers.TeamRun ||
		sent[1].take.Retry == nil || !slices.Equal(sent[1].take.Retry.Findings, []string{"r-report", "t-report"}) {
		t.Fatalf("the source daemon did not return A from its own custody: %+v", sent[1:])
	}
}

func TestAReturnedTaskBriefNamesEachFindingOnceInTheSourceIssue(t *testing.T) {
	t.Parallel()
	holder := heldReturnCustody{run: heldReturnTeamRun, project: "LEGION", issue: custodyTestIssue}
	source := heldReturnCustody{run: heldReturnSourceRun, project: "SOURCE"}
	snapshot := outsideSourceSnapshot(holder.project, heldReturnGranted(heldReturnSnapshot(heldReturnSource, source.project, holder, source)))
	attempt, found := taskAttemptOf(snapshot, heldReturnRepaired)
	if !found {
		t.Fatalf("the holder's workflow lacks the returned attempt: %+v", snapshot.Attempts)
	}
	brief, err := renderTaskLaunchBrief(snapshot, attempt,
		store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: snapshot.Issue, Task: "a", Attempt: attempt.ID, Launch: 1}},
		report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: "1111111111111111111111111111111111111111"}},
		taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, once := range []string{
		"Report t-report from task t.", "Report receipt t-report (attempt " + heldReturnTester + ", launch 1).",
		"Test found that A fails the joined-input check.",
		"Report r-report from task r.", "Report receipt r-report (attempt " + heldReturnReviewer + ", launch 1).",
		"Review found that A omits the required input validation.",
	} {
		if n := strings.Count(brief, once); n != 1 {
			t.Errorf("the returned brief carries %q %d times, want once:\n%s", once, n, brief)
		}
	}
	_, encoded, _ := strings.Cut(brief, "\n\nTask report identity: ")
	var identity reportTaskIdentity
	if err := json.Unmarshal([]byte(encoded), &identity); err != nil || identity.Issue != heldReturnSource ||
		identity.Run != heldReturnRepaired || strings.Contains(brief, holder.issue) {
		t.Fatalf("the outside team's brief must name the returned attempt and reports in %s: %v\n%s", heldReturnSource, err, brief)
	}
}

const (
	heldReturnSource    = "SOURCE-102"
	heldReturnTeamPlan  = "4a2f5c76-9f86-4d8c-8a94-6f4c3e1b5d34"
	heldReturnFailed    = "1d9c2f43-6c53-4a59-9d61-3c1f0b8e2a01"
	heldReturnTester    = "2e0d3a54-7d64-4b6a-8e72-4d2a1c9f3b12"
	heldReturnReviewer  = "3f1e4b65-8e75-4c7b-9f83-5e3b2d0a4c23"
	heldReturnRepaired  = "5b3a6d87-a097-4e9d-9ba5-7a5d4f2c6e45"
	heldReturnSourceRun = "6c4b7e98-b1a8-4fae-8cb6-8b6e5a3d7f56"
	heldReturnTeamRun   = "7d5c8fa9-c2b9-4a0f-9dc7-9c7f6b4e8a67"
	heldReturnArchitect = "ses-executing-team-architect"
	heldReturnRound     = "round-joined-head"
)

var heldReturnHolders = []struct {
	name    string
	outside bool
}{{name: "own team"}, {name: "team in another project", outside: true}}

type heldReturnCustody struct{ run, project, issue string }

func heldReturnSnapshot(issue, project string, holder, checkers heldReturnCustody) dispatch.WorkflowSnapshot {
	checker := func(id, task, role, receipt, summary string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, Task: task, TaskKey: task, TeamRun: checkers.run, TeamProject: checkers.project,
			TeamIssue: checkers.issue, Definition: dispatch.WorkflowTask{ID: task, Role: role, Needs: []string{"a"}, Attests: []string{"a"}},
			Inputs:   []dispatch.WorkflowInput{{Attempt: heldReturnFailed, Attests: true}},
			Report:   &report.Receipt{ID: receipt, Issue: issue, Run: id, Launch: 1, Facts: report.Facts{Summary: summary}},
			Decision: "fail", RoundState: &report.TaskRoundState{Failed: []string{heldReturnFailed}}, Current: true}
	}
	repository := "example/project"
	return dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: 12, Open: true, Status: "in_progress", Labeled: true, Repository: &repository,
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "plan", Generation: 1, Source: "plan", Tasks: []dispatch.WorkflowTask{
			{ID: "a", Role: "implementer", Needs: []string{}},
			{ID: "t", Role: "tester", Needs: []string{"a"}, Attests: []string{"a"}},
			{ID: "r", Role: "reviewer", Needs: []string{"a"}, Attests: []string{"a"}},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "a", Key: "a", Role: "implementer", ReadinessRevision: 4, Attempt: heldReturnFailed, TeamRun: holder.run},
			{ID: "t", Key: "t", Role: "tester", ReadinessRevision: 5, Attempt: heldReturnTester, TeamRun: checkers.run},
			{ID: "r", Key: "r", Role: "reviewer", ReadinessRevision: 5, Attempt: heldReturnReviewer, TeamRun: checkers.run},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: heldReturnFailed, Task: "a", TaskKey: "a", TeamRun: holder.run, TeamProject: holder.project, TeamIssue: holder.issue,
				Definition: dispatch.WorkflowTask{ID: "a", Role: "implementer", Needs: []string{}}, Inputs: []dispatch.WorkflowInput{},
				Report:  &report.Receipt{ID: "a-report", Issue: issue, Run: heldReturnFailed, Launch: 1, Facts: report.Facts{Summary: "Implemented A."}},
				Current: true},
			checker(heldReturnTester, "t", "tester", "t-report", "Test found that A fails the joined-input check."),
			checker(heldReturnReviewer, "r", "reviewer", "r-report", "Review found that A omits the required input validation."),
		},
		FailureRounds: []dispatch.WorkflowFailureRound{{ID: heldReturnRound, Inputs: []string{heldReturnFailed},
			Members: []string{heldReturnTester, heldReturnReviewer}, Failed: []string{heldReturnFailed},
			Reports: []string{"r-report", "t-report"}, Released: []string{}}},
	}
}

func heldReturnGranted(source dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	granted := source
	granted.Revision++
	granted.Tasks, granted.Attempts = slices.Clone(source.Tasks), slices.Clone(source.Attempts)
	failed := &granted.Attempts[0]
	failed.Current = false
	granted.Attempts = append(granted.Attempts, dispatch.WorkflowAttempt{ID: heldReturnRepaired, Task: "a", TaskKey: "a",
		TeamRun: failed.TeamRun, TeamProject: failed.TeamProject, TeamIssue: failed.TeamIssue, Definition: failed.Definition,
		Previous: heldReturnFailed, Inputs: []dispatch.WorkflowInput{}, FailureRound: heldReturnRound,
		Findings: []string{"r-report", "t-report"}, Current: true})
	granted.Tasks[0].Attempt, granted.Tasks[0].ReadinessRevision = heldReturnRepaired, 6
	return granted
}

type heldReturnRig struct {
	t        *testing.T
	st       *store.Store
	team     string
	run      string
	grant    string
	source   dispatch.WorkflowSnapshot
	plans    heldReturnPlans
	dispatch *heldReturnDispatch
	server   *httptest.Server
}

func newHeldReturnRig(t *testing.T, outside bool, decide func(dispatch.TaskTake) (int, any)) *heldReturnRig {
	t.Helper()
	ctx := t.Context()
	g := &heldReturnRig{t: t, st: taskCustodyTestStore(t), team: custodyTestIssue,
		dispatch: &heldReturnDispatch{t: t, decide: decide}}
	g.server = g.dispatch.serve(t, "executing")
	if _, err := g.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, g.team); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", g.team, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Issue: g.team, Tree: g.team,
		Role: claim.RoleArchitect, Session: heldReturnArchitect, Generation: 1, State: supervise.StateReady}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.HoldSessions(ctx, "legion", token, supervise.RecordedHolds(heldReturnArchitect, "")); err != nil {
		t.Fatal(err)
	}
	take := func(reserved store.SavedTaskTake, err error, attempt string) store.SavedTaskTake {
		t.Helper()
		if err == nil {
			err = g.st.RecordTaskTake(ctx, reserved, attempt)
		}
		if err != nil {
			t.Fatal(err)
		}
		return reserved
	}
	if !outside {
		reserved, err := g.st.ReserveTaskTake(ctx, g.team, "a", 1)
		grant := take(reserved, err, heldReturnFailed)
		g.run, g.grant = grant.TeamRun, grant.RequestID
		holder := heldReturnCustody{run: g.run, project: "LEGION"}
		g.source = heldReturnSnapshot(g.team, "LEGION", holder, holder)
		return g
	}
	reserved, err := g.st.ReserveTaskTake(ctx, g.team, "@plan", 1)
	g.run = take(reserved, err, heldReturnTeamPlan).TeamRun
	reserved, err = g.st.ReserveOutsideTaskTake(ctx, g.team, g.run, heldReturnSource, "a", 1, `{}`)
	g.grant = take(reserved, err, heldReturnFailed).RequestID
	g.plans.team = dispatch.WorkflowSnapshot{Issue: g.team, Project: "LEGION", Revision: 3, Open: true, Labeled: true, Status: "in_progress",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: heldReturnTeamPlan, TeamRun: g.run, ReadinessRevision: 1},
		Attempts: []dispatch.WorkflowAttempt{{ID: heldReturnTeamPlan, Task: "@plan", TaskKey: "@plan", TeamRun: g.run,
			TeamProject: "LEGION", TeamIssue: g.team, Current: true}}}
	g.source = heldReturnSnapshot(heldReturnSource, "SOURCE", heldReturnCustody{run: g.run, project: "LEGION", issue: g.team},
		heldReturnCustody{run: heldReturnSourceRun, project: "SOURCE"})
	return g
}

func (g *heldReturnRig) daemon(transport http.RoundTripper) *workflowRuntime {
	if transport == nil {
		transport = g.server.Client().Transport
	}
	return &workflowRuntime{pool: g.st.Pool(), bootStore: g.st, records: record.NewStore(),
		dispatch: dispatch.New(g.server.URL, 1, transport), dispatchProject: "LEGION", projectID: "legion",
		log: quietLogger(), now: time.Now}
}

func (g *heldReturnRig) reconcile(w *workflowRuntime, snapshot dispatch.WorkflowSnapshot) error {
	return reconcileHeldReturn(g.t, w, g.plans, snapshot)
}

func reconcileHeldReturn(t *testing.T, w *workflowRuntime, plans dispatch.TaskPlanClient, snapshot dispatch.WorkflowSnapshot) error {
	t.Helper()
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		t.Fatal("the daemon's Dispatch client cannot take tasks")
	}
	retry, err := w.replayTaskReturns(t.Context(), client, snapshot.Issue)
	if err != nil {
		return err
	}
	if snapshot.Project != w.dispatchProject {
		snapshot = outsideSourceSnapshot(w.dispatchProject, snapshot)
	}
	return errors.Join(w.applyTaskSnapshot(t.Context(), snapshot, plans, nil), retry)
}

func (g *heldReturnRig) requireReturn(sent heldReturnRequest, revision int64) {
	g.t.Helper()
	teamIssue := ""
	if g.source.Issue != g.team {
		teamIssue = g.team
	}
	take, retry := sent.take, sent.take.Retry
	if sent.path != "/api/v2/issues/"+g.source.Issue+"/tasks/a/take" || take.TeamRun != g.run || take.ReadinessRevision != revision ||
		take.TeamIssue != teamIssue || take.ArchitectSession != heldReturnArchitect || take.HeldAttempt != "" || take.RequestID == "" ||
		retry == nil || retry.Attempt != heldReturnFailed || retry.Receipt != "a-report" || retry.Round == nil ||
		retry.Round.ID != heldReturnRound || !slices.Equal(retry.Findings, []string{"r-report", "t-report"}) {
		g.t.Fatalf("the return request %s %s does not return A from team %s (%s) at readiness %d with both findings", sent.path, sent.body, teamIssue, g.run, revision)
	}
}

type heldReturnTake struct {
	request, attempt string
	refused          bool
}

func (g *heldReturnRig) returnTakes() []heldReturnTake {
	g.t.Helper()
	rows, err := g.st.Pool().Query(g.t.Context(), `select request_id::text, coalesce(attempt::text, ''), refused from task_take_requests
		where issue = $1 and task_key = 'a' and return_basis is not null order by reserved_outbox_row`, g.source.Issue)
	if err != nil {
		g.t.Fatal(err)
	}
	takes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldReturnTake, error) {
		var take heldReturnTake
		err := row.Scan(&take.request, &take.attempt, &take.refused)
		return take, err
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return takes
}

func (g *heldReturnRig) requireRefusalMessage(reason string) {
	g.t.Helper()
	rows, err := g.st.Pool().Query(g.t.Context(), `select issue, payload from outbox where kind = $1 order by id`, string(record.OutboxKindRoleMessage))
	if err != nil {
		g.t.Fatal(err)
	}
	type queued struct {
		issue   string
		message record.RoleMessage
	}
	messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queued, error) {
		var q queued
		var payload []byte
		if err := row.Scan(&q.issue, &payload); err != nil {
			return q, err
		}
		return q, json.Unmarshal(payload, &q.message)
	})
	if err != nil {
		g.t.Fatal(err)
	}
	architect, err := claim.NewToken("legion", g.team, claim.RoleArchitect)
	if err != nil {
		g.t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].issue != g.team || messages[0].message.Role != string(architect) ||
		!strings.Contains(messages[0].message.Body, reason) || !strings.Contains(messages[0].message.Body, "task a in "+g.source.Issue) {
		g.t.Fatalf("queued role messages %+v, want one to %s that names task a in %s and the reason %q", messages, architect, g.source.Issue, reason)
	}
}

func (g *heldReturnRig) requireCustody() {
	g.t.Helper()
	ctx := g.t.Context()
	run, err := g.st.TaskTeamRun(ctx, g.team)
	if err != nil || run != g.run {
		g.t.Fatalf("the executing team's run is %q, want %s: %v", run, g.run, err)
	}
	var attempt string
	var refused bool
	if err := g.st.Pool().QueryRow(ctx, `select coalesce(attempt::text, ''), refused from task_take_requests where request_id = $1::uuid`,
		g.grant).Scan(&attempt, &refused); err != nil || attempt != heldReturnFailed || refused {
		g.t.Fatalf("A's original grant %s holds attempt %q, refused %v, want %s: %v", g.grant, attempt, refused, heldReturnFailed, err)
	}
}

type heldReturnPlans struct{ team dispatch.WorkflowSnapshot }

func (p heldReturnPlans) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if p.team.Issue == "" || issue != p.team.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected workflow read of %s", issue)
	}
	return p.team, nil
}

func (heldReturnPlans) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, errors.New("a task return wrote a plan")
}

type heldReturnRequest struct {
	daemon, path, body, answer, marker string
	status                             int
	take                               dispatch.TaskTake
}

type heldReturnDispatch struct {
	t      *testing.T
	decide func(dispatch.TaskTake) (int, any)
	mu     sync.Mutex
	seen   []heldReturnRequest
}

func (d *heldReturnDispatch) serve(t *testing.T, daemon string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/take") ||
			(r.URL.RawQuery != "return=true" && r.URL.RawQuery != "") {
			d.t.Errorf("the %s daemon sent an unexpected Dispatch request: %s %s", daemon, r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		var take dispatch.TaskTake
		if err == nil {
			err = json.Unmarshal(body, &take)
		}
		if err != nil {
			d.t.Errorf("read the %s daemon's task take: %v", daemon, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if (r.URL.RawQuery == "return=true") != (take.Retry != nil) {
			d.t.Errorf("the %s daemon sent a mismatched task take: %s %s", daemon, r.URL, body)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		status, value := d.decide(take)
		answer, err := json.Marshal(value)
		if err != nil {
			d.t.Errorf("encode the answer to %s: %v", take.RequestID, err)
			http.Error(w, "encode return answer", http.StatusInternalServerError)
			return
		}
		d.mu.Lock()
		d.seen = append(d.seen, heldReturnRequest{daemon: daemon, path: r.URL.Path, body: string(body), answer: string(answer),
			status: status, take: take, marker: r.Header.Get(report.TaskReturnModeHeader)})
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	return server
}

func (d *heldReturnDispatch) requests() []heldReturnRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.seen)
}
