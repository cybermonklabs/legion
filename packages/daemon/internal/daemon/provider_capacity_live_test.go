package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func TestACapacityHoldStopsLaunchesAndAdmissionsAndEndsWithNoBurst(t *testing.T) {
	for _, tc := range []struct {
		name       string
		refuse     bool
		launches   [6]int
		admissions [6]int
	}{
		{name: "A without reports", launches: [6]int{8, 2}, admissions: [6]int{10}},
		{name: "B with reports", refuse: true, launches: [6]int{3, 0, 0, 0, 6, 1}, admissions: [6]int{4, 0, 0, 0, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launches, admissions, tripped := runProviderCapacityLive(t, tc.refuse)
			t.Logf("launches by minute %v, admissions by minute %v", launches, admissions)
			if tc.refuse && !tripped {
				t.Fatalf("capacity reports acknowledged but no hold: launches by minute %v, admissions by minute %v", launches, admissions)
			}
			if launches != tc.launches || admissions != tc.admissions {
				t.Fatalf("launches by minute %v, admissions by minute %v; want %v and %v", launches, admissions, tc.launches, tc.admissions)
			}
		})
	}
}

func TestCapacityHoldCountExcludesStoppedWaiters(t *testing.T) {
	t.Parallel()
	const stopped, eligible = "LEGION-1", "LEGION-2"
	state := api.State{
		Admission: api.Admission{Cap: 2, Waiting: []string{stopped, eligible}},
		Issues: map[string]api.Issue{
			stopped:  {Key: stopped, Status: "todo"},
			eligible: {Key: eligible, Status: "todo", WaitingLine: &api.WaitingLineView{Place: 1}},
		},
	}
	if got := capacityHoldView(wakepace.CapacityHold{}, state).HeldAdmissions; got != 1 {
		t.Fatalf("held admissions with one eligible and one stopped issue = %d, want 1", got)
	}
	state.Paused = &api.PausedView{}
	if got := capacityHoldView(wakepace.CapacityHold{}, state).HeldAdmissions; got != 0 {
		t.Fatalf("held admissions while the project is paused = %d, want 0", got)
	}
}

