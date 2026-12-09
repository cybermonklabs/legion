package daemon

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelReadsAgreeWithTheCode replays the follow and retirement windows

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestPullRequestFoldModelReadsAgreeWithTheCode(t *testing.T) {
	t.Parallel()
	t.Run("same_second_follow_window", func(t *testing.T) {
		q := modelreplay.Quint(t)
		traces := q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: "fold_replay_follow", Seed: "0x626604", Traces: 1, Samples: 1, Steps: 4})
		pool := isolatedOutboxPool(t)
		seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
		_, listed := capturePhase(t, pool)
		at := captureHeadUpdated.Add(time.Second)
		reached, release := make(chan struct{}), make(chan struct{})
		pushCommitted, allowSync := make(chan struct{}), make(chan struct{})
		var once sync.Once
		api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
			switch strings.ToLower(r.URL.Path) {
			case "/repos/acme/widgets/pulls/86":
				fmt.Fprintf(w, `{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"h2"},"updated_at":%q,"mergeable":true,"mergeable_state":"clean"}`, at.Format(time.RFC3339))
			case "/repos/acme/widgets/activity":
				once.Do(func() { close(reached) })
				select {
				case <-release:
				case <-r.Context().Done():
				}
				fmt.Fprintf(w, "[%s]", activityEntry("legion/CAPTURE-1", "push", listed.HeadSHA, "h2", "a", at))
			default:
				http.NotFound(w, r)
			}
		}})
		w := readRuntime(pool, api.URL, quietLogger())
		w.handlers = append(w.handlers, foldFollowCommit{committed: pushCommitted, proceed: allowSync})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finished := make(chan error, 1)
		var afterWebhook *record.PullRequest
		started := false
		for _, trace := range traces {
			modelreplay.Replay(t, trace, func(st modelreplay.State) error {
				s := foldDaemonVar(st.Vars, "s").(modelreplay.Record)
				f := s["f"].(modelreplay.Record)
				e := foldDaemonVar(st.Vars, "last").(modelreplay.Record)
				switch e["k"] {
				case "follow-begin":
					github, pull, err := w.readPullRequest(ctx, *listed)
					if err != nil {
						return err
					}
					started = true
					go func() { _, err := w.followHead(ctx, github, *listed, pull); finished <- err }()
					select {
					case <-reached:
					case err := <-finished:
						started = false
						return fmt.Errorf("follow returned before the activity window: %v", err)
					case <-ctx.Done():
						return ctx.Err()
					}
				case "sync":
					// This webhook and the stale GitHub read have the very same whole-second updated_at.
					_, err := intake.ApplyFact(ctx, pool, "github", "model-webhook", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: "h3", Before: "h2", Sender: "a", UpdatedAt: at}, w.handlers...)
					if err != nil {
						return err
					}
					_, afterWebhook = capturePhase(t, pool)
				case "follow-push":
					close(release)
					select {
					case <-pushCommitted:
					case err := <-finished:
						started = false
						return fmt.Errorf("follow returned before its rebuilt push committed: %v", err)
					case <-ctx.Done():
						return ctx.Err()
					}
				case "follow-sync":
					close(allowSync)
					select {
					case err := <-finished:
						if err != nil {
							return err
						}
					case <-ctx.Done():
						return ctx.Err()
					}
					started = false
				}
				_, got := capturePhase(t, pool)
				wantHead := f["pr"].(modelreplay.Record)["head"].(string)
				if wantHead == "h1" {
					wantHead = listed.HeadSHA
				}
				if got.HeadSHA != wantHead {
					return fmt.Errorf("head Go=%q model=%q (same-second read-to-apply window)", got.HeadSHA, wantHead)
				}
				// This compares the entire stored record, including rebuilt pushes, move/run histories, all
				// fence fields and merge evidence: the stale follow is entitled to write none of it.
				if afterWebhook != nil && (e["k"] == "follow-push" || e["k"] == "follow-sync") && !reflect.DeepEqual(got, afterWebhook) {
					return fmt.Errorf("the stale follow changed the whole pull request after the webhook: before=%+v after=%+v", afterWebhook, got)
				}
				return nil
			})
		}
		if started {
			cancel()
			select {
			case <-finished:
			case <-time.After(time.Second):
			}
		}
	})
	for _, tc := range []struct {
		name, module string
		steps        int
	}{{"live_member", "fold_replay_retire", 5}, {"release_after_commit", "fold_replay_retire_order", 2}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			st, err := store.Open(t.Context(), pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			rt := &foldReleaseObserver{Runtime: fake.NewRuntime(), store: st}
			sup := newSupervisor(t.Context(), nil, "legion", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0)}
			records := record.NewStore()
			sup.deps.TreeClosable = (&workflowRuntime{pool: pool, records: records}).treeClosable
			t.Cleanup(sup.stop)
			token, err := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			machine, _, err := sup.Create(t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatal(err)
			}
			q := modelreplay.Quint(t)
			for _, trace := range q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: tc.module, Seed: "0x626604", Traces: 1, Samples: 1, Steps: tc.steps}) {
				modelreplay.Replay(t, trace, func(state modelreplay.State) error {
					s := foldDaemonVar(state.Vars, "s").(modelreplay.Record)
					a := s["a"].(modelreplay.Record)
					event := foldDaemonVar(state.Vars, "last").(modelreplay.Record)
					switch event["k"] {
					case "admit-member":
						// A fixture input writes an already-admitted member through the real record store. The
						// root has no issue record, the precise case treeClosable must not mistake for no members.
						putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Project: "LEGION", Tree: "LEGION-208", Title: "live member", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"})
					case "member-ends":
						if _, err := pool.Exec(t.Context(), "delete from issues where key = $1", "LEGION-209"); err != nil {
							return err
						}
					case "close":
						err := machine.Handle(t.Context(), supervise.RequestOperatorClose{Claim: token})
						if a["wLive"] == true && err == nil {
							return fmt.Errorf("the operator close admitted a tree with a live recorded member")
						}
						if a["wLive"] == false && err != nil {
							return err
						}
					}
					got, found, err := st.ReadClaim(t.Context(), token)
					if err != nil || !found {
						return fmt.Errorf("read durable claim: found=%v error=%v", found, err)
					}
					if (got.State == supervise.StateRetired) != a["retired"].(bool) {
						return fmt.Errorf("durable claim state Go=%s model.retired=%v", got.State, a["retired"])
					}
					for _, atRelease := range rt.observed {
						if atRelease != supervise.StateRetired {
							return fmt.Errorf("runtime Release observed durable claim %s, want retired before release", atRelease)
						}
					}
					return nil
				})
			}
		})
	}
}

type foldReleaseObserver struct {
	runtime.Runtime
	store    *store.Store
	observed []supervise.ClaimState
}

func (r *foldReleaseObserver) Release(ctx context.Context, k runtime.Known) error {
	c, found, err := r.store.ReadClaim(ctx, k.Claim)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("release has no durable claim")
	}
	r.observed = append(r.observed, c.State)
	return r.Runtime.Release(ctx, k)
}

// The observer changes no fact or record. It pauses only after the real push transaction has
// committed, so the replay can compare that state before followHead applies the synchronize.
type foldFollowCommit struct {
	committed chan struct{}
	proceed   chan struct{}
}

func (o foldFollowCommit) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.Push); ok {
		store.OnCommit(ctx, func() {
			close(o.committed)
			select {
			case <-o.proceed:
			case <-ctx.Done():
			}
		})
	}
	return intake.Result{}, nil
}

func foldDaemonVar(values modelreplay.Record, name string) modelreplay.Value {
	var found modelreplay.Value
	n := 0
	for k, v := range values {
		if k == name || strings.HasSuffix(k, "::"+name) {
			found = v
			n++
		}
	}
	if n != 1 {
		panic(fmt.Sprintf("expected one %s, found %d", name, n))
	}
	return found
}
