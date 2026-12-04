package daemon

// A launch whose write of the gateway-class mark Kubernetes refused, or whose answer was lost,
// tells the daemon of its target before its try fails (sandbox.Options.LaunchMarkRefused, D5 of
// dispatch://INFRA-7650), and the daemon queues the row that writes the mark at its own pace,
// whatever becomes of the launch and its budget (state table row 9a).

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// errMarkRefused is the failure of a launch whose write of the mark Kubernetes refused.
var errMarkRefused = errors.New("Kubernetes refused the launch's write of the gateway-class mark (403 Forbidden)")

// refusedLaunches is the fake runtime whose every launch fails as a Sandbox launch whose write of
// the mark was refused does: it tells the daemon's callback (overrides.launchMarkRefused) of its
// target first, the issue's key or the controller, naming uid where the launch read a Sandbox ("" for
// a create whose answer was lost), and then fails the try.
type refusedLaunches struct {
	*timedMarks
	uid      string
	mu       sync.Mutex
	refused  func(context.Context, runtime.GatewayClassTarget)
	launches []runtime.GatewayClassTarget
}

func (r *refusedLaunches) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return runtime.Locator{}, r.refuse(ctx, spec)
}

func (r *refusedLaunches) Resume(ctx context.Context, _ *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return runtime.Locator{}, r.refuse(ctx, spec)
}

func (r *refusedLaunches) refuse(ctx context.Context, spec runtime.SpawnSpec) error {
	target := runtime.GatewayClassTarget{Issue: spec.Issue, SandboxUID: r.uid}
	if spec.Role == claim.RoleController {
		target = runtime.GatewayClassTarget{Controller: true, SandboxUID: r.uid}
	}
	r.mu.Lock()
	r.launches = append(r.launches, target)
	refused := r.refused
	r.mu.Unlock()
	refused(ctx, target)
	return errMarkRefused
}

// told is how many launches told the callback of a mark.
func (r *refusedLaunches) told() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.launches)
}

// launchMarkRig is the booted daemon (markBoot) over refusedLaunches.
type launchMarkRig struct {
	*markBoot
	launches *refusedLaunches
}

// newLaunchMarkRig boots the daemon over a runtime whose launches name uid, launching the
// project's controller itself where controller is true.
func newLaunchMarkRig(t *testing.T, uid string, controller bool) *launchMarkRig {
	t.Helper()
	boot := newMarkBoot(t)
	if controller {
		boot.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	}
	r := &launchMarkRig{markBoot: boot, launches: &refusedLaunches{timedMarks: boot.rt, uid: uid}}
	r.o = fakeRuntime(r.launches, &built{})
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.githubAPI = admissionIssuesGitHub(t)
	r.o.outboxSweep = time.Hour
	r.o.launchMarkRefused = func(refused func(context.Context, runtime.GatewayClassTarget)) {
		r.launches.mu.Lock()
		defer r.launches.mu.Unlock()
		r.launches.refused = refused
	}
	return r
}

// spawnFailing has the operator spawn key's architect, whose launches fail until its budget is
// spent, and waits for its claim to fail. The spawn answers the launch's own failure (500), which
// names the refusal of the mark.
func (r *launchMarkRig) spawnFailing(key string) claim.Token {
	r.t.Helper()
	r.board.place(key, "in_progress", "", false)
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims",
		api.SpawnRequest{Tree: key, Issue: key, Role: claim.RoleArchitect, Prompt: "Reply ready and wait."}, true)
	if status != http.StatusInternalServerError || !strings.Contains(string(body), errMarkRefused.Error()) {
		r.t.Fatalf("spawn = %d %s, want the launch's failure on the refused mark", status, body)
	}
	r.awaitFailed(token)
	return token
}

// awaitFailed waits until token's claim failed: its launches spent its budget.
func (r *launchMarkRig) awaitFailed(token claim.Token) {
	r.t.Helper()
	testwait.Eventually(r.t, string(token)+" failed at its launch budget", func() bool {
		for _, c := range r.d.claims() {
			if c.Token == token {
				return c.State == "failed"
			}
		}
		return false
	})
	if told := r.launches.told(); told != r.cfg.LaunchFailureLimit {
		r.t.Fatalf("%d launches told of a mark, want one a try of the budget of %d", told, r.cfg.LaunchFailureLimit)
	}
}