func runProviderCapacityLive(t *testing.T, refuse bool) (launches, admissions [6]int, tripped bool) {
	t.Helper()
	const (
		issues       = 10
		started      = 3
		firstGroup   = started + 1
		trip         = (started - 1) * testWakeInterval
		reportPeriod = 30 * time.Second
		lastReport   = trip + 2*time.Minute
		expiry       = lastReport + 2*time.Minute
		measured     = 6 * time.Minute
	)
	r := newPacingLive(t, time.Now().Add(-measured))
	r.cfg.AdmissionCap = issues
	r.o.githubAPI = admissionIssuesGitHub(t)
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	keys := make([]string, issues)
	for i := range keys {
		key := r.key(i + 1)
		keys[i] = key
		r.board.show(key, "todo")
		if i >= firstGroup {
			r.board.block(key, []string{blocker})
		}
	}
	r.boot()
	testwait.Eventually(t, "all ten enrolled roots recorded and four admitted at boot", r.d.stateMeets(func(s api.State) bool {
		for _, key := range keys {
			if _, found := s.Issues[key]; !found {
				return false
			}
		}
		return len(s.Admission.Active) == firstGroup && len(s.WakesWaiting) == started
	}))

	var workers []providerCapacityLiveWorker
	seenStarts := 0
	for elapsed := time.Duration(0); elapsed < measured; elapsed += testWakeInterval {
		wantStarts := min(issues, int(elapsed/testWakeInterval)+1)
		if tripped && elapsed > trip {
			wantStarts = started
			if elapsed >= expiry {
				wantStarts = min(issues, started+int((elapsed-expiry)/testWakeInterval)+1)
			}
		}
		if elapsed > 0 && wantStarts > seenStarts {
			r.clock.advanceTo(r.origin.Add(elapsed - time.Nanosecond))
			if got := r.rt.launches(); len(got) != seenStarts {
				t.Fatalf("runtime launches just before +%s = %+v, want %d", elapsed, got, seenStarts)
			}
			if tripped && elapsed == expiry {
				checkProviderCapacityLiveSilence(t, r, started, firstGroup)
			}
		}
		r.clock.advanceTo(r.origin.Add(elapsed))
		if wantStarts > seenStarts {
			arrivals := testwait.Until(t, fmt.Sprintf("%d runtime launches by +%s", wantStarts, elapsed), func() ([]waveLaunch, bool) {
				got := r.rt.launches()
				return got, len(got) >= wantStarts
			})
			if len(arrivals) != wantStarts {
				t.Fatalf("runtime launches at +%s = %+v, want %d", elapsed, arrivals, wantStarts)
			}
			seenStarts = wantStarts
			if elapsed == trip {
				for i, arrival := range arrivals {
					workers = append(workers, registerProviderCapacityLiveWorker(t, r, arrival.claim, i))
				}
			}
		}
		if elapsed >= trip && elapsed <= lastReport && (elapsed-trip)%reportPeriod == 0 {
			ordinal := int((elapsed-trip)/reportPeriod) + 1
			for i := range workers {
				workers[i].start(t, r)
				if refuse {
					workers[i].refuse(t, r, ordinal)
				}
			}
			hold := r.d.state().CapacityHold
			if elapsed == trip {
				tripped = hold != nil
			}
			if tripped {
				want := r.origin.Add(elapsed + 2*time.Minute)
				if !refuse || hold == nil || !hold.Until.Equal(want) || hold.HeldWakes != 1 {
					t.Fatalf("after report round %d: capacity hold = %+v, want one held wake and expiry at %s in the refusal run", ordinal, hold, want)
				}
				if elapsed == trip && hold.HeldAdmissions != 0 {
					t.Fatalf("before Dispatch removed the blockers, the held-admission count was %d, want 0", hold.HeldAdmissions)
				}
				checkProviderCapacityLiveCause(t, workers, hold.Cause, r.clock.Now(), elapsed == trip)
			} else if hold != nil {
				t.Fatalf("capacity hold began late in report round %d: %+v", ordinal, hold)
			}
			for i := range workers {
				workers[i].await(t, r, supervise.StateWorking)
				workers[i].end(t, r)
			}
		}
		if elapsed == trip {
			r.board.place(blocker, "done", "", false)
			for _, key := range keys[firstGroup:] {
				r.board.block(key, []string{})
				r.board.sequence(key, "U", 2)
				result, err := r.apply(t.Context(), "dispatch", "unblocked:"+key, intake.DispatchIssue{
					Key: key, Seq: 2, Type: "issue.updated", Status: "todo", Title: key, Rank: "U",
					HandedOver: true, ResolvedRepo: liveRepo, Blockers: []string{},
				})
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply blocker removal for %s: result %+v, error %v", key, result, err)
				}
			}
			if tripped {
				testwait.Eventually(t, "six newly eligible admissions counted behind the capacity hold", r.d.stateMeets(func(s api.State) bool {
					return s.CapacityHold != nil && s.CapacityHold.HeldAdmissions == issues-firstGroup && len(s.Admission.Active) == firstGroup
				}))
			} else {
				awaitProviderCapacityLiveAdmissions(t, r, issues, issues-started)
			}
		}
		if tripped && elapsed >= trip && elapsed < expiry {
			checkProviderCapacityLiveSilence(t, r, started, firstGroup)
		}
		if tripped && elapsed == expiry {
			awaitProviderCapacityLiveAdmissions(t, r, issues, issues-started-1)
			if hold := r.d.state().CapacityHold; hold != nil {
				t.Fatalf("capacity hold at expiry = %+v", hold)
			}
		}
	}
	r.clock.advanceTo(r.origin.Add(measured))
	if hold := r.d.state().CapacityHold; hold != nil {
		t.Fatalf("capacity hold at six minutes = %+v", hold)
	}
	for _, worker := range workers {
		want := 0
		if refuse {
			want = 1 + int((lastReport-trip)/reportPeriod)
		}
		if worker.reports != want {
			t.Fatalf("%s sent %d acknowledged capacity reports, want %d", worker.auth.ClaimToken, worker.reports, want)
		}
	}
	checkProviderCapacityLiveLogs(t, r, workers, r.origin.Add(trip), tripped)
	allStarts := r.rt.launches()
	if len(allStarts) != issues {
		t.Fatalf("runtime launches = %+v, want one per enrolled issue", allStarts)
	}
	seen := make(map[claim.Token]bool, issues)
	for i, launched := range allStarts {
		offset := time.Duration(i) * testWakeInterval
		if tripped && i >= started {
			offset = expiry + time.Duration(i-started)*testWakeInterval
		}
		if want := r.origin.Add(offset); !launched.at.Equal(want) || seen[launched.claim] {
			t.Fatalf("launch %d = %+v, want a distinct role at %s", i+1, launched, want)
		}
		seen[launched.claim] = true
		launches[int(launched.at.Sub(r.origin)/time.Minute)]++
	}
	for _, key := range keys {
		if token := r.token(key, claim.RoleArchitect); !seen[token] {
			t.Fatalf("no runtime launch for enrolled root %s's architect (%s)", key, token)
		}
	}
	rows, err := r.st.Pool().Query(t.Context(), `select issue, admitted_at from slots where issue = any($1::text[])`, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		var at time.Time
		if err := rows.Scan(&issue, &at); err != nil {
			t.Fatal(err)
		}
		offset := at.Sub(r.origin)
		if offset < 0 || offset >= measured || (tripped && offset >= trip && offset < expiry) {
			t.Fatalf("admission of %s at +%s falls outside the allowed measured times", issue, offset)
		}
		admissions[int(offset/time.Minute)]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return launches, admissions, tripped
}

