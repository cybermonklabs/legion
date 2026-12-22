package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOwnerStepNoticeWaitsForACompatibleSignOffPlugin(t *testing.T) {
	t.Parallel()
	current := api.DaemonAPIVersion()
	floor, registered := api.ContractNumber(20261222042641)
	if !registered {
		floor = current
	}
	proof := newLiveProofOn(t, workflowNATS(t))
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := seededOwnerStepsRig(t, proof, dispatch, 2, config.Project{}, newStepRecordsGitHub(t))
	r.cfg.EnvoyURL = observeOwnerStepPublishRegistration(t, proof, floor)
	r.boot()

	for i, contract := range []int{floor, floor - 1} {
		older := contract < floor
		r.on(r.issues[i].key)
		owner := r.workerOfOnContract(r.key, claim.RoleArchitect, contract)
		r.notices.holds(string(owner.token), owner.session)
		original := r.d.claim(owner.token)
		if original.Locator == nil || original.Locator.Incarnation == "" || original.PluginContract != contract {
			t.Fatalf("%s's first registration = %+v, want a running process on contract %d", owner.token, original, contract)
		}
		originalBoot := owner.bootToken
		wantLaunches := []string{"Spawn"}
		checkLaunches := func() {
			t.Helper()
			if got := r.launchesOfRole(claim.RoleArchitect); !slices.Equal(got, wantLaunches) {
				t.Fatalf("%s's launches = %v, want %v", owner.token, got, wantLaunches)
			}
		}
		topic := notify.RoleTopicPrefix + string(owner.token)
		summary := noticeSummary(record.OwnerStepNotice, r.key)
		ownerSteps := func() []listenerPublish {
			var steps []listenerPublish
			for _, published := range r.notices.acceptedOn(topic) {
				if published.Message == summary {
					steps = append(steps, published)
				}
			}
			return steps
		}
		queuedNotice := func() (count int, key string) {
			t.Helper()
			var id int64
			var created time.Time
			if err := r.st.Pool().QueryRow(t.Context(), `select count(*), coalesce(min(id), 0), coalesce(min(created_at), now())
				from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step'`, r.key).Scan(&count, &id, &created); err != nil {
				t.Fatalf("read %s's owner-step outbox: %v", r.key, err)
			}
			return count, record.OutboxPublishKey(id, created)
		}

		r.givePlan("implementer", "tester", "acceptance:owner")
		r.openGate(phase.Implementing)
		r.runStep("implementer", answerPass, phase.Testing)
		owner.ownTurn()
		checkLaunches()
		if after := r.d.claim(owner.token); after.Generation != original.Generation || after.Locator == nil ||
			after.Locator.Incarnation != original.Locator.Incarnation || after.PluginContract != contract {
			t.Fatalf("unrelated work changed %s's process or contract: before %+v, after %+v", owner.token, original, after)
		}
		if notices := ownerSteps(); len(notices) != 0 {
			t.Fatalf("%s got %d owner-step notices before acceptance, want none", owner.token, len(notices))
		}

		var pendingKey string
		wantGeneration := original.Generation
		wantContract := contract
		if older {
			release := r.holdResumes(0)
			r.runStep("tester", answerPass, phase.Accepting)
			testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "an owner-step publish or a refresh of "+string(owner.token), func() bool {
				if notices := ownerSteps(); len(notices) != 0 {
					t.Fatalf("owner-step reached %s on contract %d before it registered a compatible plugin", owner.token, contract)
				}
				return len(r.launchesOfRole(claim.RoleArchitect)) > 1
			})
			wantLaunches = append(wantLaunches, "Resume")
			wantGeneration++
			wantContract = current
			checkLaunches()
			wantStoppedBeforeResumed(t, r.rt, *original.Locator)
			n, key := queuedNotice()
			if n != 1 {
				t.Fatalf("%s has %d owner-step outbox rows while its replacement is held, want one", r.key, n)
			}
			var minimum *int
			if err := r.st.Pool().QueryRow(t.Context(), `select (payload->>'minPluginContract')::int
				from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step'`, r.key).Scan(&minimum); err != nil ||
				minimum == nil || *minimum != floor {
				t.Fatalf("the queued acceptance's plugin floor = %v (%v), want %d", minimum, err, floor)
			}
			pendingKey = key
			release()
			owner.relaunched()
		} else {
			r.runStep("tester", answerPass, phase.Accepting)
		}

		var told []listenerPublish
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the owner-step publish to "+string(owner.token), func() bool {
			checkLaunches()
			told = ownerSteps()
			return len(told) != 0
		})
		if len(told) != 1 || pendingKey != "" && told[0].DedupeKey != pendingKey {
			t.Fatalf("%s's owner-step publishes = %+v, want one from the queued notice (key %q if held)", owner.token, told, pendingKey)
		}
		wantStep := record.NoticeStep{Task: "a", Kind: "step", Place: 3, Starts: 1}
		var notice record.Notice
		if err := json.Unmarshal([]byte(told[0].Payload), &notice); err != nil || notice.OwnerStep == nil || *notice.OwnerStep != wantStep {
			t.Fatalf("%s's published acceptance = %s (%v), want the notice of run %+v", r.key, told[0].Payload, err, wantStep)
		}
		var receipt record.OwnerTold
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the owner-step outbox to finish for "+r.key, func() bool {
			var ended bool
			if err := r.st.Pool().QueryRow(t.Context(), `select owner_told_launch, owner_told_session, owner_notice_ended_at is not null
				from step_starts where issue = $1 and generation = 1 and task = 'a' and kind = 'step' and place = 3 and starts = 1`, r.key).
				Scan(&receipt.Launch, &receipt.Session, &ended); err != nil {
				t.Fatalf("read the owner-step receipt of %s: %v", r.key, err)
			}
			return ended
		})
		if receipt != (record.OwnerTold{Launch: wantGeneration, Session: original.Session}) {
			t.Fatalf("%s's owner-step receipt = %+v, want generation %d, session %s", r.key, receipt, wantGeneration, original.Session)
		}
		if after := r.d.claim(owner.token); after.Generation != wantGeneration || after.Session != original.Session || after.PluginContract != wantContract ||
			after.Locator == nil || after.Locator.Incarnation == "" ||
			(after.Locator.Incarnation != original.Locator.Incarnation) != older ||
			(owner.bootToken != originalBoot) != older {
			t.Fatalf("%s after the notice = %+v; want generation %d on contract %d, with a replacement only for the older registration", owner.token, after, wantGeneration, wantContract)
		}

		if older {
			if into := r.signOffAt(r.key, stepRecordsHead); into != phase.Merging {
				t.Fatalf("%s's sign-off at %s moved it to %s, want merging", r.key, stepRecordsHead, into)
			}
			var commit string
			if err := r.st.Pool().QueryRow(t.Context(), `select end_commit from step_starts
				where issue = $1 and generation = 1 and task = 'a' and kind = 'step' and place = 3 and starts = 1 and run = 'ended'`, r.key).
				Scan(&commit); err != nil || commit != stepRecordsHead {
				t.Fatalf("%s's acceptance run ended at %q (%v), want %s", r.key, commit, err, stepRecordsHead)
			}
		}
		checkLaunches()
		if n, _ := queuedNotice(); n != 0 || len(ownerSteps()) != 1 {
			t.Fatalf("%s's owner-step notices after delivery: %d queued, %d published; want zero queued and one published", owner.token, n, len(ownerSteps()))
		}
	}
}