// rowKeys is the key of every gateway_class row the daemon queued for target, by the uid it
// names, in the order they were queued (watchGatewayRows).
func (r *launchMarkRig) rowKeys(target runtime.GatewayClassTarget) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select issue from gateway_rows_seen
		where coalesce(payload->>'issue', '') = $1 and coalesce((payload->>'controller')::boolean, false) = $2
			and coalesce(payload->>'sandboxUid', '') = $3 order by at`, target.Issue, target.Controller, target.SandboxUID)
	if err != nil {
		r.t.Fatalf("read the rows of %+v: %v", target, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			r.t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

// writesTo is every write the fake was asked of target, by the uid it names.
func (r *launchMarkRig) writesTo(target runtime.GatewayClassTarget) []timedWrite {
	r.t.Helper()
	var to []timedWrite
	for _, write := range r.rt.writesOf(target.Issue, target.Controller) {
		if write.target == target {
			to = append(to, write)
		}
	}
	return to
}

// awaitPaced waits until the fake was asked writes of target past the budget's own rows, each
// row's follow-up gatewayClassPace after the refusal before it: the row and its follow-ups go on at
// their pace while the fake refuses.
func (r *launchMarkRig) awaitPaced(target runtime.GatewayClassTarget) {
	r.t.Helper()
	budget := r.cfg.LaunchFailureLimit
	testwait.Eventually(r.t, "follow-ups of the refused rows of "+target.Issue, func() bool {
		return len(r.writesTo(target)) >= 2*budget
	})
	writes := r.writesTo(target)
	if paced := writes[len(writes)-1].at.Sub(writes[0].at); paced < gatewayClassPace-time.Second {
		r.t.Fatalf("the follow-ups of %+v came %s after the first write, want at their five-second pace", target, paced)
	}
}

// awaitSettled waits until the outbox holds no gateway_class row and the fake has been asked no
// write for liveSettle, and answers how many writes of target it was asked.
func (r *launchMarkRig) awaitSettled(target runtime.GatewayClassTarget) int {
	r.t.Helper()
	testwait.Eventually(r.t, "no gateway_class row left", func() bool { return len(gatewayRows(r.t, r.st.Pool())) == 0 })
	asked := len(r.writesTo(target))
	time.Sleep(liveSettle)
	if again := len(r.writesTo(target)); again != asked {
		r.t.Fatalf("%d writes of %+v after the rows ended, want none", again-asked, target)
	}
	return asked
}

// For an issue's launch and for the controller's launch alike, the runtime's word of a mark the
// launch could not write queues a gateway_class row for the launch's target, keyed by the issue for
// an issue of the project and by the bare project key for the controller, naming the uid the launch
// gave: the claim's launches fail until its launch budget is spent and the claim fails, and the row
// and its follow-ups go on at their own pace while the runtime refuses, and write the mark once it
// accepts, with no event of a priority to move them. A Sandbox gone while the refusals go on ends
// the row with no follow-up. A create refused on the try's last attempt names no uid, and its row
// finds no Sandbox by the name and ends. A create whose answer was lost names no uid either, and
// its row pins the Sandbox it reads at its run and writes that one, the Sandbox made again under
// the name included, finding the mark it needs already there or writing it.
func TestAMarkTheLaunchCouldNotWriteStaysDue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		controller bool
	}{{name: "an issue's launch"}, {name: "the controller's launch", controller: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLaunchMarkRig(t, "uid-launched", tc.controller)
			key := r.cfg.Project + "-1"
			target, rowKey := runtime.GatewayClassTarget{Issue: key, SandboxUID: "uid-launched"}, key
			if tc.controller {
				target, rowKey = runtime.GatewayClassTarget{Controller: true, SandboxUID: "uid-launched"}, r.cfg.Project
			}
			r.rt.answerWrite(target, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: "uid-launched"})
			r.boot()
			if tc.controller {
				r.awaitFailed(claim.ControllerToken(r.project))
			} else {
				r.spawnFailing(key)
			}
			r.awaitPaced(target)
			keys := r.rowKeys(target)
			if len(keys) < 2*r.cfg.LaunchFailureLimit || slices.ContainsFunc(keys, func(k string) bool { return k != rowKey }) {
				t.Fatalf("the rows of %+v are keyed %v, want every one, the launches' and their follow-ups', keyed %s", target, keys, rowKey)
			}
			r.rt.answerWrite(target, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassWritten, SandboxUID: "uid-launched"})
			accepted := len(r.writesTo(target))
			r.awaitSettled(target)
			if len(r.writesTo(target)) <= accepted {
				t.Fatalf("no write of %+v once the runtime accepted, want the rows' next writes", target)
			}
			if rows := gatewayRows(t, r.st.Pool()); len(rows) != 0 {
				t.Fatalf("rows left once the runtime accepted: %+v", rows)
			}
		})
	}

	t.Run("the Sandbox gone while the refusals go on", func(t *testing.T) {
		t.Parallel()
		r := newLaunchMarkRig(t, "uid-launched", false)
		key := r.cfg.Project + "-1"
		target := runtime.GatewayClassTarget{Issue: key, SandboxUID: "uid-launched"}
		r.rt.answerWrite(target, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassRefused, SandboxUID: "uid-launched"})
		r.boot()
		r.spawnFailing(key)
		r.awaitPaced(target)
		r.rt.answerWrite(target, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone, SandboxUID: "uid-launched"})
		r.awaitSettled(target)
	})

	t.Run("a create refused on the try's last attempt names no uid", func(t *testing.T) {
		t.Parallel()
		r := newLaunchMarkRig(t, "", false)
		key := r.cfg.Project + "-1"
		target := runtime.GatewayClassTarget{Issue: key}
		r.rt.answerWrite(target, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassGone})
		r.boot()
		r.spawnFailing(key)
		asked := r.awaitSettled(target)
		if asked != r.cfg.LaunchFailureLimit {
			t.Fatalf("%d writes of %+v, want one for each try's row, each finding no Sandbox", asked, target)
		}
		if keys := r.rowKeys(runtime.GatewayClassTarget{Issue: key}); len(keys) != r.cfg.LaunchFailureLimit {
			t.Fatalf("%d rows of %s naming no uid, want one a try and no follow-up", len(keys), key)
		}
	})

	t.Run("a create whose answer was lost pins the Sandbox its row reads", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			found string
			wrote runtime.GatewayClassOutcome
		}{
			{name: "the Sandbox the create made", found: "uid-created", wrote: runtime.GatewayClassNothingToWrite},
			{name: "the Sandbox made again under the name", found: "uid-replacement", wrote: runtime.GatewayClassWritten},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newLaunchMarkRig(t, "", false)
				key := r.cfg.Project + "-1"
				unpinned, pinned := runtime.GatewayClassTarget{Issue: key}, runtime.GatewayClassTarget{Issue: key, SandboxUID: tc.found}
				r.rt.answerWrite(unpinned, runtime.GatewayClassWrite{Outcome: runtime.GatewayClassUnpinned, SandboxUID: tc.found})
				r.rt.answerWrite(pinned, runtime.GatewayClassWrite{Outcome: tc.wrote, SandboxUID: tc.found})
				r.boot()
				r.spawnFailing(key)
				r.awaitSettled(pinned)
				if got := len(r.writesTo(pinned)); got != r.cfg.LaunchFailureLimit {
					t.Fatalf("%d writes pinned to %s, want one for each try's row", got, tc.found)
				}
				if keys := r.rowKeys(pinned); len(keys) != r.cfg.LaunchFailureLimit {
					t.Fatalf("%d rows pinned to %s, want one for each row that named no uid", len(keys), tc.found)
				}
				if status, _ := r.d.request(http.MethodGet, "/legion/v1/state", nil, false); status != http.StatusOK {
					t.Fatalf("GET the state = %d after the rows ended", status)
				}
			})
		}
	})
}
