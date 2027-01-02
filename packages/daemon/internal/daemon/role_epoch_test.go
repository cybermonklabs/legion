package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type watchedRecords struct {
	events []workerevent.Event
	logs   *syncBuffer
}

func watched(r *servedRow) *watchedRecords {
	seen := &watchedRecords{logs: &syncBuffer{}}
	r.runner.log = slog.New(slog.NewJSONHandler(seen.logs, nil))
	r.runner.queueWorkerEvent = func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		seen.events = append(seen.events, event)
		return nil
	}
	return seen
}

func runningControllerHeldElsewhere(t *testing.T) (*store.Pool, *supervisor, *fake.Runtime, supervise.Claim) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	token, taker := claim.ControllerToken("legion"), mustClaimToken(t, "LEGION-1", claim.RoleTester)
	held := supervise.Claim{Token: token, Project: "legion", Role: claim.RoleController, State: supervise.StateIdle, Generation: 1,
		Session: "ses-controller", SessionFile: controllerSessionFile,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "31999:999999", Tmux: &runtime.TmuxLocator{Window: "@99", Pane: "%99"}}}
	if holders, err := st.HoldSessions(t.Context(), "legion", taker, supervise.RecordedHolds(held.Session, held.SessionFile)); err != nil || holders[0] != taker {
		t.Fatalf("UNKNOWN: hold the controller's session for another claim: %v %v", holders, err)
	}
	return pool, sup, rt, held
}

func startHeldController(t *testing.T, sup *supervisor, held supervise.Claim) {
	t.Helper()
	sup.deps.Conns.(*fake.Conns).Register(held.Token, fake.NewConn())
	if _, _, err := createPinnedForTest(t, sup, t.Context(), held); err != nil {
		t.Fatalf("create the controller's claim: %v", err)
	}
}

type epochsInTurn struct {
	notify.Roles
	epochs []uint64
	asked  int
}

func (e *epochsInTurn) RoleHolder(context.Context, string) (notify.Holder, error) {
	epoch := e.epochs[min(e.asked, len(e.epochs)-1)]
	e.asked++
	return notify.Holder{Session: "ses_other", State: notify.StateLive, Epoch: epoch, Side: notify.RoleService}, nil
}

func aFreshSessionAnsweredLowerTheSecondTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		epochs  []uint64
		cleared bool
	}{
		{"7 and then 6", []uint64{7, 6}, false},
		{"control: 7 twice", []uint64{7, 7}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, sup, rt, held := runningControllerHeldElsewhere(t)
			seenEpoch(t, &outbox{pool: pool}, string(held.Token), 5)
			service := &epochsInTurn{epochs: tc.epochs}
			sup.deps.RoleHolder = epochKeeper{Roles: service, pool: pool, log: quietLogger()}.RoleHolder
			startHeldController(t, sup, held)
			m, _ := sup.Machine(held.Token)
			err := m.Handle(t.Context(), supervise.RequestFreshSession{Claim: held.Token, By: supervise.AskedByOperator})
			testwait.Returns(t, "the controller's decisions in flight to end", m.Wait)
			if service.asked < 2 {
				t.Fatalf("UNKNOWN: the fresh session asked %d times who holds the role, want two questions, or this case tests nothing", service.asked)
			}
			var superseded *supervise.SupersededError
			if refused := errors.As(err, &superseded) && superseded.Epoch == 6 && superseded.Highest == 7; refused == tc.cleared {
				t.Fatalf("the fresh session = %v, want it refused as superseded with 6 and 7: %t", err, !tc.cleared)
			}
			if c := controllerOf(t, sup); (c.Session == held.Session) == tc.cleared || len(rt.CallsOf("Spawn")) != map[bool]int{true: 1}[tc.cleared] {
				t.Fatalf("the controller is on %q after %d spawns, want its session cleared and a new agent: %t", c.Session, len(rt.CallsOf("Spawn")), tc.cleared)
			}
		})
	}
}