func awaitProviderCapacityLiveAdmissions(t *testing.T, r *pacingLive, slots, waiting int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d committed admissions and %d queued wakes", slots, waiting), r.d.stateMeets(func(s api.State) bool {
		return len(s.Admission.Active) == slots && len(s.WakesWaiting) == waiting
	}))
}

func checkProviderCapacityLiveSilence(t *testing.T, r *pacingLive, launches, admissions int) {
	t.Helper()
	state := r.d.state()
	if got := r.rt.launches(); len(got) != launches || len(state.Admission.Active) != admissions || state.CapacityHold == nil {
		t.Fatalf("at +%s during hold: %d launches, admissions %v, capacity hold %+v; want %d launches, %d admissions, and an active hold",
			r.clock.Now().Sub(r.origin), len(got), state.Admission.Active, state.CapacityHold, launches, admissions)
	}
}

func checkProviderCapacityLiveCause(t *testing.T, workers []providerCapacityLiveWorker, cause []api.CapacityRefusalView, newest time.Time, first bool) {
	t.Helper()
	reporters := make(map[string]bool, len(workers))
	for _, worker := range workers {
		reporters[string(worker.auth.ClaimToken)] = false
	}
	seen, hasNewest := 0, false
	for _, report := range cause {
		reported, known := reporters[report.Claim]
		if !known || report.Status != http.StatusTooManyRequests || report.At.Before(newest.Add(-time.Minute)) || report.At.After(newest) {
			t.Fatalf("capacity cause outside the reporting roles, status, or time window: %+v", cause)
		}
		if !reported {
			reporters[report.Claim] = true
			seen++
		}
		hasNewest = hasNewest || report.At.Equal(newest)
	}
	if len(cause) != 3 || seen < 2 || !hasNewest || (first && seen != len(workers)) {
		t.Fatalf("capacity cause = %+v, want three reports including the newest from at least two roles (all three at the first trip)", cause)
	}
}

func checkProviderCapacityLiveLogs(t *testing.T, r *pacingLive, workers []providerCapacityLiveWorker, trip time.Time, tripped bool) {
	t.Helper()
	const began, ended = "provider capacity hold began", "provider capacity hold ended"
	var events []string
	for line := range strings.Lines(r.logs.String()) {
		if !strings.HasSuffix(line, "\n") {
			continue
		}
		var entry struct {
			Message  string                    `json:"msg"`
			Until    time.Time                 `json:"until"`
			Refusals []api.CapacityRefusalView `json:"refusals"`
		}
		if !strings.Contains(line, began) && !strings.Contains(line, ended) {
			continue
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode capacity log: %v", err)
		}
		switch entry.Message {
		case began:
			if !entry.Until.Equal(trip.Add(2 * time.Minute)) {
				t.Fatalf("start log deadline = %s, want two minutes after %s", entry.Until, trip)
			}
			checkProviderCapacityLiveCause(t, workers, entry.Refusals, trip, true)
			events = append(events, began)
		case ended:
			events = append(events, ended)
		}
	}
	if tripped {
		if len(events) != 2 || events[0] != began || events[1] != ended {
			t.Fatalf("capacity log events = %v, want exactly one start followed by one end", events)
		}
	} else if len(events) != 0 {
		t.Fatalf("capacity log events with no observed hold = %v, want none", events)
	}
}