func TestOwnerStepPluginFloorRetainsBothRequirements(t *testing.T) {
	t.Parallel()
	current := api.AcceptancePluginContract()
	for _, tc := range []struct {
		name          string
		stamped, want int
	}{
		{"legacy notice", 0, current},
		{"lower floor from another build", current - 1, current},
		{"higher stamped floor", current + 1, current + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ownerStepPluginFloor(record.Notice{MinPluginContract: tc.stamped}); got != tc.want {
				t.Fatalf("floor = %d, want %d (stamped %d, current %d)", got, tc.want, tc.stamped, current)
			}
		})
	}
}

func TestOwnerStepReplacesAnOlderEnvoyPluginEvenIfLegionIsCurrent(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{})
	r := seededOwnerStepsRig(t, proof, dispatch, 1, config.Project{}, newStepRecordsGitHub(t))
	pair := runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}
	r.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
		Plugins:         &config.PluginsConfig{PiLegion: pair.PiLegion, PiEnvoy: pair.PiEnvoy},
	}}
	r.tune = func(o *overrides) {
		o.clock = supervise.RealClock{}
		o.podLoadSettle = tasksRigLoadSettle
	}
	var installedLaunch atomic.Uint64
	var refused atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish-registered" {
			body, err := io.ReadAll(req.Body)
			var publish listenerPublish
			if err != nil || json.Unmarshal(body, &publish) != nil {
				t.Errorf("read bound publish: %s (%v)", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			if publish.ExpectedLaunch != installedLaunch.Load() {
				refused.Add(1)
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"code":"legion_launch_registration_required","error":"the Envoy plugin did not register its Legion launch"}`)
				return
			}
		}
		proof.notices.ServeHTTP(w, req)
	}))
	t.Cleanup(listener.Close)
	r.cfg.EnvoyURL = listener.URL
	r.boot()
	owner := r.workerOfOnContract(r.key, claim.RoleArchitect, api.DaemonAPIVersion())
	r.notices.holds(string(owner.token), owner.session)
	original := r.d.claim(owner.token)
	if launch := lastLaunch(t, r.rt, owner.token); launch.Plugins != nil {
		t.Fatalf("the original launch unexpectedly installed plugins: %+v", *launch.Plugins)
	}
	r.givePlan("implementer", "tester", "acceptance:owner")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Testing)
	owner.ownTurn()
	release := r.holdResumes(0)
	r.runStep("tester", answerPass, phase.Accepting)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "a replacement after Envoy refuses the unregistered launch", func() bool {
		return len(r.launchesOfRole(claim.RoleArchitect)) > 1
	})
	if refused.Load() == 0 {
		t.Fatal("an Envoy registration with no launch must cause the replacement of the current Legion plugin")
	}
	count := func(expected uint64) int {
		n := 0
		for _, publish := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(owner.token)) {
			if publish.Message == noticeSummary(record.OwnerStepNotice, r.key) {
				if publish.ExpectedLaunch != expected {
					t.Errorf("acceptance went to launch %d, want the compatible replacement %d", publish.ExpectedLaunch, expected)
				}
				n++
			}
		}
		return n
	}
	if got := count(original.Generation + 1); got != 0 {
		t.Fatalf("sent %d acceptances before the replacement registered", got)
	}
	resumed := lastLaunch(t, r.rt, owner.token)
	if resumed.Generation != original.Generation+1 || resumed.ResumeSessionFile != sessionFile(owner.session) {
		t.Fatalf("replacement launch %d resumes file %q, want launch %d resuming %q",
			resumed.Generation, resumed.ResumeSessionFile, original.Generation+1, sessionFile(owner.session))
	}
	if resumed.Plugins == nil || *resumed.Plugins != pair {
		t.Fatalf("replacement launch installs %+v, want the configured pair %+v", resumed.Plugins, pair)
	}
	// The stand-in represents the plugin the new process installed, not merely a newer launch.
	installedLaunch.Store(resumed.Generation)
	release()
	owner.relaunched()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the compatible replacement to get the acceptance", func() bool {
		return count(original.Generation+1) == 1
	})
	if got := r.launchesOfRole(claim.RoleArchitect); !slices.Equal(got, []string{"Spawn", "Resume"}) {
		t.Fatalf("launches = %v, want one restart", got)
	}
}

// The launch generation in the receipt does not say that the new process had registered when
// the daemon sent the notice. Read the registration at the listener, before it acknowledges.
func observeOwnerStepPublishRegistration(t *testing.T, proof liveProof, floor int) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && (req.URL.Path == "/v1/messages/publish" || req.URL.Path == "/v1/messages/publish-registered") {
			body, err := io.ReadAll(req.Body)
			var publish listenerPublish
			if err != nil || json.Unmarshal(body, &publish) != nil {
				t.Errorf("read the notice publish: body %q, read error %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			var notice record.Notice
			if token, role := strings.CutPrefix(publish.Topic, notify.RoleTopicPrefix); role &&
				json.Unmarshal([]byte(publish.Payload), &notice) == nil && notice.Kind == record.OwnerStepNotice {
				c, found, err := proof.st.ReadClaim(req.Context(), claim.Token(token))
				if err != nil || !found || c.PluginContract < floor || supervise.Unregistered(c.State) || c.Locator == nil ||
					publish.ExpectedHolder != c.Session || publish.ExpectedLaunch != c.Generation {
					t.Errorf("owner-step published to %s before a compatible registration: state %s, contract %d, need at least %d (claim found %t, read error %v)",
						token, c.State, c.PluginContract, floor, found, err)
				}
			}
		}
		proof.notices.ServeHTTP(w, req)
	}))
	t.Cleanup(listener.Close)
	return listener.URL
}
