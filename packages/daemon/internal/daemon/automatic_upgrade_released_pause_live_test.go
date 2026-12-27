//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestReleasedDaemonPauseSurvivesKindReupgrade(t *testing.T) {
	if os.Getenv("LEGION_E2E_RELEASED_PAUSE") != "1" {
		t.Skip("automatic-upgrade-kind.sh --released-pause supplies the isolated Kind environment and both actual binaries")
	}
	fixtureenv.Live(t)
	r := newUpgradeRun(t)
	defer r.writeReport()
	// Both released and candidate daemons use the checked, on-disk executables.
	writer := roleProfileEnv(t, "LEGION_E2E_RELEASED_DAEMON")
	candidate := roleProfileEnv(t, "LEGION_E2E_CANDIDATE_DAEMON")
	seed := roleProfileEnv(t, "LEGION_E2E_RELEASED_SEED")
	architect, err := claim.NewToken(r.ptoken, r.issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	planner, err := claim.NewToken(r.ptoken, r.issue, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	head := r.origin.head(r.origin.branch)
	reportBody := string(headBody(r.issue, "implement", head))
	workerModel, architectModel := r.releasedPauseModels(architect)
	reportCall := workerModel.arm("Phase: implementing.", map[string]any{
		"op": "handoff_complete", "summary": "The original released worker finished.", "report": reportBody,
	}, true)
	const inFlight = "Released pause fixture: hold the architect's current turn"
	const queued = "Released pause fixture: deliver this queued work only after resume"
	architectCall := architectModel.arm(inFlight, map[string]any{"op": "read_build"}, true)
	queuedCall := architectModel.arm(queued, map[string]any{"op": "read_build"}, true)
	t.Cleanup(reportCall.release)
	t.Cleanup(architectCall.release)
	t.Cleanup(queuedCall.release)
	var original, stopped, pausedArchitect releasedPauseClaim
	var attempt string
	var delivery api.DeliveryView
	var pause api.ProjectPauseResponse
	var stop func()
	var receiver *scratchDispatch
	const reason = "Preserve a released project pause across a daemon change"
	r.step("boot-the-released-writer-on-its-own-schema", func(s *upgradeStep) {
		r.seedReleasedPause(s, seed)
		stop = r.bootReleasedPause(s, writer, r.images[0], r.front.url, true)
		var seedResume api.ProjectResumeResponse
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/project/resume", nil, &seedResume)
		if seedResume.Pause.ID <= 0 || seedResume.Pause.EndedAt == nil {
			s.fail("the released fixture's initial pause was not lifted: %+v", seedResume.Pause)
		}
		s.await(6*time.Minute, "the released root's registration", func() (bool, string) {
			got := r.releasedPauseClaim(s, architect)
			return got.Session != "" && got.Incarnation != "" && got.Launches == 1, fmt.Sprintf("%+v", got)
		})
	})
	r.step("released-root-stop-is-refused-without-changing-its-launch", func(s *upgradeStep) {
		before := r.releasedPauseClaim(s, architect)
		status, body := r.d.request(http.MethodPost, releasedPauseClaimRoute(architect, "stop"), nil, true)
		var failure api.Failure
		if err := json.Unmarshal(body, &failure); err != nil || status != http.StatusConflict ||
			!strings.Contains(failure.Error, "the tree's root claim ends only when its tree closes") {
			s.fail("root stop = HTTP %d %s (%v), want the released writer's specific root-stop refusal", status, body, err)
		}
		got := r.releasedPauseClaim(s, architect)
		if !got.sameLaunch(before) || got.Incarnation == "" {
			s.fail("the refused stop changed the root's live launch: before %+v, after %+v", before, got)
		}
		s.note("root stop answered HTTP %d and left the original root process running", status)
	})
	r.step("the-released-writer-holds-the-project-and-stops-only-the-named-role", func(s *upgradeStep) {
		reportCall.awaitReached(t, 6*time.Minute)
		r.deliverReleasedPauseTask(s, architect, inFlight)
		architectCall.awaitReached(t, 4*time.Minute)
		for _, token := range []claim.Token{architect, r.implementer} {
			s.await(2*time.Minute, "the original turn of "+string(token), func() (bool, string) {
				got := r.releasedPauseClaim(s, token)
				if token == r.implementer {
					original = got
				}
				return got.State == "working" && got.Incarnation != "" && got.Session != "" && got.Generation > 0 &&
					got.Launches == 1 && got.Pending != nil && got.Pending.ConfirmedAt != nil, fmt.Sprintf("%+v", got)
			})
		}
		var attempts int
		if err := r.st.Pool().QueryRow(t.Context(), `select count(*), coalesce(min(record->>'id'), '') from step_starts
			where issue = $1 and claim = $2 and role = 'implementer' and kind = 'step' and run = 'open'`,
			r.issue, string(r.implementer)).Scan(&attempts, &attempt); err != nil || attempts != 1 || attempt == "" {
			s.fail("read exactly one original implementer attempt: count %d, id %q, error %v", attempts, attempt, err)
		}
		s.note("original attempt %s, physical launch %d, session %s, incarnation %s",
			attempt, original.Generation, original.Session, original.Incarnation)
		if pods := r.livePods(s); len(pods) == 0 {
			s.fail("released worker registration did not produce an issue pod")
		}
		// This operator-created planner owns no step of the seeded implementation plan.
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims",
			api.SpawnRequest{Tree: r.issue, Issue: r.issue, Role: claim.RolePlanner}, true)
		var spawned api.OperatorClaim
		if err := json.Unmarshal(body, &spawned); err != nil || status != http.StatusCreated || spawned.Token != planner {
			s.fail("spawn the independent non-root planner = HTTP %d %s (%v), want a new claim %s", status, body, err, planner)
		}
		var running releasedPauseClaim
		s.await(6*time.Minute, "the independent planner's real registration", func() (bool, string) {
			running = r.releasedPauseClaim(s, planner)
			return running.Session != "" && running.Incarnation != "" && running.Generation > 0 && running.Launches == 1,
				fmt.Sprintf("%+v", running)
		})
		r.releasedPauseRequest(s, http.MethodPost, releasedPauseClaimRoute(planner, "stop"), nil, nil)
		s.await(4*time.Minute, "the released daemon's explicit non-root stop", func() (bool, string) {
			stopped = r.releasedPauseClaim(s, planner)
			return stopped.State == "retired" && stopped.Incarnation == "" && stopped.Generation == running.Generation &&
				stopped.Launches == running.Launches, fmt.Sprintf("%+v", stopped)
		})
		s.note("the released operator stopped %s at launch %d", planner, stopped.Generation)
		delivery = r.deliverReleasedPauseTask(s, architect, queued)
		r.requireReleasedPauseQueue(s, architect, delivery, queued)
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: reason}, &pause)
		if pause.Pause.ID <= 0 || pause.Pause.Reason != reason || pause.Pause.EndedAt != nil {
			s.fail("the released pause is not open: %+v", pause.Pause)
		}
		// An idle role must stop for the pause, but the implementer's report is still in flight.
		architectCall.release()
		s.await(4*time.Minute, "the released pause to stop the architect without taking its queued work", func() (bool, string) {
			pausedArchitect = r.releasedPauseClaim(s, architect)
			return pausedArchitect.State == "suspended" && pausedArchitect.Incarnation == "" &&
				pausedArchitect.Session != "" && pausedArchitect.Launches == 1, fmt.Sprintf("%+v", pausedArchitect)
		})
		r.requireReleasedPauseQueue(s, architect, delivery, queued)
		r.requireReleasedPauseLaunch(s, r.implementer, original, "the released pause")
		r.requireReleasedPauseStopped(s, planner, stopped, "the released pause")
		r.requireReleasedPauseCallHeld(s, reportCall)
		r.requireReleasedPauseQueueUnseen(s, queuedCall)
		stop()
	})
	r.step("re-upgrade-keeps-the-same-pause-and-does-not-start-a-worker", func(s *upgradeStep) {
		var dispatchURL string
		receiver, dispatchURL = r.startReleasedPauseReceiver(s, head)
		stop = r.bootReleasedPause(s, candidate, r.images[1], dispatchURL, false)
		var state struct{ Paused *api.PausedView }
		r.releasedPauseRequest(s, http.MethodGet, "/legion/v1/state", nil, &state)
		if state.Paused == nil || state.Paused.ID != pause.Pause.ID || state.Paused.Reason != reason || !state.Paused.Since.Equal(pause.Pause.Since) {
			s.fail("re-upgrade did not preserve pause %+v: got %+v", pause.Pause, state.Paused)
		}
		r.requireReleasedPauseLaunch(s, r.implementer, original, "the candidate boot while paused")
		r.requireReleasedPauseStopped(s, planner, stopped, "the candidate boot while paused")
		r.requireReleasedPauseLaunch(s, architect, pausedArchitect, "the candidate boot while paused")
		r.requireReleasedPauseQueue(s, architect, delivery, queued)
		r.requireReleasedPauseCallHeld(s, reportCall)
		r.requireReleasedPauseQueueUnseen(s, queuedCall)
		read := dispatch.New(receiver.base, api.DaemonAPIVersion(), dispatch.BearerTransport(receiver.token, nil))
		s.await(4*time.Minute, "Dispatch to import the original live launch while paused", func() (bool, string) {
			snapshot, err := read.WorkflowSnapshot(t.Context(), r.issue)
			if err != nil {
				return false, err.Error()
			}
			found, ok := taskAttemptOf(snapshot, attempt)
			if !ok {
				return false, fmt.Sprintf("Dispatch has not imported attempt %s", attempt)
			}
			if !found.Current || found.Report != nil || len(found.Launches) != 1 ||
				found.Launches[0].Number != original.Generation || found.Launches[0].Session != original.Session ||
				found.Launches[0].Retired {
				s.fail("Dispatch did not import the single, still-live original launch: %+v", found)
			}
			return true, ""
		})
		r.requireReleasedPauseQueueUnseen(s, queuedCall)
	})
	r.step("one-authorized-resume-does-not-revive-the-intentionally-stopped-role", func(s *upgradeStep) {
		var resume api.ProjectResumeResponse
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/project/resume", nil, &resume)
		if resume.Pause.ID != pause.Pause.ID || resume.Pause.EndedAt == nil || resume.Pause.EndedBy == nil || resume.Pause.EndedBy.Kind != "operator" {
			s.fail("resume did not end the released pause as an operator: %+v", resume)
		}
		r.requireReleasedPauseLaunch(s, r.implementer, original, "the authorized resume")
		r.requireReleasedPauseStopped(s, planner, stopped, "the authorized resume")
		reportCall.release()
		queuedCall.awaitReached(t, 4*time.Minute)
		s.await(2*time.Minute, "the original delivery to reach the architect", func() (bool, string) {
			held := r.releasedPauseClaim(s, architect)
			got := held.Pending
			if held.Launches > pausedArchitect.Launches+1 {
				s.fail("project resume launched the queued role more than once: before %+v, after %+v", pausedArchitect, held)
			}
			return got != nil && got.ID == delivery.ID && got.Task == queued && got.QueuedAt.Equal(delivery.QueuedAt) &&
				got.ConfirmedAt != nil && held.Launches == pausedArchitect.Launches+1 && held.Session == pausedArchitect.Session &&
				held.Incarnation != "", fmt.Sprintf("%+v, pending %+v", held, got)
		})
		s.note("retained delivery %s started one turn in the architect's original session %s", delivery.ID, pausedArchitect.Session)
		queuedCall.release()
		if result := reportCall.awaitResult(t, 4*time.Minute); result.isError {
			s.fail("the original implementer's report tool failed: %s", result.text)
		}
		if result := queuedCall.awaitResult(t, 4*time.Minute); result.isError {
			s.fail("the queued work did not reach the architect: %s", result.text)
		}
		r.requireReleasedPauseReport(s, receiver, attempt, original, head, reportBody)
		got := r.releasedPauseClaim(s, r.implementer)
		if got.Generation != original.Generation || got.Session != original.Session || got.Launches != original.Launches {
			s.fail("the report introduced another implementer launch: original %+v, after %+v", original, got)
		}
		r.requireReleasedPauseStopped(s, planner, stopped, "settlement of the resumed work")
		if got := r.releasedPauseClaim(s, architect); got.Launches != pausedArchitect.Launches+1 || got.Session != pausedArchitect.Session {
			s.fail("resumed queued work did not keep one restart in the original session: before %+v, after %+v", pausedArchitect, got)
		}
		stop()
	})
}

