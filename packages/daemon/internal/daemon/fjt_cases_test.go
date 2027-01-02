package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A fresh session of an idle worker replaces its process at once, with the slot and without it. Its task waits for the slot.
func TestFJTIdle(t *testing.T) {
	for _, kind := range []string{"B1", "T", "H", "F"} {
		for _, door := range []string{fjtRF, fjtCF} {
			t.Run(kind+"."+door, func(t *testing.T) {
				t.Parallel()
				r := newFJTRig(t, fjtKinds[kind], "idle."+kind+":"+door, nil)
				w, m := r.workers[0], r.model
				held := r.slot(w.Issue)
				stops := r.rt.suspendedOf(w.Token)
				status, note, body := r.retry(door)
				r.t.Logf("FJT: idle %s %s answered %d, slot before %t: %q", kind, door, status, held, note)
				if status != http.StatusOK && status != http.StatusAccepted {
					r.red("idle-answer", "%d: %s", status, body)
				}
				r.model.fresh, r.model.end = true, "nomsg"
				r.eventually("the process of the idle worker to be replaced", func() bool { return r.launches() == 1 })
				if now := r.rt.suspendedOf(w.Token); now != stops+1 {
					r.red("idle-stop", "the old process was stopped %d times, want once", now-stops)
				}
				if !held && !m.free() {
					want := string(w.Token) + " is back in a new session, and the task of its phase implementing waits for an admission slot of " + w.Issue + ", which holds none"
					if !strings.HasPrefix(note, want) || len(r.blockers) > 0 && !strings.Contains(note, r.blockers[0]) {
						r.red("idle-answer", "the answer says %q, want %q", note, want)
					}
				}
				if held && note != "" {
					r.red("idle-answer", "the issue holds its slot, and the answer says %q", note)
				}
				spec := lastLaunch(r.t, r.rt.Runtime, w.Token)
				if spec.ResumeSession != "" || spec.ResumeSessionID != "" || spec.ResumeSessionFile != "" {
					r.red("session", "the idle worker was launched to resume %q %q %q", spec.ResumeSession, spec.ResumeSessionID, spec.ResumeSessionFile)
				}
				r.freshN++
				r.session, r.file = "ses-fjt-fresh-1", "/sessions/fjt-fresh-1.jsonl"
				r.play(spec)
				r.quiet()
				if !held && !m.free() {
					if task, _, all := r.prompts(1); all != 0 {
						r.red("idle-task", "the new process was prompted %d times (its task %d times) while its issue holds no slot: %q", all, task, r.texts(1))
					}
				}
				for i := range r.blockers {
					if m.open[i] {
						r.do(fjtFA)
						m.apply(fjtFA)
					}
				}
				if m.full {
					r.do(fjtFF)
					m.apply(fjtFF)
				}
				if !testwait.Holds(30*time.Second, 300*time.Millisecond, func() bool {
					r.settle()
					r.clock.advance(time.Second)
					task, _, _ := r.prompts(1)
					return task > 0
				}) {
					r.red("idle-task", "the new process was not given its task: %q", r.texts(1))
				}
				r.quiet()
				if task, _, _ := r.prompts(1); task != 1 {
					r.red("idle-task", "the new process was given its task %d times: %q", task, r.texts(1))
				}
				for _, text := range r.texts(1) {
					if fjtOldWait(text) {
						r.red("fresh-heard", "%q", text)
					}
				}
				if r.launches() != 1 {
					r.red("idle-launch", "the idle worker was launched %d times, want once", r.launches())
				}
				r.t.Logf("FJT: GREEN idle %s %s: prompts %q", kind, door, r.texts(1))
			})
		}
	}
}