func anOwedRecordAfterAHigherEpoch(t *testing.T) {
	t.Parallel()
	for _, sender := range []struct{ name, later string }{
		{"a merge-conflict notice", "ses_other"},
	} {
		for _, question := range []uint64{7, 6} {
			t.Run(map[uint64]string{7: "", 6: "control, at the same epoch: "}[question]+sender.name, func(t *testing.T) {
				t.Parallel()
				r := rowNamed(t, sender.name).served(t, serviceSilent)
				r.service.Answers(rolestandin.Delivers(r.target, 6))
				r.service.Holds(r.role, r.target, notify.StateLive, 6)
				r.runner.queueWorkerEvent = func(context.Context, pgx.Tx, workerevent.Event) error {
					return errors.New("the store did not take the record")
				}
				r.run(t, 0)
				if sends := len(r.service.Sends()); sends != 1 || !r.waits(t) {
					t.Fatalf("UNKNOWN: %d sends, and the row is there: %t; want one taken send whose record and finish failed", sends, r.waits(t))
				}
				holder := sender.later
				if holder == "" {
					holder = r.target
				}
				r.service.Holds(r.role, holder, notify.StateLive, question)
				seen := watched(r)
				r.run(t, outboxLease+time.Second)
				if sends := len(r.service.Sends()); sends != 1 {
					t.Fatalf("the taken send went out %d times, want once", sends)
				}
				var sessions []string
				for _, event := range seen.events {
					sessions = append(sessions, event.Session)
				}
				want := map[uint64][]string{6: {r.target}}[question]
				if lines := loggedLines(t, seen.logs.String(), "superseded"); !slices.Equal(sessions, want) || (len(lines) == 0) != (question == 6) {
					t.Fatalf("after a question at epoch %d the record at 6 names %v with the superseded lines %v, want %v and a line only at 7", question, sessions, lines, want)
				}
				if got := epochOf(t, r.runner, claim.Token(r.role)); got != question {
					t.Fatalf("the highest epoch of the role is %d, want %d", got, question)
				}
			})
		}
	}
}

func anAnswerRepeatedAfterARefusalNamedALaterHolder(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]uint64{"a later holder": 7, "control: the same epoch": 6} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			taken := rolestandin.Delivers("ses_former", 6)
			taken.Unheard = true
			r := rowNamed(t, "an architect's notice").served(t, taken)
			seenEpoch(t, r.runner, r.role, 5)
			r.run(t, 0)
			if got := epochOf(t, r.runner, claim.Token(r.role)); !r.waits(t) || got != 5 {
				t.Fatalf("UNKNOWN: the notice waits: %t, and the highest epoch is %d; want it taken with its answer lost, and 5", r.waits(t), got)
			}
			lapsed := rolestandin.Lapsed("ses_silent", native.HolderUnresponsive)
			lapsed.Answer.Holder.HolderEpoch = refused
			r.service.Answers(lapsed)
			if _, err := r.runner.notices.Publish(t.Context(), r.topic, "another notice", "another notice", "another notice"); !errors.Is(err, notify.ErrHolderUnresponsive) {
				t.Fatalf("UNKNOWN: another notice = %v, want it refused for an unresponsive holder", err)
			}
			seen := watched(r)
			r.run(t, 10*time.Minute)
			keys := r.service.Keys()
			if len(keys) != 3 || keys[0] != keys[2] || r.waits(t) {
				t.Fatalf("the sends have the keys %v, and the notice waits: %t; want it sent again under its own key and finished", keys, r.waits(t))
			}
			var sessions []string
			for _, event := range seen.events {
				sessions = append(sessions, event.Session)
			}
			want := map[uint64][]string{6: {"ses_former"}}[refused]
			if lines := loggedLines(t, seen.logs.String(), "superseded"); !slices.Equal(sessions, want) || (len(lines) == 0) != (refused == 6) {
				t.Fatalf("after a refusal at epoch %d the repeated answer at 6 is recorded for %v with the superseded lines %v, want %v and a line only at 7", refused, sessions, lines, want)
			}
		})
	}
}

