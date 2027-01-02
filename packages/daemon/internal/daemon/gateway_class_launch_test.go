package daemon

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var errMarkRefused = errors.New("Kubernetes refused the launch's write of the gateway-class mark (403 Forbidden)")

type refusedLaunches struct {
	*timedMarks
	pool         *store.Pool
	uid          string
	mu           sync.Mutex
	refused      func(context.Context, runtime.GatewayClassTarget)
	launches     []runtime.GatewayClassTarget
	writeStarted chan struct{}
	allowWrites  chan struct{}
	startWrite   sync.Once
}

func (r *refusedLaunches) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return runtime.Locator{}, r.refuse(ctx, spec)
}

func (r *refusedLaunches) Resume(ctx context.Context, _ *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	return runtime.Locator{}, r.refuse(ctx, spec)
}

func (r *refusedLaunches) WriteGatewayClass(ctx context.Context, target runtime.GatewayClassTarget) (runtime.GatewayClassWrite, error) {
	r.startWrite.Do(func() { close(r.writeStarted) })
	select {
	case <-r.allowWrites:
		return r.timedMarks.WriteGatewayClass(ctx, target)
	case <-ctx.Done():
		return runtime.GatewayClassWrite{}, ctx.Err()
	}
}

func (r *refusedLaunches) refuse(ctx context.Context, spec runtime.SpawnSpec) error {
	target := runtime.GatewayClassTarget{Issue: spec.Issue, SandboxUID: r.uid}
	if spec.Role == claim.RoleController {
		target = runtime.GatewayClassTarget{Controller: true, SandboxUID: r.uid}
	}
	r.mu.Lock()
	r.launches = append(r.launches, target)
	launched := len(r.launches)
	refused := r.refused
	r.mu.Unlock()
	refused(ctx, target)
	if launched == 1 {
		select {
		case <-r.writeStarted:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	poll := time.NewTicker(lockPoll)
	defer poll.Stop()
	for {
		if triggers, _, err := launchTriggers(ctx, r.pool, target); err != nil {
			return err
		} else if triggers >= launched {
			return errMarkRefused
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func launchTriggers(ctx context.Context, pool *store.Pool, target runtime.GatewayClassTarget) (count int, earliest *time.Time, err error) {
	payload, err := json.Marshal(record.GatewayClass(target))
	if err != nil {
		return 0, nil, err
	}
	err = pool.QueryRow(ctx, `select count(*), min(next_at) from gateway_launch_triggers where payload = $1::jsonb`,
		string(payload)).Scan(&count, &earliest)
	return count, earliest, err
}

func (r *refusedLaunches) told() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.launches)
}

type launchMarkRig struct {
	*markBoot
	launches      *refusedLaunches
	releaseWrites func()
}

func newLaunchMarkRig(t *testing.T, uid string, controller bool) *launchMarkRig {
	t.Helper()
	boot := newMarkBoot(t)
	if controller {
		boot.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	}
	r := &launchMarkRig{markBoot: boot, launches: &refusedLaunches{
		timedMarks: boot.rt, pool: boot.st.Pool(), uid: uid, writeStarted: make(chan struct{}), allowWrites: make(chan struct{}),
	}}
	r.releaseWrites = sync.OnceFunc(func() { close(r.launches.allowWrites) })
	t.Cleanup(r.releaseWrites)
	if _, err := r.st.Pool().Exec(context.Background(), `
		create table gateway_launch_triggers (payload jsonb not null, next_at timestamptz not null);
		create function gateway_launch_triggers() returns trigger language plpgsql as $$
		begin
			if new.kind = 'gateway_class' then
				insert into gateway_launch_triggers (payload, next_at) values (new.payload, new.next_at);
			end if;
			return new;
		end $$;
		create trigger gateway_launch_triggers before insert on outbox for each row execute function gateway_launch_triggers();`); err != nil {
		t.Fatalf("record the gateway-class triggers' requested times: %v", err)
	}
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

func (r *launchMarkRig) spawnFailing(key string) claim.Token {
	r.t.Helper()
	r.board.place(key, "in_progress", "", false)
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims",
		api.SpawnRequest{Tree: key, Issue: key, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."}, true)
	if status != http.StatusInternalServerError || !strings.Contains(string(body), errMarkRefused.Error()) {
		r.t.Fatalf("spawn = %d %s, want the launch's failure on the refused mark", status, body)
	}
	r.awaitFailed(token)
	return token
}

func (r *launchMarkRig) awaitFailed(token claim.Token) {
	r.t.Helper()
	testwait.Eventually(r.t, string(token)+" to spend its launch budget", func() bool {
		for _, c := range r.d.claims() {
			if c.Token == token {
				return c.Budgets.LaunchFailures == r.cfg.LaunchFailureLimit
			}
		}
		return false
	})
	if told := r.launches.told(); told != r.cfg.LaunchFailureLimit {
		r.t.Fatalf("%d launches told of a mark, want one a try of the budget of %d", told, r.cfg.LaunchFailureLimit)
	}
	r.requireQueuedLaunchRows()
	r.releaseWrites()
}

// awaitHeld waits for the daemon's controller to spend its launch budget on refused marks. The controller never ends
// on a failure budget, so its launch is held where another claim's fails (supervise's holdPastBudget): it is starting
// with its launch failures, and the hold is logged at ERROR.
func (r *launchMarkRig) awaitHeld(token claim.Token) {
	r.t.Helper()
	const held = "supervise: the controller's failure budget ran out; the controller never ends on a failure budget, so its launch is held"
	testwait.Eventually(r.t, string(token)+" held at its launch budget", func() bool {
		return slices.ContainsFunc(loggedMessages(r.t, r.logs.String(), held), func(line map[string]any) bool {
			return line["claim"] == string(token) && line["level"] == "ERROR"
		})
	})
	i := slices.IndexFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == token })
	if i < 0 {
		r.t.Fatalf("%s is not among the daemon's claims once its launch is held", token)
	}
	if c := r.d.claims()[i]; c.State != string(api.ClaimStarting) || c.Budgets.LaunchFailures != r.cfg.LaunchFailureLimit {
		r.t.Fatalf("%s is %s with %d launch failures once its launch is held, want starting with %d", token, c.State,
			c.Budgets.LaunchFailures, r.cfg.LaunchFailureLimit)
	}
	if told := r.launches.told(); told != r.cfg.LaunchFailureLimit {
		r.t.Fatalf("%d launches told of a mark, want one a try of the budget of %d", told, r.cfg.LaunchFailureLimit)
	}
	r.requireQueuedLaunchRows()
	r.releaseWrites()
}

func (r *launchMarkRig) requireQueuedLaunchRows() {
	r.t.Helper()
	r.launches.mu.Lock()
	targets := r.launches.launches
	r.launches.mu.Unlock()
	want := runtime.GatewayClassTarget{Issue: targets[0].Issue, Controller: targets[0].Controller, SandboxUID: r.launches.uid}
	for i, target := range targets {
		if target != want {
			r.t.Fatalf("launch %d called back with %+v, want %+v", i+1, target, want)
		}
	}
	rows := gatewayRows(r.t, r.st.Pool())
	if len(rows) != 1 || runtime.GatewayClassTarget(rows[0].target) != want {
		r.t.Fatalf("the %d launch callbacks left %+v, want exactly one queued row of %+v", len(targets), rows, want)
	}
	triggers, earliest, err := launchTriggers(context.Background(), r.st.Pool(), want)
	if err != nil {
		r.t.Fatalf("read the launch triggers of %+v: %v", want, err)
	}
	if triggers != r.cfg.LaunchFailureLimit || !rows[0].nextAt.Equal(*earliest) {
		r.t.Fatalf("queued row %+v follows %d triggers, want %d triggers and the earliest next_at %s",
			rows[0], triggers, r.cfg.LaunchFailureLimit, earliest)
	}
}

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

func (r *launchMarkRig) awaitPaced(target runtime.GatewayClassTarget) {
	r.t.Helper()
	budget := r.cfg.LaunchFailureLimit
	testwait.Eventually(r.t, "follow-ups of the refused rows of "+target.Issue, func() bool {
		return len(r.writesTo(target)) >= 2*budget
	})
	testwait.Eventually(r.t, "the follow-ups' inserts committed for "+target.Issue, func() bool {
		return len(r.rowKeys(target)) >= 2*budget
	})
	writes := r.writesTo(target)
	if paced := writes[len(writes)-1].at.Sub(writes[0].at); paced < gatewayClassPace-time.Second {
		r.t.Fatalf("the follow-ups of %+v came %s after the first write, want at their five-second pace", target, paced)
	}
}

func (r *launchMarkRig) awaitSettled(target runtime.GatewayClassTarget) int {
	r.t.Helper()
	testwait.Eventually(r.t, "no gateway_class row left", func() bool { return len(gatewayRows(r.t, r.st.Pool())) == 0 })
	asked := len(r.writesTo(target))
	if testwait.Holds(liveSettle, testwait.Poll, func() bool { return len(r.writesTo(target)) != asked }) {
		r.t.Fatalf("%d writes of %+v after the rows ended, want none", len(r.writesTo(target))-asked, target)
	}
	return asked
}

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
				r.awaitHeld(claim.ControllerToken(r.project))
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
		if asked != 2 {
			t.Fatalf("%d writes of %+v, want the held run and its queued-again run, each finding no Sandbox", asked, target)
		}
		if keys := r.rowKeys(runtime.GatewayClassTarget{Issue: key}); len(keys) != 1 {
			t.Fatalf("%d rows of %s naming no uid, want one coalesced row and no follow-up", len(keys), key)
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
				if got := len(r.writesTo(pinned)); got != 1 {
					t.Fatalf("%d writes pinned to %s, want one coalesced follow-up of the unpinned runs", got, tc.found)
				}
				if keys := r.rowKeys(pinned); len(keys) != 1 {
					t.Fatalf("%d rows pinned to %s, want one coalesced follow-up of the unpinned runs", len(keys), tc.found)
				}
				r.d.state()
			})
		}
	})
}