// Another claim holds the session that worker 1 records, and Envoy names that session as the holder of worker 1's role. A
// fresh retry is refused then, and changes nothing. Once the role is free, it works.
func TestFJTGuard(t *testing.T) {
	for _, kind := range []string{"GB", "GH", "KB", "KH"} {
		for _, stopped := range []bool{false, true} {
			for _, door := range []string{fjtRF, fjtCF} {
				name := kind + map[bool]string{true: ".stopped", false: ""}[stopped] + "." + door
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var free atomic.Bool
					var asked atomic.Int64
					r := newFJTRig(t, fjtKinds[kind], "guard."+name, func(r *fjtRig) {
						w := r.workers[0]
						holder := r.token(r.issue(3), claim.RoleImplementer)
						holders, err := r.st.HoldSessions(r.ctx, r.project, holder, supervise.RecordedHolds(w.Session, w.SessionFile))
						if err != nil || len(holders) == 0 || holders[0] != holder {
							t.Fatalf("UNKNOWN: hold the session for another claim: %v, %v", holders, err)
						}
						server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
							if in.Method != http.MethodGet || in.URL.Path != "/v1/roles/"+string(w.Token) {
								r.envoy.serve(out, in)
								return
							}
							asked.Add(1)
							out.Header().Set("Content-Type", "application/json")
							if free.Load() {
								out.WriteHeader(http.StatusNotFound)
								_, _ = fmt.Fprintf(out, `{"error":"no session holds the role","reason":"unclaimed"}`)
								return
							}
							_, _ = fmt.Fprintf(out, `{"role":%q,"holder":%q,"holder_state":"live"}`, w.Token, w.Session)
						}))
						t.Cleanup(server.Close)
						r.cfg.EnvoyURL = server.URL
					})
					w := r.workers[0]
					if stopped {
						r.do(fjtS)
						r.model.apply(fjtS)
					}
					r.settle()
					before := r.claim(w.Token)
					if before.Session != w.Session || r.launches() != 0 {
						t.Fatalf("UNKNOWN: worker 1 records %q and was launched %d times before the retry", before.Session, r.launches())
					}
					starts := len(r.startRows(w.Issue, claim.RoleImplementer))
					waited := r.waitOf(0)
					status, note, body := r.retry(door)
					t.Logf("FJT: guard %s answered %d (%d lookups of the role): %q %.700s", name, status, asked.Load(), note, body)
					r.settle()
					after := r.claim(w.Token)
					if status < 400 || after.Session != before.Session || after.SessionFile != before.SessionFile || after.State != before.State ||
						after.StopHolds() != before.StopHolds() {
						r.red("guard", "the retry of a worker whose session another claim holds answered %d, and the claim is %s on %q (stop %t), before %s on %q (stop %t)", status,
							after.State, after.Session, after.StopHolds(), before.State, before.Session, before.StopHolds())
					}
					if now := len(r.startRows(w.Issue, claim.RoleImplementer)); now != starts || r.launches() != 0 {
						r.red("guard", "the refused retry left %d starts, before %d, and %d launches", now, starts, r.launches())
					}
					if now := r.waitOf(0); (now == nil) != (waited == nil) || now != nil && (now.EndedAt == nil) != (waited.EndedAt == nil) {
						r.red("guard", "the refused retry changed the wait to %+v", now)
					}
					if asked.Load() == 0 {
						r.red("guard", "UNKNOWN: the retry was refused, and nobody asked who holds the role: %s", body)
					}
					free.Store(true)
					r.step(door)
					r.closing()
					t.Logf("FJT: GREEN guard %s", name)
				})
			}
		}
	}
}