func anEpochThatIsNotKept(t *testing.T) {
	t.Parallel()
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	r := rowNamed(t, "a controller's notice").served(t, rolestandin.Delivers("ses_controller", 7))
	r.service.Holds(r.role, r.target, notify.StateLive, 7)
=======
	r := rowNamed(t, "a merge-conflict notice").served(t, serviceSilent)
	r.service.answers(serviceDelivers(r.target, 7))
	r.service.holds(r.role, r.target, 7)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	closed, logs := isolatedOutboxPool(t), &syncBuffer{}
	closed.Close()
	r.runner.notices = epochKeeper{Roles: r.service.Client(), pool: closed, log: slog.New(slog.NewJSONHandler(logs, nil))}
	seen := watched(r)
	r.run(t, 0)
	if sends := len(r.service.Sends()); sends != 1 || r.waits(t) || len(seen.events) != 1 {
		t.Fatalf("%d sends, %d records, and the row waits: %t; want one send, its record and the row finished, though its epoch was not kept", sends, len(seen.events), r.waits(t))
	}
	lines := loggedLines(t, logs.String(), epochNotKeptLine)
	if len(lines) != 2 || lines[0]["role"] != r.role || lines[0]["epoch"] != float64(7) {
		t.Fatalf("the log has %v, want one line for the question and one for the send, with the role %s and epoch 7", lines, r.role)
	}
	if got := epochOf(t, r.runner, claim.Token(r.role)); got != 7 {
		t.Fatalf("the highest epoch of the role is %d, want 7 from the record's own commit", got)
	}
}

func theStartKeepsEachEpoch(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), isolatedOutboxPool(t).Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	cfg := config.Config{Project: "T" + randomSuffix(t)[:9], StateDir: shortTempDir(t), Runtime: config.Runtime{Name: "tmux"}, WorkerRPCTimeout: 5 * time.Second}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	service := rolestandin.New(t, "legion", rolestandin.Delivers("ses_live", 9))
	s, err := openSupervision(t.Context(), cfg, quietLogger(), plan{project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket),
		newRuntime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, release: &projectRelease{}, roleService: service.Client()},
		st, nil, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("open the supervision: %v", err)
	}
	t.Cleanup(s.stop)
	w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), projectID: string(project), dispatchProject: cfg.Project, stateDir: cfg.StateDir, log: quietLogger()}
	w.attach(s)
	asked := plan{project: "legion", roleService: service.Client()}
	for asker, ask := range map[string]func(role string) error{
		"the clear of a session": func(role string) error { _, err := s.supervisor.deps.RoleHolder(t.Context(), role); return err },
		"the outbox's question":  func(role string) error { _, err := w.outbox.notices.RoleHolder(t.Context(), role); return err },
		"the outbox's send": func(role string) error {
			_, err := w.outbox.notices.Publish(t.Context(), notify.RoleTopicPrefix+role, "words", "words", "send")
			return err
		},
		"the outbox's kept send": func(role string) error {
			_, err := w.outbox.notices.PublishKept(t.Context(), notify.RoleTopicPrefix+role, "words", "words", "kept send")
			return err
		},
		"the controller's check": func(string) error {
			if got := controllerProber(cfg, asked, st.Pool(), quietLogger()).Probe(t.Context(), "ses_live"); got != controller.Live {
				return fmt.Errorf("the controller is %s", got)
			}
			return nil
		},
		"the start's question": func(string) error {
			return asked.askRoleService(t.Context(), "", st.Pool(), quietLogger())
		},
	} {
		role := claim.ControllerToken("legion")
		seenEpoch(t, w.outbox, string(role), 5)
		service.Holds(string(role), "ses_live", notify.StateLive, 9)
		if err := ask(string(role)); err != nil {
			t.Fatalf("%s: %v", asker, err)
		}
		if got := epochOf(t, w.outbox, role); got != 9 {
			t.Fatalf("after the answer to %s the highest epoch of the role is %d, want 9", asker, got)
		}
	}
}