type providerCapacityLiveWorker struct {
	auth    claim.ReadyRequest
	shim    *shim
	prompts chan shimwire.Prompt
	prompt  shimwire.Prompt
	reports int
}

func registerProviderCapacityLiveWorker(t *testing.T, r *pacingLive, token claim.Token, i int) providerCapacityLiveWorker {
	t.Helper()
	testwait.Eventually(t, "the fake runtime's spawn of "+string(token), func() bool {
		m, ok := r.supervisor().Machine(token)
		return ok && m.Claim().Locator != nil
	})
	launch := lastLaunch(t, r.rt.fake(), token)
	session := fmt.Sprintf("ses_capacity_%d", i+1)
	r.notices.holds(string(token), session)
	sh := dialShim(t, waveStreamAddress(t, r.logs), launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil || registration.ClaimToken != token || registration.Generation != launch.Generation || registration.Secret == "" {
		t.Fatalf("invalid registration for %s at generation %d: claim %s, generation %d, decode error %v", token, launch.Generation, registration.ClaimToken, registration.Generation, err)
	}
	worker := providerCapacityLiveWorker{
		auth: claim.ReadyRequest{ClaimToken: token, SessionID: session, Secret: registration.Secret, Generation: launch.Generation},
		shim: sh, prompts: make(chan shimwire.Prompt, 8),
	}
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("decode frame for %s: %v", token, err)
				return
			}
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				sh.answerState(f.ID, sh.inTurn.Load())
			case shimwire.Prompt:
				sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
				select {
				case worker.prompts <- f:
				case <-sh.stopping:
					return
				}
			}
		}
	})
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/ready", worker.auth, false)
	if status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return worker
}

func (w *providerCapacityLiveWorker) await(t *testing.T, r *pacingLive, state supervise.ClaimState) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%s in state %s", w.auth.ClaimToken, state), func() bool {
		m, ok := r.supervisor().Machine(w.auth.ClaimToken)
		return ok && m.Claim().State == state
	})
}

func (w *providerCapacityLiveWorker) start(t *testing.T, r *pacingLive) {
	t.Helper()
	select {
	case w.prompt = <-w.prompts:
	default:
	}
	w.shim.send(shimwire.AgentStart{DeliveryID: w.prompt.DeliveryID})
	w.await(t, r, supervise.StateWorking)
}

func (w *providerCapacityLiveWorker) end(t *testing.T, r *pacingLive) {
	t.Helper()
	w.shim.send(shimwire.AgentEnd{})
	if w.prompt.ID != "" {
		w.shim.send(shimwire.PromptResult{ID: w.prompt.ID, AgentInvoked: true})
		w.prompt = shimwire.Prompt{}
	}
	w.await(t, r, supervise.StateIdle)
}

func (w *providerCapacityLiveWorker) refuse(t *testing.T, r *pacingLive, ordinal int) {
	t.Helper()
	if ordinal != w.reports+1 {
		t.Fatalf("new refusal ordinal for %s = %d, want %d", w.auth.ClaimToken, ordinal, w.reports+1)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/activity", map[string]any{
		"claimToken": w.auth.ClaimToken, "sessionId": w.auth.SessionID, "secret": w.auth.Secret, "generation": w.auth.Generation,
		"capacityRefusalCount": ordinal,
		"capacityRefusals":     []map[string]int{{"ordinal": ordinal, "status": http.StatusTooManyRequests, "ageMs": 0}},
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("capacity refusal %d from %s = %d %s, want 204", ordinal, w.auth.ClaimToken, status, body)
	}
	w.reports++
}