// Requests that meet each other.
func TestFJTTogether(t *testing.T) {
	at := func(r *fjtRig, acts ...func()) {
		var wg sync.WaitGroup
		for _, act := range acts {
			wg.Add(1)
			go func() { defer wg.Done(); act() }()
		}
		wg.Wait()
	}
	for _, kind := range []string{"B1", "F"} {
		for n := range 6 {
			t.Run(fmt.Sprintf("retries.%s.%d", kind, n), func(t *testing.T) {
				t.Parallel()
				r := newFJTRig(t, fjtKinds[kind], fmt.Sprintf("together.retries.%s.%d", kind, n), nil)
				r.step(fjtS)
				ask := func(e string) func() {
					return func() {
						status, note, _ := r.retry(e)
						t.Logf("FJT: %s beside others answered %d: %q", e, status, note)
					}
				}
				r.trail = append(r.trail, "(RF+RF+R+CF)")
				at(r, ask(fjtRF), ask(fjtRF), ask(fjtR), ask(fjtCF))
				for _, e := range []string{fjtRF, fjtR, fjtCF} {
					r.model.apply(e)
				}
				r.judge(false)
				r.rests("together")
				r.step(fjtZ)
				r.closing()
				t.Logf("FJT: GREEN together retries %s %d", kind, n)
			})
		}
	}
	for n := range 24 {
		kind, free := "B1", fjtFA
		if n%3 == 2 {
			kind, free = "F", fjtFF
		}
		door := []string{fjtRF, fjtCF}[n%2]
		t.Run(fmt.Sprintf("slot.%s.%s.%d", kind, door, n), func(t *testing.T) {
			t.Parallel()
			r := newFJTRig(t, fjtKinds[kind], fmt.Sprintf("together.slot.%s.%d", kind, n), nil)
			r.step(fjtS)
			r.trail = append(r.trail, fmt.Sprintf("(%s+%s)", door, free))
			at(r, func() {
				status, note, _ := r.retry(door)
				t.Logf("FJT: %s beside %s answered %d: %q", door, free, status, note)
			}, func() {
				time.Sleep(time.Duration(n*4) * time.Millisecond)
				r.do(free)
			})
			r.model.apply(door)
			r.model.apply(free)
			r.judge(false)
			r.rests("together")
			r.closing()
			t.Logf("FJT: GREEN together slot %s %s %d", kind, door, n)
		})
	}
}

// A stopped worker whose issue left the worker's step: what a retry in each way does without a slot.
func TestFJTOtherStep(t *testing.T) {
	for _, e := range []string{fjtR, fjtRF, fjtCF} {
		t.Run(e, func(t *testing.T) {
			t.Parallel()
			r := newFJTRig(t, fjtKinds["GB"], "otherstep."+e, nil)
			w := r.workers[0]
			if _, err := r.pool.Exec(r.ctx, `delete from slots where issue = $1`, w.Issue); err != nil {
				t.Fatal(err)
			}
			worker := r.token(w.Issue, claim.RoleArchitect)
			r.handle(worker, supervise.RequestStop{Claim: worker, By: supervise.AskedByOperator, Asked: true})
			r.eventually("the stop of the architect", func() bool { return r.claim(worker).State == supervise.StateQueued })
			r.workers[0].Token, r.workers[0].Role = worker, claim.RoleArchitect
			status, note, body := r.retry(e)
			held := testwait.Holds(4*time.Second, 200*time.Millisecond, func() bool { return len(r.rt.launchesOf(worker)) > 0 })
			t.Logf("FJT: OBSERVED the stopped architect of a blocked issue without a slot, %s: answered %d %q, launched: %t, slot %t; %.300s", e, status, note, held,
				r.slot(w.Issue), body)
		})
	}
}

// A stopped implementer whose issue stands in testing, blocked and without a slot: a retry in each way, for the record.
func TestFJTLeftStep(t *testing.T) {
	for _, e := range []string{fjtR, fjtRF, fjtCF} {
		t.Run(e, func(t *testing.T) {
			t.Parallel()
			r := &fjtRig{pauseDaemonRig: newPauseDaemonRig(t, nil), model: newFJTModel(fjtKinds["B1"]), name: "leftstep." + e, factSeq: 100}
			seen := func(context.Context) error { r.seesLaunch(); return nil }
			r.rt.OnSpawn, r.rt.OnResume = seen, seen
			key := r.issue(1)
			r.blockers = []string{r.issue(8)}
			worker := r.stopped(key, claim.RoleImplementer)
			r.workers = []supervise.Claim{worker}
			r.seed(r.root(key, phase.Testing), worker, r.running(key, claim.RoleArchitect, supervise.StateIdle), r.running(key, claim.RoleTester, supervise.StateIdle))
			r.blockedBy(key)
			if _, err := r.pool.Exec(r.ctx, `delete from slots where issue = $1`, key); err != nil {
				t.Fatal(err)
			}
			r.boot()
			before := r.slot(key)
			status, note, body := r.retry(e)
			launched := testwait.Holds(4*time.Second, 200*time.Millisecond, func() bool { return r.launches() > 0 })
			t.Logf("FJT: OBSERVED the stopped implementer of a blocked issue in testing, %s: slot before %t, answered %d %q, launched: %t, slots at launch %v; %.300s", e,
				before, status, note, launched, r.slotsAtLaunch(0), body)
		})
	}
}