type releasedPauseClaim struct {
	State, Session, Incarnation string
	Generation                  uint64
	Launches                    int
	Pending                     *api.DeliveryView
}

func (c releasedPauseClaim) sameLaunch(other releasedPauseClaim) bool {
	return c.Session == other.Session && c.Incarnation == other.Incarnation &&
		c.Generation == other.Generation && c.Launches == other.Launches
}

func releasedPauseClaimRoute(token claim.Token, op string) string {
	return "/legion/v1/operator/claims/" + string(token) + "/" + op
}

func (r *upgradeRun) releasedPauseClaim(s *upgradeStep, token claim.Token) releasedPauseClaim {
	var result api.OperatorClaims
	r.releasedPauseRequest(s, http.MethodGet, "/legion/v1/operator/claims?token="+url.QueryEscape(string(token)), nil, &result)
	if len(result.Claims) != 1 || result.Claims[0].Token != token {
		s.fail("operator did not read the exact claim %s: %+v", token, result.Claims)
	}
	held := result.Claims[0]
	c := releasedPauseClaim{State: held.State, Session: held.Session, Generation: held.Generation, Pending: held.Pending}
	if held.Locator != nil {
		c.Incarnation = held.Locator.Incarnation
		if c.Incarnation == "" {
			s.fail("the locator of %s has no incarnation: %+v", token, held.Locator)
		}
	}
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from claim_launches where claim=$1`, string(token)).Scan(&c.Launches); err != nil {
		s.fail("read exact launch history for %s: %v", token, err)
	}
	return c
}

func (r *upgradeRun) requireReleasedPauseLaunch(s *upgradeStep, token claim.Token, want releasedPauseClaim, where string) {
	got := r.releasedPauseClaim(s, token)
	if !got.sameLaunch(want) {
		s.fail("%s changed the launch of %s: before %+v, after %+v", where, token, want, got)
	}
}

func (r *upgradeRun) requireReleasedPauseStopped(s *upgradeStep, token claim.Token, want releasedPauseClaim, where string) {
	got := r.releasedPauseClaim(s, token)
	if !got.sameLaunch(want) || (got.State != "retired" && got.State != "queued") {
		s.fail("%s revived the intentionally stopped %s: stopped %+v, now %+v", where, token, want, got)
	}
}

func (r *upgradeRun) deliverReleasedPauseTask(s *upgradeStep, token claim.Token, text string) api.DeliveryView {
	var answer api.OperatorClaim
	r.releasedPauseRequest(s, http.MethodPost, releasedPauseClaimRoute(token, "deliver"), api.DeliverRequest{Task: text}, &answer)
	if answer.Token != token || answer.Pending == nil || answer.Pending.ID == "" ||
		answer.Pending.Task != text || answer.Pending.QueuedAt.IsZero() {
		s.fail("the operator did not queue %q for %s: %+v, pending %+v", text, token, answer, answer.Pending)
	}
	return *answer.Pending
}

func (r *upgradeRun) requireReleasedPauseQueue(s *upgradeStep, token claim.Token, want api.DeliveryView, text string) {
	got := r.releasedPauseClaim(s, token).Pending
	if got == nil || got.ID != want.ID || got.Task != text || !got.QueuedAt.Equal(want.QueuedAt) ||
		got.DeliveredAt != nil || got.ConfirmedAt != nil {
		s.fail("queued work %s was changed, lost, or sent before resume: want %+v, got %+v", want.ID, want, got)
	}
	s.note("queued work %s is still unsent for %s", got.ID, token)
}

func (r *upgradeRun) requireReleasedPauseCallHeld(s *upgradeStep, call *paneCall) {
	select {
	case <-call.result:
		s.fail("the worker made %s before project resume", call.id)
	case <-call.refused:
		s.fail("the worker attempted %s before project resume", call.id)
	default:
	}
}

func (r *upgradeRun) requireReleasedPauseQueueUnseen(s *upgradeStep, call *paneCall) {
	select {
	case <-call.reached:
		s.fail("the queued work reached the model before project resume: %q", call.marker)
	default:
	}
}

func (r *upgradeRun) releasedPauseModels(architect claim.Token) (worker, owner *completionStandin) {
	t := r.t
	t.Helper()
	worker = &completionStandin{modelStandin: &modelStandin{name: roleProfileModel}, harness: runtime.BackendOmp}
	owner = &completionStandin{modelStandin: &modelStandin{name: roleProfileModel}, harness: runtime.BackendOmp}
	base := serveRoleProfileHTTP(t, r.bind, r.host, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		model := http.Handler(r.model)
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1/messages") {
			body, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil {
				http.Error(w, "read the fixture model request", http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			var messages roleProfileMessages
			if json.Unmarshal(body, &messages) == nil {
				switch ownTopic(messages.systemText(), func(token string) bool {
					return token == string(r.implementer) || token == string(architect)
				}) {
				case string(r.implementer):
					model = worker
				case string(architect):
					model = owner
				}
			}
		}
		model.ServeHTTP(w, req)
	}))
	maps := r.kube.CoreV1().ConfigMaps(roleProfileNamespace)
	route, err := maps.Get(t.Context(), upgradeRouteConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the isolated model configuration: %v", err)
	}
	route.Data["models.yml"] = roleProfileModels(base)
	if _, err := maps.Update(t.Context(), route, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("route the released worker's report tool through the existing model fixture: %v", err)
	}
	return worker, owner
}

func (r *upgradeRun) startReleasedPauseReceiver(s *upgradeStep, head string) (*scratchDispatch, string) {
	t := r.t
	binary := roleProfileEnv(t, "LEGION_E2E_RELEASED_PAUSE_DISPATCH")
	d := newScratchDispatch(t, r.work, binary, testdb.PlainDatabase(t, "released_pause_dispatch"), r.work)
	d.dir, d.webDist = r.work, r.work
	d.env = sharedScratchBroker().dispatchEnv()
	d.log = evidenceFile(t, filepath.Join(r.evidence, "daemon-dispatch.log"))
	d.socket, d.port = ownPort(t)
	d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
	origin, err := url.Parse(d.base)
	if err != nil {
		s.fail("parse scratch Dispatch address: %v", err)
	}
	proxy := serveRoleProfileHTTP(t, r.bind, r.host, httputil.NewSingleHostReverseProxy(origin))
	t.Cleanup(func() { d.stop() })
	d.acceptProofsAt(proxy)
	user := &handoffDispatch{scratchDispatch: d, client: &http.Client{Timeout: 10 * time.Second}}
	s.note("booted real scratch Dispatch executable %s", twoTreeDigest(t, binary))
	user.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.project, "name": "Released pause proof"}, http.StatusCreated, nil)
	repo := upgradeRepository.String()
	user.user(http.MethodPut, "/api/v1/projects/"+r.project+"/default-repository", map[string]any{"repo": repo}, http.StatusOK, nil)
	for i, title := range []string{r.taskTitle(), "Unrelated task"} {
		var created struct{ Key string }
		user.user(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.project, "title": title}, http.StatusCreated, &created)
		if want := fmt.Sprintf("%s-%d", r.project, i+1); created.Key != want {
			s.fail("scratch Dispatch issued %q, want the released seed's original issue %q", created.Key, want)
		}
		user.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{
			"status": "in_progress", "labels": []string{"legion"},
		}, http.StatusOK, nil)
	}
	conn, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		s.fail("connect to the scratch Dispatch database: %v", err)
	}
	defer conn.Close(testwait.Context(t))
	// The scratch receiver does not consume GitHub events; record the fixture's actual origin head.
	if _, err := conn.Exec(t.Context(), `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		attribution_complete, title, url, event_at, checked_at, verified_head_repository,
		verified_repository_head_sha, verified_repository_event_at)
		values ($1, 1, $2, $3, 'main', 'open', $4, 'title_body', true, $5, $6,
		statement_timestamp(), statement_timestamp(), $1, $2, statement_timestamp())`,
		repo, head, claim.IssueBranch(r.issue), r.issue, r.taskTitle(), "https://github.com/"+repo+"/pull/1"); err != nil {
		s.fail("record the original pull request in scratch Dispatch: %v", err)
	}
	return d, proxy
}

func (r *upgradeRun) requireReleasedPauseReport(s *upgradeStep, receiver *scratchDispatch, attempt string, original releasedPauseClaim, head, body string) {
	client := dispatch.New(receiver.base, api.DaemonAPIVersion(), dispatch.BearerTransport(receiver.token, nil))
	evidence := s.await(4*time.Minute, "the real Dispatch receipt for the original attempt and launch", func() (bool, string) {
		snapshot, err := client.WorkflowSnapshot(r.t.Context(), r.issue)
		if err != nil {
			return false, err.Error()
		}
		found, ok := taskAttemptOf(snapshot, attempt)
		if !ok || found.Report == nil {
			return false, fmt.Sprintf("attempt %s present %t, report %+v", attempt, ok, found.Report)
		}
		receipt := found.Report
		if !receipt.ForLaunch(r.issue, attempt, original.Generation, original.Session) ||
			receipt.Commit != head || strings.TrimSpace(receipt.Body) != strings.TrimSpace(body) ||
			(receipt.Status != report.Accepted && receipt.Status != report.Applied) || receipt.ID == "" ||
			len(found.Launches) != 1 || found.Launches[0].Number != original.Generation || found.Launches[0].Session != original.Session {
			s.fail("Dispatch did not keep one report on the original launch: %+v, launches %+v", receipt, found.Launches)
		}
		for _, other := range snapshot.Attempts {
			if other.Task == found.Task && other.ID != attempt {
				s.fail("resumed work has a second attempt: original %s, other %s", attempt, other.ID)
			}
		}
		conn, err := pgx.Connect(r.t.Context(), receiver.database)
		if err != nil {
			s.fail("read the real Dispatch receipt count: %v", err)
		}
		defer conn.Close(testwait.Context(r.t))
		var count int
		var id string
		if err := conn.QueryRow(r.t.Context(), `select count(*), coalesce(min(id::text), '')
			from workflow_run_reports where issue_key = $1 and run_id = $2::uuid`,
			r.issue, attempt).Scan(&count, &id); err != nil || count != 1 || id != receipt.ID {
			s.fail("Dispatch kept %d receipts for attempt %s, first %q, error %v; want exactly %s", count, attempt, id, err, receipt.ID)
		}
		return true, fmt.Sprintf("receipt %s on attempt %s, launch %d and session %s", receipt.ID, attempt, receipt.Launch, receipt.Session)
	})
	s.note("%s", evidence)
}

func (r *upgradeRun) releasedPauseRequest(s *upgradeStep, method, path string, request, answer any) {
	status, body := r.d.request(method, path, request, true)
	if status != http.StatusOK {
		s.fail("%s %s: HTTP %d: %s", method, path, status, body)
	}
	if answer != nil {
		if err := json.Unmarshal(body, answer); err != nil {
			s.fail("decode %s: %v", path, err)
		}
	}
	s.note("%s %s answered HTTP %d", method, path, status)
}

func (r *upgradeRun) seedReleasedPause(s *upgradeStep, seed string) {
	unrelated := r.project + "-2"
	r.board.show(r.issue, "in_progress")
	r.board.show(unrelated, "in_progress")
	input, err := json.Marshal(map[string]any{
		"DSN": r.dsn, "Project": r.project, "Issue": r.issue, "Title": r.taskTitle(), "Rank": "A",
		"Head": r.origin.head(r.origin.branch), "Repository": upgradeRepository.String(), "Number": 1, "LastSeq": 1,
		"Unrelated": unrelated, "UnrelatedSeq": 1,
	})
	if err != nil {
		s.fail("encode released seed input: %v", err)
	}
	path := filepath.Join(r.t.TempDir(), "input.json")
	if err := os.WriteFile(path, input, 0o600); err != nil {
		s.fail("write released seed input: %v", err)
	}
	if out, err := exec.CommandContext(testwait.Context(r.t), seed, path).CombinedOutput(); err != nil {
		s.fail("released schema and task seed failed: %v (%s)", err, scrubReleasedPause(out, r.dsn))
	}
	s.note("ran released seed executable %s", twoTreeDigest(r.t, seed))
}

func (r *upgradeRun) bootReleasedPause(s *upgradeStep, binary, image, dispatchURL string, writer bool) func() {
	t := r.t
	r.boots++
	dir := t.TempDir()
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)),
		EnvoyURL: r.listener, DispatchURL: dispatchURL, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	body, err := os.ReadFile(path)
	if err != nil {
		s.fail("read the generated Kind config: %v", err)
	}
	var file map[string]any
	if err := yaml.Unmarshal(body, &file); err != nil {
		s.fail("decode the generated Kind config: %v", err)
	}
	if writer {
		file["runtime"].(map[string]any)["kubernetes"].(map[string]any)["idle_release"] = map[string]int{"idle_minutes": 10, "backstop_minutes": 60}
	}
	app := func(role string, id int) map[string]any {
		payload := fmt.Sprintf(`{"installations":{"legion-e2e":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return map[string]any{"app_id": id, "token_command": "printf '%s\\n' " + shellQuote(payload)}
	}
	file["github_apps"] = map[string]any{"implement": app("implement", 1), "review": app("review", 2)}
	body, err = yaml.Marshal(file)
	if err != nil {
		s.fail("encode the adjusted Kind config: %v", err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		s.fail("write the adjusted Kind config: %v", err)
	}
	r.cfg = loadRoleProfileConfig(t, path)
	upstream, err := url.Parse(r.github)
	if err != nil {
		s.fail("parse fixture GitHub URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	proxy, ca := loopbackGitHub(t, r.work, r.origin.head(r.origin.branch), func(w http.ResponseWriter, req *http.Request) bool {
		switch req.URL.Path {
		case "/apps/legion-implement", "/apps/legion-review", "/users/legion-implement[bot]", "/users/legion-review[bot]", "/rate_limit":
			return false
		case "/installation/repositories":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, upgradeRepository.String())
			return true
		case "/graphql":
			body, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil {
				http.Error(w, "could not read the fixture's GraphQL request", http.StatusBadRequest)
				return true
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte("viewer")) {
				return false
			}
		}
		forward.ServeHTTP(w, req)
		return true
	})
	brokerURL, err := url.Parse(r.broker.URL)
	if err != nil || brokerURL.Hostname() == "" {
		s.fail("the local Kind broker has no valid address: %v", err)
	}
	cluster, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		s.fail("load the isolated Kind API endpoint: %v", err)
	}
	apiURL, err := url.Parse(cluster.Host)
	if err != nil || apiURL.Hostname() == "" {
		s.fail("the isolated Kind API has no valid address: %v", err)
	}
	env := append(fixtureenv.Isolated(dir), "LEGION_LISTEN_FD=3", "HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy,
		"NO_PROXY=127.0.0.0/8,localhost,::1,"+r.host+","+brokerURL.Host+","+apiURL.Host, "SSL_CERT_FILE="+ca,
		"SSL_CERT_DIR="+os.Getenv("SSL_CERT_DIR"))
	env = sharedScratchBroker().withDaemonIdentity(env)
	check := exec.CommandContext(testwait.Context(t), binary, "config", "check", "--config", path)
	check.Env, check.ExtraFiles = env, []*os.File{r.apiSocket}
	if out, err := check.CombinedOutput(); err != nil || strings.Contains(string(out), "pause unavailable:") {
		s.fail("Kind config check refused the pause fixture: %v (%s)", err, scrubReleasedPause(out, r.dsn))
	}
	logs := &syncBuffer{}
	cmd := exec.Command(binary, "start", "--config", path)
	cmd.Env, cmd.ExtraFiles, cmd.Stdout, cmd.Stderr = env, []*os.File{r.apiSocket}, logs, logs
	if err := cmd.Start(); err != nil {
		s.fail("start %s: %v", binary, err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	stop := sync.OnceFunc(func() {
		stopLegion(t, cmd, exited)
		file := filepath.Join(r.evidence, fmt.Sprintf("daemon-%d.log", r.boots))
		writeProofFile(t, file, scrubReleasedPause([]byte(logs.String()), r.dsn))
	})
	t.Cleanup(stop)
	wantDigest := twoTreeDigest(t, binary)
	base := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(r.apiPort))
	r.d = &daemon{t: t, cfg: r.cfg, base: base, client: &http.Client{Timeout: 3 * time.Second}}
	s.await(3*time.Minute, "the exact daemon to answer health", func() (bool, string) {
		select {
		case <-exited:
			s.fail("daemon exited: %s", scrubReleasedPause([]byte(logs.String()), r.dsn))
		default:
		}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/healthz", nil)
		response, err := r.d.client.Do(req)
		if err != nil {
			return false, err.Error()
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK, response.Status
	})
	if got := twoTreeDigest(t, fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid)); got != wantDigest {
		s.fail("daemon executable digest %s, want %s", got, wantDigest)
	}
	s.note("booted daemon executable %s with worker image %s", wantDigest, image)
	return stop
}

func scrubReleasedPause(out []byte, dsn string) string {
	return strings.ReplaceAll(string(out), dsn, "<isolated fixture database>")
}
