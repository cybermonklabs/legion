package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const contractShapesFixture = "contract-shapes.json"

const keyPathRule = "a key path is one key of a body, written as the dotted path from the body's root, " +
	"with a map's key and a list's index written as `*`: `issues.*.pullRequest.fixAttempts` is one path"

const valueDomainRule = "a value domain is held under the key path of a field answers.go's EnumeratedFields declares, " +
	"and holds the sorted values whose arrival is at or below that contract; " +
	"a field open at that contract holds no domain"

func frozenRecordsMissing() string {
	return fmt.Sprintf("%s is missing: it holds the frozen records of the numbered entries, which no flag writes, where %s, and %s",
		contractShapesFixture, keyPathRule, valueDomainRule)
}

type contractShape struct {
	Contract int                 `json:"contract"`
	Answer   AnswerID            `json:"answer"`
	NoBody   bool                `json:"noBody"`
	KeyPaths []string            `json:"keyPaths"`
	Domains  map[string][]string `json:"domains"`
}

type shapeKey struct {
	contract int
	answer   AnswerID
}

type answerShape struct {
	noBody bool
	paths  []string
	values map[string][]string
}

type answerFixture struct {
	roots  []reflect.Type
	bodies []any
}

func (f answerFixture) shape(t *testing.T) declaredShape {
	t.Helper()
	shape := declaredShape{paths: map[string]declaredField{}, maps: map[string]bool{}, opaque: map[string]bool{}}
	for _, root := range f.roots {
		walkDeclaredType(t, root, "", declaredField{}, shape, nil)
	}
	return shape
}

func (f answerFixture) marshalled(t *testing.T, id AnswerID) [][]byte {
	t.Helper()
	encoded := make([][]byte, 0, len(f.bodies))
	for _, body := range f.bodies {
		encodedBody, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal a body of the %s answer: %v", id, err)
		}
		encoded = append(encoded, encodedBody)
	}
	return encoded
}

type declaredShape struct {
	paths  map[string]declaredField
	maps   map[string]bool
	opaque map[string]bool
}

type declaredField struct {
	typ  string
	name string
}

func (f declaredField) String() string { return f.typ + "." + f.name }

const shapeSettingsFile = `project: SHAPES
postgres_dsn: postgres://legion:fixture-dsn-password@127.0.0.1:5432/legion
state_dir: /var/lib/legion
omp_invocation: /opt/legion/bin/omp
omp_launch_prefix: [/usr/bin/env, OMP_FIXTURE=1]
worker_stall_backstop_hours: {implementer: 6, tester: 8}
role_config_files:
  implementer: [/etc/legion/implementer-overlay.yml]
projects:
  SHAPES:
    memory:
      mode: random
      config_files: [/etc/legion/memory-overlay.yml]
      instructions: /etc/legion/memory-instructions.md
    experiments:
      plan-length:
        mode: on
        on_variant: short
        unit: issue
        roles: [planner, implementer]
        variants:
          - {name: short, weight: 2, config_files: [/etc/legion/short-plan.yml], instructions: /etc/legion/short-plan.md, plan: owner}
          - {name: long, plan: default}
github_apps:
  implement:
    app_id: "1001"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
    installations: {acme: "2002"}
  review:
    app_id: "1002"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
    installations: {acme: "2003"}
runtime:
  tmux:
    pane_env: {FIXTURE_PANE_FLAG: fixture-pane-value}
    pi_config_files: [/etc/legion/pane-overlay.yml]
    take_over: kubernetes
`

const sandboxSettingsBlock = `    sandbox:
      canary_issues: [LEGION-208]
      microvm:
        compute_class: example-microvm
        storage_class: example-microvm-disk
        metadata:
          workload_pool: example-project.svc.id.goog
          identity_provider: https://container.googleapis.com/v1/projects/example-project/locations/us-west1/clusters/example
`

func stateCarryingTheRestOfTheShape(t *testing.T) State {
	t.Helper()
	since := time.Date(2026, 9, 22, 7, 30, 0, 0, time.UTC)
	declinedAt := time.Date(2026, 9, 22, 8, 45, 0, 0, time.UTC)
	last := pauseViewOf(controllerPause(true))
	admittedAt := time.Date(2026, 9, 22, 7, 0, 0, 0, time.UTC)
	slotsReading := record.SlotsReading{InUse: 1, Cap: 1,
		Person:             record.StateCount{Count: 1, Oldest: &since},
		WaitOnlyForSlot:    record.StateCount{Count: 1, Oldest: &declinedAt},
		StartedWithoutSlot: record.StateCount{Count: 1, Oldest: &declinedAt},
		BelowFirstWaiting:  &record.BelowFirstWaiting{Count: 1, First: "SHAPES-2"},
	}
	slotsReading.Line = record.SlotsLine(slotsReading)
	return State{
		Daemon: DaemonInfo{
			Project:       "shapes",
			SchemaVersion: 1,
			Boots:         2,
			FirstBootAt:   time.Date(2026, 9, 18, 14, 3, 27, 0, time.UTC),
			StartedAt:     time.Date(2026, 9, 22, 9, 15, 2, 0, time.UTC),
		},
		Contract:  &ContractView{Daemon: DaemonAPIVersion(), Caller: DaemonAPIVersion()},
		Admission: Admission{Cap: 1, Active: []string{"SHAPES-1"}, Trees: []string{"SHAPES-1", "SHAPES-2"}, Slots: &slotsReading},
		Issues: map[string]Issue{
			"SHAPES-1": {
				Key:           "SHAPES-1",
				Rank:          "b",
				RootRank:      "b",
				Slot:          &SlotView{Index: 0, AdmittedAt: admittedAt, State: string(record.HolderPerson), Since: &since},
				Generation:    1,
				Phase:         phase.AwaitingPerson,
				Status:        "in_progress",
				Tree:          "SHAPES-1",
				Repo:          "acme/widgets",
				DefaultBranch: "main",
				Workers:       map[claim.Role]PhaseView{},
				WaitingOn: &WaitingOnView{
					Kind:        "gate",
					GateVersion: 4,
					ArtifactID:  "a1c93f7e-52d0-4c86-9b1f-0e7d3a5c8142",
					Since:       &since,
				},
			},
			"SHAPES-2": {
				Key:           "SHAPES-2",
				Rank:          "a",
				RootRank:      "a",
				Generation:    1,
				Phase:         phase.AwaitingPerson,
				Status:        "in_progress",
				Tree:          "SHAPES-2",
				Repo:          "acme/widgets",
				DefaultBranch: "main",
				Workers:       map[claim.Role]PhaseView{},
				WaitingOn: &WaitingOnView{
					Kind:       "ask",
					Ask:        "7f4b2e60-9c18-4a3d-8e52-6b0d1f93a7c4",
					Since:      &since,
					AnsweredAt: &declinedAt,
					AnsweredBy: record.AnsweredByDecline,
				},
			},
		},
		PendingStatusWrites: []PendingStatusWrite{{
			Issue:     "SHAPES-1",
			Payload:   json.RawMessage(`{"status":"in_progress"}`),
			Attempts:  2,
			NextAt:    time.Date(2026, 9, 22, 9, 20, 0, 0, time.UTC),
			LastError: "dispatch: 503 Service Unavailable",
		}},
		Repositories: RepositoriesView{
			Live: []LiveRepositoryView{{Repo: "acme/widgets", Apps: &AppInstallationsView{Implement: true, Review: true}, Cache: &CacheView{
				Repo: "acme/widgets", Sandbox: "legion-shapes-cache-acme-widgets-5f2a1b3c", State: "ready", Ready: true,
				Address:     "http://legion-shapes-cache-acme-widgets-5f2a1b3c.legion.svc:8418",
				HealthError: "read http://legion-shapes-cache-acme-widgets-5f2a1b3c.legion.svc:8418/healthz: context deadline exceeded",
			}}},
		},
		LastPause: &last,
		Settings: rolePromptFileSettings(t, t.TempDir(), shapeSettingsFile+
			"roles: {checker: {type: testing, prompt_file: checker.md, model: checker-model, github_app: review}}\nrole_types: [security]\n"),
	}
}

func stateCarryingEveryDeclaredValue(t *testing.T) State {
	t.Helper()
	at := time.Date(2026, 9, 22, 9, 30, 0, 0, time.UTC)
	phaseWords := []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.AwaitingChildren, phase.Planning,
		phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Accepting, phase.Retro, phase.Merging,
		"integrating", phase.Verifying, phase.Done, phase.Held}
	causeWords := []supervise.FailureCause{supervise.CauseLaunchRefused, supervise.CauseDied,
		supervise.CauseNeverRegistered, supervise.CauseStalePlugin, supervise.CausePromptRetiresExhausted,
		supervise.CauseProviderError, supervise.CauseCyberPolicy, supervise.CauseAssignedHeadMoved, supervise.CauseUnrecorded}
	updateWords := []UpdateState{UpdateStateNone, UpdateStateOpen, UpdateStateAsked, UpdateStateAnswered}
	claimStates := []string{"queued", "launch_uncertain", "launching", "shim_connected", "registered", "ready",
		"working", "idle", "suspended", "failed", "retired"}
	mergeWords := []record.MergeState{record.MergeStateClean, record.MergeStateUnstable, record.MergeStateHasHooks,
		record.MergeStateBlocked, record.MergeStateDirty, record.MergeStateBehind, record.MergeStateDraft,
		record.MergeStateUnknown}
	stepWords := []record.DesignStep{"decisions", record.DesignStepCriteria, record.DesignStepSpec}
	statusWords := []GatedStepStatus{GatedStepUnregistered, GatedStepWaiting, GatedStepApproved, GatedStepChangesRequested,
		GatedStepOpenOnBasis, GatedStepPendingOnBasis}
	partWords := []record.LinePart{record.PartReturned, record.PartStarting}
	kindWords := []record.LineKind{record.LineReturning, record.LineAnswered, record.LineQueuedRoot,
		record.LineFirstPhase, record.LineWaitingOnIssue}
	whyWords := []WhyState{WhyClaimStopped, WhyWaiting, WhyBlocked, WhyUnlisted}
	groupWords := []string{config.MemoryVariantMemory, config.MemoryVariantNone}
	modeWords := []config.ExperimentMode{config.ExperimentOff, config.ExperimentOn, config.ExperimentRandom}
	heldWords := []record.HeldReason{record.HeldTreeClosed, record.HeldTreeParked, record.HeldLabelOff,
		record.HeldAncestry, record.HeldRootAwaitingPerson, record.HeldAwaitingChildren, record.HeldDesignGate,
		record.HeldDispatchBlocker, record.HeldChildrenFirst, "accepted_ancestor", record.HeldChildrenBeforeRetro,
		record.HeldTaskStopped, record.HeldCloseWaits, record.HeldAtWork, record.HeldUnclassified}
	holdWords := []record.HoldReason{record.HoldEscalated, record.HoldTaskStopped, record.HoldForChildren, record.HoldPlanSinks}
	roleWords := []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester,
		claim.RoleReviewer, claim.RoleMerger}
	stallWords := []record.ArchitectStallArm{record.ArchitectTookNothing, record.ArchitectClaimUnreachable,
		record.ArchitectSlowBeforeGate}
	cacheWords := []string{"cloning", "failing", "ready", "refused", "starting"}
	reasonWords := []record.IntakeGiveUpReason{record.GiveUpBound, record.GiveUpDidNotEnd, record.GiveUpRetention,
		record.GiveUpUndecodable, record.GiveUpConsumerMovedPast, record.GiveUpGone}

	claimView := func(session string, update UpdateState, cause int, taskPhase phase.Phase) ClaimView {
		return ClaimView{
			Session:       session,
			State:         "failed",
			UpdateState:   update,
			LaunchProfile: "rebuilt",
			Failure: &ClaimFailureView{
				Cause:    causeWords[cause%len(causeWords)],
				Detail:   "launch failures ran out",
				At:       &at,
				Attempts: BudgetsView{LaunchFailures: 4, Deaths: 1, PromptFailures: 2, PromptRetires: 1},
			},
			PendingCause: causeWords[(cause+1)%len(causeWords)],
			PendingTask: &PendingTaskView{
				Phase: taskPhase, QueuedAt: at,
				SendFailures: 1, LastSendError: "post the prompt: dial tcp 10.42.0.17:13371: connect: connection refused",
			},
		}
	}
	notSlot := false
	issues := make(map[string]Issue, len(phaseWords))
	keys := make([]string, 0, len(phaseWords))
	wakes := make([]WakeWaiting, 0, len(roleWords))
	stops := make([]store.PauseStop, 0, len(roleWords))
	for i, heldFrom := range phaseWords {
		key := fmt.Sprintf("VALUES-%d", i+1)
		keys = append(keys, key)
		architect := claimView("ses_architect_"+key, updateWords[i%len(updateWords)], i, phaseWords[(i+1)%len(phaseWords)])
		agent := claimView("ses_claim_"+key, updateWords[i%len(updateWords)], i, heldFrom)
		agent.State = claimStates[i%len(claimStates)]
		step := GatedStepView{Step: stepWords[i%len(stepWords)], Status: statusWords[i%len(statusWords)]}
		if step.Status == GatedStepOpenOnBasis || step.Status == GatedStepPendingOnBasis {
			step.Basis = &GatedStepBasis{Issue: "VALUES-100", ArtifactID: "f3b8d1a6-5c27-4e90-8a14-6e9c2d7b0f58", Version: 2}
		}
		issues[key] = Issue{
			Key:           key,
			Generation:    1,
			Phase:         phase.Held,
			Status:        "in_progress",
			Tree:          key,
			Repo:          "acme/widgets",
			DefaultBranch: "main",
			HeldFrom:      string(heldFrom),
			HoldReason:    string(holdWords[i%len(holdWords)]),
			Architect:     &architect,
			Workers: map[claim.Role]PhaseView{
				claim.RoleImplementer: {Claim: claimView("ses_implementer_"+key, updateWords[(i+1)%len(updateWords)], i+3, heldFrom)},
			},
			Claims: map[claim.Token]IssueClaimView{
				claim.Token("legion-values-" + strconv.Itoa(i+1) + "-implementer"): {Role: claim.RoleImplementer, Claim: agent},
			},
			PullRequest: &PullRequestView{
				Repo: "acme/widgets", Number: 2000 + i, Head: "5b3d9e2c8f1a47d06b2e5c9f3a8d1e4b7c0f6a29", State: "open",
				MergeState: string(mergeWords[i%len(mergeWords)]),
			},
			MergeWait: &MergeWaitView{
				WaitsOn: "5b3d9e2c8f1a47d06b2e5c9f3a8d1e4b7c0f6a29", MergeState: string(mergeWords[i%len(mergeWords)]),
				StateReadAt: &at, HeadUpdatedAt: &at, CheckRuns: 2,
				ToldHead: "5b3d9e2c8f1a47d06b2e5c9f3a8d1e4b7c0f6a29", ToldState: string(mergeWords[i%len(mergeWords)]),
			},
			GatedSteps: []GatedStepView{step},
			WaitingLine: &WaitingLineView{
				Place: i + 1, Length: len(phaseWords),
				Part: partWords[i%len(partWords)].String(), Kind: kindWords[i%len(kindWords)].String(),
				PartPlace: 1, PartLength: 1, HoldsSlot: &notSlot,
				Reason: "It stands in the line so that the body carries this kind and this part.",
			},
			Why:             &WhyView{State: whyWords[i%len(whyWords)], Reason: "The body carries this state."},
			MemoryGroup:     groupWords[i%len(groupWords)],
			MemoryDrawMode:  string(modeWords[i%len(modeWords)]),
			ArchitectStalls: []record.ArchitectStallArm{stallWords[i%len(stallWords)]},
		}
		if i < len(roleWords) {
			wakes = append(wakes, WakeWaiting{Claim: claim.Token("legion-values-" + key), Issue: key, Role: roleWords[i],
				Kind: supervise.WakeLaunch, DueAt: at})
			stops = append(stops, store.PauseStop{ID: int64(40 + i), Pause: 7,
				Claim: claim.Token("legion-values-" + key + "-" + string(roleWords[i])), Issue: key, Role: roleWords[i], AskedAt: at})
		}
	}
	issues["VALUES-AWAITING"] = Issue{
		Key: "VALUES-AWAITING", Generation: 1, Phase: phase.AwaitingChildren, Status: "in_progress",
		Tree: "VALUES-AWAITING", Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
	}
	held := make([]HeldIssue, 0, len(heldWords))
	for i, reason := range heldWords {
		held = append(held, HeldIssue{Issue: keys[i%len(keys)], Reason: reason})
	}
	settings := apifixture.LoadSettings(t, settingsFixtureFile+sandboxSettingsBlock)
	settings.DispatchTokenBroker = true
	settings.BlockerMergeEndsWait = true
	both := AppInstallationsView{Implement: true, Review: true}
	live := make([]LiveRepositoryView, 0, len(cacheWords))
	for _, state := range cacheWords {
		repo := "acme/" + state
		live = append(live, LiveRepositoryView{Repo: repo, Apps: &both, Cache: &CacheView{
			Repo: repo, Sandbox: "legion-values-cache-acme-" + state, State: state,
		}})
	}
	const valuesConsumer = "legion-go-VALUES-dispatch"
	giveUps := IntakeGiveUpsView{Consumers: []IntakeGiveUpCountView{
		{Name: valuesConsumer, Open: len(reasonWords), NewestSeq: uint64(900 + len(reasonWords))}}}
	for i, reason := range reasonWords {
		seq := uint64(900 + len(reasonWords) - i)
		giveUps.Newest = append(giveUps.Newest, IntakeGiveUpView{ID: int64(seq), Consumer: valuesConsumer,
			Subject: fmt.Sprintf("notifications.dispatch.issue.VALUES-%d.issue.updated", i+1), StreamSeq: seq, StoredAt: at,
			Deliveries: 21, GaveUpAt: at, Reason: reason, LastError: "the handler failed"})
	}
	return State{
		Daemon: DaemonInfo{
			Project:       "values",
			SchemaVersion: 1,
			Boots:         1,
			FirstBootAt:   time.Date(2026, 9, 18, 14, 3, 27, 0, time.UTC),
			StartedAt:     time.Date(2026, 9, 22, 9, 15, 2, 0, time.UTC),
		},
		Admission:     Admission{Cap: 1, Waiting: keys, Trees: keys, Held: held},
		Issues:        issues,
		WakesWaiting:  wakes,
		Repositories:  RepositoriesView{Live: live},
		Settings:      SettingsOf(settings),
		Paused:        pausedViewOf(apifixture.Pause(false), stops, nil),
		IntakeGiveUps: giveUps,
	}
}

func stateFixtures(t *testing.T) []State {
	t.Helper()
	states := []State{populatedState(t), pausedState(t), operatorClaimState(t), stateCarryingTheRestOfTheShape(t), stateCarryingEveryDeclaredValue(t)}
	for _, rows := range entriesTestRows() {
		if rows.states != nil {
			states = append(states, rows.states(t)...)
		}
	}
	for i := range states {
		for key, issue := range states[i].Issues {
			if issue.Claims != nil {
				continue
			}
			claims := make(map[claim.Token]IssueClaimView)
			if issue.Architect != nil {
				claims[claim.Token(key+"-architect")] = IssueClaimView{Role: claim.RoleArchitect, Claim: *issue.Architect}
			}
			for role, worker := range issue.Workers {
				claims[claim.Token(key+"-"+string(role))] = IssueClaimView{Role: role, Claim: worker.Claim}
			}
			issue.Claims = claims
			states[i].Issues[key] = issue
		}
	}
	return states
}

var describedWatchedWorkflows = []WatchedWorkflow{
	{Owner: "acme", Repo: "widgets", Workflow: "nightly.yaml", Events: []string{"schedule", "workflow_dispatch"}},
}

func answerFixtures(t *testing.T) map[AnswerID]answerFixture {
	t.Helper()
	states := stateFixtures(t)
	bodies := make([]any, 0, len(states))
	issues := []any{}
	for _, state := range states {
		bodies = append(bodies, state)
		for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
			issues = append(issues, state.Issues[key])
		}
	}
	older, _ := withoutRepositoriesLive(states[0])
	bodies = append(bodies, older)
	released := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	standing, ended := pauseViewOf(controllerPause(false)), pauseViewOf(controllerPause(true))
	fixtures := map[AnswerID]answerFixture{
		AnswerState:       {roots: typesOf(State{}), bodies: bodies},
		AnswerIssueRecord: {roots: typesOf(Issue{}), bodies: issues},
		AnswerHealth:      {roots: typesOf(Health{}), bodies: []any{Health{Status: "ok", Project: "legion"}}},
		AnswerRegister: {roots: typesOf(claim.RegisterResponse{}), bodies: []any{claim.RegisterResponse{
			ClaimToken:   "legion-legion-legion-208-architect",
			Tree:         "LEGION-208",
			Issue:        "LEGION-208",
			Role:         claim.RoleArchitect,
			Generation:   3,
			Secret:       "U3VwZXJ2aXNlZEJ5TGVnaW9u",
			PromptAgents: []string{"deep-worker", "oracle", "plan-gap-analyst"},
			Replaces:     "ses_architect_before",
		}}},
		AnswerRegisterController: {roots: typesOf(ControllerRegisterResponse{}), bodies: []any{ControllerRegisterResponse{
			ClaimToken:       "legion-legion-controller",
			Role:             claim.RoleController,
			Generation:       2,
			Secret:           "Q29udHJvbGxlZEJ5TGVnaW9u",
			Replaces:         "ses_controller_before",
			WatchedWorkflows: describedWatchedWorkflows,
			RepositorySkills: goldenRepositorySkills,
		}}},
		AnswerNoContent: {},
		AnswerReleaseRecords: {roots: typesOf(ReleaseRecordsResponse{}), bodies: []any{releaseRecordsBody(store.PodReleaseRecords{
			Releases: []store.PodRelease{
				{ID: 101, Issue: "LEGION-208", Generation: 3, Roles: []string{"implementer", "tester"},
					At: released, BundleBytes: 4096},
				{ID: 102, Issue: "LEGION-209", Generation: 1, At: released.Add(15 * time.Minute)},
			},
			Resumes: []store.PodResume{
				{ID: 201, Release: 101, Issue: "LEGION-208", Role: "implementer", Kind: "delivery",
					At: released.Add(30 * time.Minute), PodReadyAt: released.Add(31 * time.Minute),
					FirstTurnAt: released.Add(32 * time.Minute)},
				{ID: 202, Issue: "LEGION-207", Role: "architect", Kind: "backstop",
					At: released.Add(45 * time.Minute), PodReadyAt: released.Add(46 * time.Minute), Stuck: true},
				{ID: 203, Issue: "LEGION-210", Role: "implementer", Kind: "pause",
					At: released.Add(50 * time.Minute), PodReadyAt: released.Add(80 * time.Minute),
					FirstTurnAt: released.Add(81 * time.Minute), Pause: 7},
			},
			Holds: []store.PodHold{
				{ID: 301, Issue: "LEGION-210", Reason: "background_work", Detail: "subagent,async-job",
					FirstAt: released.Add(time.Hour), At: released.Add(70 * time.Minute), Passes: 11},
				{ID: 302, Issue: "LEGION-211", Reason: "overtaken",
					FirstAt: released.Add(65 * time.Minute), At: released.Add(65 * time.Minute), Passes: 1},
			},
		})}},
		AnswerGrant: {roots: typesOf(GrantResponse{}), bodies: []any{GrantResponse{
			GrantID: "grant-for-one-command", ExpiresAt: "2026-09-23T12:01:00Z",
		}}},
		AnswerHandoffComplete: {roots: typesOf(HandoffCompleteResponse{}), bodies: []any{HandoffCompleteResponse{}}},
		AnswerEmptyObject: {
			roots: typesOf(EmptyResponse{}, IssueStatusResponse{}, GateRegisterResponse{},
				PhaseBackwardResponse{}, PhaseRetryResponse{}, SignOffResponse{}),
			bodies: []any{EmptyResponse{}},
		},
		AnswerFreshSession: {roots: typesOf(FreshSessionResponse{}), bodies: []any{FreshSessionResponse{
			PhaseNotRestarted: "the workflow refused the restart of implementing on LEGION-208",
		}}},
		AnswerCompact: {roots: typesOf(CompactResponse{}), bodies: []any{CompactResponse{
			Compacted: false, Reason: "Nothing to hand off (already compacted)",
		}}},
		AnswerTurnOutcome: {roots: typesOf(claim.TurnOutcomeResponse{}), bodies: []any{claim.TurnOutcomeResponse{
			RefusedRun: 3,
		}}},
		AnswerWaveRelease: {roots: typesOf(WaveReleaseResponse{}), bodies: []any{WaveReleaseResponse{
			Released: []string{"LEGION-209", "LEGION-211"},
			Started:  []string{"LEGION-209"},
			Held:     []HeldChild{{Issue: "LEGION-211", BlockedBy: []string{"LEGION-210"}}},
		}}},
		AnswerRefusal: {
			roots: typesOf(claim.Refusal{}, Failure{}, PauseFailure{}, PlanRefusal{}),
			bodies: []any{
				claim.SameAgentRefusal,
				Failure{Code: "GRANT_NOT_FOUND", Error: "no grant for this command"},
				PauseFailure{
					Failure: Failure{Code: pause.CodeUnavailable,
						Error: "this daemon cannot pause its project under runtime: tmux: a pause stops and wakes roles through the idle release, which runs only under runtime: kubernetes; nothing was paused"},
					Setting: string(pause.SettingTmux),
				},
				PauseFailure{
					Failure: Failure{Code: pause.CodeAlreadyPaused,
						Error: "the project is already paused (" + describePause(controllerPause(false)) + "); this pause changed nothing"},
					Pause: &standing,
				},
				PauseFailure{
					Failure: Failure{Code: pause.CodeNotPaused,
						Error: "the project is not paused: its last pause (" + describePause(controllerPause(true)) + ") ended 2026-11-15T09:41:30Z by the controller (session ses_controller); this resume changed nothing"},
					LastPause: &ended,
				},
				PlanRefusal{
					Failure: Failure{Code: "PLAN_REFUSED", Error: "Legion does not take this plan: each reason below names its cause."},
					Reasons: []PlanReason{
						{Task: "", Reason: "The plan holds two tasks. This release of Legion does not carry it out yet."},
						{Task: "a", Reason: "Task a names no implementer. This release of Legion does not carry it out yet."},
					},
				},
			},
		},
		AnswerProjectPause: {roots: typesOf(ProjectPauseResponse{}), bodies: []any{ProjectPauseResponse{Pause: standing}}},
		AnswerProjectResume: {roots: typesOf(ProjectResumeResponse{}), bodies: []any{ProjectResumeResponse{
			Pause: ended, Released: 3,
		}}},
		AnswerPlanRegister: {roots: typesOf(PlanRegisterResponse{}), bodies: []any{PlanRegisterResponse{Plan: registeredPlan(plan.Plan{
			ArtifactID: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
			Version:    4,
			Tasks:      []plan.Task{{ID: "a", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}}},
		}, []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer}}, []string{"a"})}}},
		AnswerIntakeReplay:  {roots: typesOf(IntakeReplayResponse{}), bodies: []any{goldenIntakeReplay}},
		AnswerIntakeDiscard: {roots: typesOf(IntakeDiscardResponse{}), bodies: []any{goldenIntakeDiscard}},
	}
	for _, rows := range entriesTestRows() {
		if rows.answers == nil {
			continue
		}
		added := rows.answers(t)
		for _, id := range slices.Sorted(maps.Keys(added)) {
			held := fixtures[id]
			fixtures[id] = answerFixture{roots: slices.Concat(held.roots, added[id].roots), bodies: slices.Concat(held.bodies, added[id].bodies)}
		}
	}
	return fixtures
}

func controllerPause(ended bool) store.Pause {
	p := apifixture.Pause(ended)
	p.By = store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"}
	return p
}

func typesOf(values ...any) []reflect.Type {
	types := make([]reflect.Type, len(values))
	for i, value := range values {
		types[i] = reflect.TypeOf(value)
	}
	return types
}

func walkDeclaredType(t *testing.T, typ reflect.Type, path string, owner declaredField, shape declaredShape, stack []reflect.Type) {
	t.Helper()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ == reflect.TypeOf(time.Time{}) {
		return
	}
	if slices.Contains(stack, typ) {
		t.Fatalf("the type %s is reachable from itself at %q: this walk describes no recursive wire shape", typ, path)
	}
	stack = append(stack, typ)
	switch typ.Kind() {
	case reflect.Struct:
		for i := range typ.NumField() {
			field := typ.Field(i)
			if field.PkgPath != "" {
				continue
			}
			name, written := jsonFieldName(field)
			if !written {
				continue
			}
			if name == "" {
				walkDeclaredType(t, field.Type, path, owner, shape, stack)
				continue
			}
			child := keyPathJoin(path, name)
			declared := declaredField{typ: typeName(typ), name: name}
			shape.paths[child] = declared
			walkDeclaredType(t, field.Type, child, declared, shape, stack)
		}
	case reflect.Map:
		shape.maps[path] = true
		child := keyPathJoin(path, "*")
		shape.paths[child] = owner
		walkDeclaredType(t, typ.Elem(), child, owner, shape, stack)
	case reflect.Slice, reflect.Array:
		if typ == reflect.TypeOf(json.RawMessage(nil)) {
			shape.opaque[path] = true
			return
		}
		if typ.Elem().Kind() == reflect.Uint8 {
			return
		}
		child := keyPathJoin(path, "*")
		shape.paths[child] = owner
		walkDeclaredType(t, typ.Elem(), child, owner, shape, stack)
	}
}

func typeName(typ reflect.Type) string {
	if typ.PkgPath() == "" {
		return typ.String()
	}
	parts := strings.Split(typ.PkgPath(), "/")
	return parts[len(parts)-1] + "." + typ.Name()
}

func jsonFieldName(field reflect.StructField) (string, bool) {
	tag, tagged := field.Tag.Lookup("json")
	if !tagged {
		if field.Anonymous {
			return "", true
		}
		return field.Name, true
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "-" {
		return "", false
	}
	if name == "" {
		if field.Anonymous {
			return "", true
		}
		return field.Name, true
	}
	return name, true
}

func keyPathJoin(path, segment string) string {
	if path == "" {
		return segment
	}
	return path + "." + segment
}

func keyPathsOfBody(t *testing.T, body []byte, shape declaredShape, enumerated []string,
) (map[string]bool, map[string]map[string]bool) {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode the body %s: %v", body, err)
	}
	paths := map[string]bool{}
	values := make(map[string]map[string]bool, len(enumerated))
	for _, path := range enumerated {
		values[path] = map[string]bool{}
	}
	collectKeyPaths(value, "", shape, paths, values)
	return paths, values
}

func collectedShape(t *testing.T, bodies [][]byte, shape declaredShape, enumerated []string,
) (map[string]bool, map[string]map[string]bool) {
	t.Helper()
	paths := map[string]bool{}
	values := map[string]map[string]bool{}
	for _, body := range bodies {
		bodyPaths, bodyValues := keyPathsOfBody(t, body, shape, enumerated)
		maps.Copy(paths, bodyPaths)
		for path, carried := range bodyValues {
			if values[path] == nil {
				values[path] = map[string]bool{}
			}
			maps.Copy(values[path], carried)
		}
	}
	return paths, values
}

func collectKeyPaths(value any, path string, shape declaredShape, into map[string]bool, values map[string]map[string]bool) {
	if shape.opaque[path] {
		return
	}
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			name := key
			if shape.maps[path] {
				name = "*"
			}
			childPath := keyPathJoin(path, name)
			into[childPath] = true
			collectKeyPaths(child, childPath, shape, into, values)
		}
	case []any:
		childPath := keyPathJoin(path, "*")
		for _, element := range node {
			into[childPath] = true
			collectKeyPaths(element, childPath, shape, into, values)
		}
	case string:
		if carried, enumerated := values[path]; enumerated {
			carried[node] = true
		}
	}
}

func enumeratedPathsOf(fields []EnumeratedField, id AnswerID) []string {
	paths := []string{}
	for _, field := range fields {
		if field.Answer == id {
			paths = append(paths, field.KeyPath)
		}
	}
	slices.Sort(paths)
	return paths
}

func enumeratedPathsAt(fields []EnumeratedField, id AnswerID, contract int) []string {
	enumerated := slices.DeleteFunc(slices.Clone(fields), func(field EnumeratedField) bool {
		return openAt(field, contract)
	})
	return enumeratedPathsOf(enumerated, id)
}

func openAt(field EnumeratedField, contract int) bool {
	return field.OpenFrom != 0 && field.OpenFrom <= contract
}

func domainsOf(fields []EnumeratedField, id AnswerID, contract int) map[string][]string {
	domains := map[string][]string{}
	for _, field := range fields {
		if field.Answer != id || openAt(field, contract) {
			continue
		}
		admitted := []string{}
		for _, value := range field.Values {
			if value.Since <= contract {
				admitted = append(admitted, value.Value)
			}
		}
		slices.Sort(admitted)
		domains[field.KeyPath] = admitted
	}
	return domains
}

type callerKind struct {
	name   string
	states bool
}

var callerKinds = []callerKind{
	{name: "a caller stating its contract in the header", states: true},
	{name: "a caller of a pod whose claims record it", states: false},
}

func (k callerKind) remote() string {
	if k.states {
		return "192.0.2.1:41000"
	}
	return statePodAddr + ":41000"
}

func (k callerKind) stated(contract int) int {
	if k.states {
		return contract
	}
	return 0
}

func (k callerKind) claims(contract int) []supervise.Claim {
	if k.states {
		return podClaims(DaemonAPIVersion())
	}
	return podClaims(contract)
}

func (k callerKind) reaches(contract int) bool {
	return k.states || contract < shapedAnswersContract
}

func (k callerKind) contracts(t *testing.T, contract int, claims []supervise.Claim) (restore, strip int) {
	t.Helper()
	s := &server{
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		callerPod: fixturePodOf,
	}
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/grants", nil)
	request.RemoteAddr = k.remote()
	if stated := k.stated(contract); stated > 0 {
		request.Header.Set(pluginContractHeader, strconv.Itoa(stated))
	}
	at := s.contractsFor(request, claims)
	return at.restore, at.strip
}

func fixturePodOf(addr netip.Addr) (runtime.CallerPod, bool) {
	if addr == netip.MustParseAddr(statePodAddr) {
		return runtime.CallerPod{UID: statePodUID, Issue: statePodIssue}, true
	}
	return runtime.CallerPod{}, false
}

func (k callerKind) askedBody(t *testing.T, handler http.Handler, target string, contract int) []byte {
	t.Helper()
	recorder := asked(t, handler, k.remote(), target, k.stated(contract))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s from %s = %d, want 200; body %s", target, k.name, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

func servedShapes(t *testing.T, caller callerKind) map[shapeKey]answerShape {
	t.Helper()
	return withoutUntypedSettings(carriedShapes(t, caller), typedSettings())
}

func carriedShapes(t *testing.T, caller callerKind) map[shapeKey]answerShape {
	t.Helper()
	fixtures := answerFixtures(t)
	states := stateFixtures(t)
	shapes := make(map[AnswerID]declaredShape, len(fixtures))
	for id, fixture := range fixtures {
		shapes[id] = fixture.shape(t)
	}
	var stated []http.Handler
	if caller.states {
		stated = stateHandlers(t, states, caller.claims(DaemonAPIVersion()))
	}
	served := map[shapeKey]answerShape{}
	for _, contract := range SupportedContracts() {
		if !caller.reaches(contract) {
			continue
		}
		handlers := stated
		if handlers == nil {
			handlers = stateHandlers(t, states, caller.claims(contract))
		}
		restore, strip := caller.contracts(t, contract, nil)
		placedRestore, placedStrip := caller.contracts(t, contract, caller.claims(contract))
		placed := func(id AnswerID, body any) (int, int) {
			if placedByPod(id, body) {
				return placedRestore, placedStrip
			}
			return restore, strip
		}
		for _, answer := range Answers() {
			if answer.Since > contract {
				continue
			}
			fixture, held := fixtures[answer.ID]
			if !held {
				t.Fatalf("no fixture holds a body for the %s answer: every answer of the table needs one", answer.ID)
			}
			key := shapeKey{contract: contract, answer: answer.ID}
			if answer.NoBody {
				if len(fixture.bodies) != 0 {
					t.Fatalf("the %s answer writes no body and its fixture holds %d", answer.ID, len(fixture.bodies))
				}
				served[key] = answerShape{noBody: true}
				continue
			}
			paths, carried := collectedShape(t,
				servedBodies(t, caller, handlers, states, answer.ID, fixture, contract, placed),
				shapes[answer.ID], enumeratedPathsAt(EnumeratedFields(), answer.ID, contract))
			values := make(map[string][]string, len(carried))
			for path, carriedHere := range carried {
				values[path] = slices.Sorted(maps.Keys(carriedHere))
			}
			served[key] = answerShape{paths: slices.Sorted(maps.Keys(paths)), values: values}
		}
	}
	return served
}

const settingsKeyPathPrefix = "settings."

func withoutUntypedSettings(served map[shapeKey]answerShape, typed []TypedSetting) map[shapeKey]answerShape {
	kept := make(map[shapeKey]answerShape, len(served))
	for key, shape := range served {
		if key.answer == AnswerState {
			shape.paths = slices.DeleteFunc(slices.Clone(shape.paths), func(path string) bool {
				setting, under := strings.CutPrefix(path, settingsKeyPathPrefix)
				return under && (strings.Contains(setting, ".") || !settingsTyped(typed, key.contract, setting))
			})
		}
		kept[key] = shape
	}
	return kept
}

func settingsTyped(typed []TypedSetting, contract int, key string) bool {
	return slices.ContainsFunc(typed, func(setting TypedSetting) bool {
		return setting.Key == key && typedAt(setting, contract)
	})
}

func typedAt(row TypedSetting, contract int) bool {
	return row.Since <= contract && (row.Until == 0 || contract <= row.Until)
}

func stateHandlers(t *testing.T, states []State, claims []supervise.Claim) []http.Handler {
	t.Helper()
	handlers := make([]http.Handler, len(states))
	for i, state := range states {
		options := stateOptions(state, claims)
		if records, stored := completionShapeRecords(state, claims); records != nil {
			options.Project, options.Record = "legion", records
			options.State = fakeSource{state: state, claims: stored}
		}
		handlers[i] = NewServer("127.0.0.1", 8437, options).Handler
	}
	return handlers
}

func servedBodies(t *testing.T, caller callerKind, handlers []http.Handler, states []State, id AnswerID,
	fixture answerFixture, contract int, placed func(AnswerID, any) (int, int),
) [][]byte {
	t.Helper()
	switch id {
	case AnswerState:
		bodies := make([][]byte, 0, len(handlers))
		for _, handler := range handlers {
			bodies = append(bodies, caller.askedBody(t, handler, "/legion/v1/state", contract))
		}
		return bodies
	case AnswerIssueRecord:
		bodies := [][]byte{}
		for i, state := range states {
			for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
				target := "/legion/v1/issues/" + key + "/record"
				if state.Issues[key].CompletionPhase != "" || state.Issues[key].CompletionRetroReport != nil {
					target += "?claim=" + string(completionShapeClaim(key))
				}
				bodies = append(bodies, caller.askedBody(t, handlers[i], target, contract))
			}
		}
		return bodies
	default:
		bodies := make([][]byte, 0, len(fixture.bodies))
		for _, body := range fixture.bodies {
			restore, strip := placed(id, body)
			shaped, _ := shapeAnswer(id, body, restore, strip)
			encoded, err := json.Marshal(shaped)
			if err != nil {
				t.Fatalf("marshal the %s answer: %v", id, err)
			}
			bodies = append(bodies, encoded)
		}
		return bodies
	}
}

func shapeRecords(served map[shapeKey]answerShape, fields []EnumeratedField) []contractShape {
	records := make([]contractShape, 0, len(served))
	for key, shape := range served {
		paths := shape.paths
		if paths == nil {
			paths = []string{}
		}
		records = append(records, contractShape{
			Contract: key.contract, Answer: key.answer, NoBody: shape.noBody, KeyPaths: paths,
			Domains: domainsOf(fields, key.answer, key.contract),
		})
	}
	return sortedShapeRecords(records)
}

func sortedShapeRecords(records []contractShape) []contractShape {
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b contractShape) int {
		if a.Contract != b.Contract {
			return a.Contract - b.Contract
		}
		return strings.Compare(string(a.Answer), string(b.Answer))
	})
	return sorted
}

func readContractShapes(t *testing.T) ([]contractShape, bool) {
	t.Helper()
	encoded, err := os.ReadFile(apifixture.Path(contractShapesFixture))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read %s: %v", contractShapesFixture, err)
	}
	var records []contractShape
	if err := json.Unmarshal(encoded, &records); err != nil {
		t.Fatalf("decode %s: %v", contractShapesFixture, err)
	}
	return records, true
}

func loadContractShapes(t *testing.T) map[shapeKey]contractShape {
	t.Helper()
	return recordsByKey(shapeRecordsOfBuild(t))
}

func recordsByKey(records []contractShape) map[shapeKey]contractShape {
	byKey := make(map[shapeKey]contractShape, len(records))
	for _, record := range records {
		byKey[shapeKey{contract: record.Contract, answer: record.Answer}] = record
	}
	return byKey
}

// The frozen fixture itself, held to its own order and format. It was written whole once, and
// every record in it was read then against the version.go entry that explains it; the record of
// L was the last `-update` wrote. No flag writes it again: an author who meets a red check cannot
// clear it by writing the records again, because a record is what a reader at its contract needs
// and not a reading of today's code, and the record of a contract above L is an entry's, written
// into that entry's fixture (TestEntryFixtures). A hand edit of a record passes only where the
// daemon serves that contract exactly what the edited record describes, so a record changes only
// as the correction of one that was wrong, which the contract check refuses unless the entry's
// text says so. A pair no record holds is no pair any flag adds either: it fails
// TestTheRecordSetIsOneRecordPerAnswerPerContract by name, so an answer nobody recorded is seen.
// TestEveryAnswerAtEveryContractIsTheShapeItsRecordDescribes holds each record to what the daemon
// serves.
func TestContractShapesFixture(t *testing.T) {
	onFile, written := readContractShapes(t)
	if !written {
		t.Fatal(frozenRecordsMissing())
	}
	frozenGolden(t, contractShapesFixture, sortedShapeRecords(onFile))
}

// Every answer at every contract, served to a caller stating that contract in
// `Legion-Plugin-Contract`, and at every contract below shapedAnswersContract to a caller stating
// nothing from a pod whose claims record it (callerKind.reaches says why the pod kind stops
// there). Both are held to the same records, because a body is owed to the reader and not to the
// way it said who it is, and the second is the population this change is about. Each caller is
// placed as production places it (servedShapes): on the state, on the record and on every body
// placedByPod names, by its pod. On every other answer the pod decides no shape (a fresh
// session's pod decides only what a stop means, readsTheStopAsAFailure), so the pod kind is
// served this daemon's own body, and a serving-down there that only the header kind gets is red
// here.
func TestEveryAnswerAtEveryContractIsTheShapeItsRecordDescribes(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	shapeGate(t)
}

// A worker's last turn start arrived with contract 86. Both the served state and its frozen
// record omit it at 85 and carry it at 86. The issue-record answer, which arrived at 193, serves
// and records the same field. The fixture includes the daemon's recorded working claim of
// LEGION-207, so the route reads a real timestamp rather than an empty optional field.
func TestWorkerLastTurnStartArrivesAtContract86(t *testing.T) {
	const statePath = "issues.*.workers.*.claim.lastTurnStart"
	const recordPath = "workers.*.claim.lastTurnStart"
	records := loadContractShapes(t)
	for _, caller := range callerKinds {
		t.Run(caller.name, func(t *testing.T) {
			served := servedShapes(t, caller)
			for _, tc := range []struct {
				contract int
				answer   AnswerID
				path     string
				want     bool
			}{
				{85, AnswerState, statePath, false},
				{86, AnswerState, statePath, true},
			} {
				key := shapeKey{contract: tc.contract, answer: tc.answer}
				actual, ok := served[key]
				if !ok {
					t.Fatalf("contract %d, %s: caller served no answer", tc.contract, tc.answer)
				}
				record, ok := records[key]
				if !ok {
					t.Fatalf("contract %d, %s: no frozen record", tc.contract, tc.answer)
				}
				if got := slices.Contains(actual.paths, tc.path); got != tc.want {
					t.Errorf("contract %d, %s: served %q = %t, want %t", tc.contract, tc.answer, tc.path, got, tc.want)
				}
				if got := slices.Contains(record.KeyPaths, tc.path); got != tc.want {
					t.Errorf("contract %d, %s: record describes %q = %t, want %t", tc.contract, tc.answer, tc.path, got, tc.want)
				}
			}
			key := shapeKey{contract: 86, answer: AnswerState}
			broken := records[key]
			broken.KeyPaths = slices.DeleteFunc(slices.Clone(broken.KeyPaths), func(path string) bool { return path == statePath })
			if problems := shapeProblems(key, served[key], broken); !slices.ContainsFunc(problems, func(problem string) bool {
				return strings.Contains(problem, statePath)
			}) {
				t.Fatalf("removing %q from contract 86 produced %v, want the gate to name the missing key", statePath, problems)
			}
			if caller.reaches(193) {
				key = shapeKey{contract: 193, answer: AnswerIssueRecord}
				actual, servedOK := served[key]
				record, recorded := records[key]
				if !servedOK || !recorded || !slices.Contains(actual.paths, recordPath) || !slices.Contains(record.KeyPaths, recordPath) {
					t.Errorf("contract 193, issue-record: served=%t recorded=%t, paths=%v, record=%v; want %q in both",
						servedOK, recorded, actual.paths, record.KeyPaths, recordPath)
				}
			}
		})
	}
}

func shapeGate(t *testing.T) {
	t.Helper()
	records := recordsByKey(shapeRecordsOfBuild(t))
	for _, caller := range callerKinds {
		t.Run(caller.name, func(t *testing.T) {
			served := servedShapes(t, caller)
			for _, contract := range SupportedContracts() {
				if !caller.reaches(contract) {
					continue
				}
				for _, answer := range Answers() {
					if answer.Since > contract {
						continue
					}
					key := shapeKey{contract: contract, answer: answer.ID}
					record, recorded := records[key]
					if !recorded {
						t.Errorf("contract %d: the %s answer has no record", contract, answer.ID)
						continue
					}
					for _, problem := range shapeProblems(key, served[key], record) {
						t.Error(problem)
					}
				}
			}
		})
	}
}

// The two callers are placed by different readings and served the same pair of contracts where
// the route hands contractsFor the claims, as the state and the record routes do. That is why
// one record stands for both. The pod reading is asked only about the contracts a caller
// of a pod can be at (callerKind.reaches): every build from shapedAnswersContract on states its
// contract in the header, so podContracts leaves its claims out, and the pod reading of such a
// contract answers DaemonAPIVersion(), which equals the contract only while it is the daemon's own.
func TestTheTwoCallersAreServedTheSameContracts(t *testing.T) {
	for _, contract := range SupportedContracts() {
		statedRestore, statedStrip := callerKinds[0].contracts(t, contract, callerKinds[0].claims(contract))
		if statedRestore != contract || statedStrip != contract {
			t.Errorf("contract %d is served (%d, %d), want the contract itself on both sides: every contract of SupportedContracts is a shape this daemon describes",
				contract, statedRestore, statedStrip)
		}
		if !callerKinds[1].reaches(contract) {
			continue
		}
		podRestore, podStrip := callerKinds[1].contracts(t, contract, callerKinds[1].claims(contract))
		if statedRestore != podRestore || statedStrip != podStrip {
			t.Errorf("contract %d is served (%d, %d) to a caller stating it and (%d, %d) to a caller of a pod recording it",
				contract, statedRestore, statedStrip, podRestore, podStrip)
		}
	}
}

const anEntryRecordsIt = "A change of what the daemon serves is a new entry (scripts/daemon-contract-entry.sh), whose fixture `go test ./internal/api/ -update` writes from what the daemon serves at the entry's number (`-update-entry=<id>` writes it again); the records of the contracts below it stay as they are."

func shapeProblems(key shapeKey, served answerShape, record contractShape) []string {
	problems := []string{}
	if served.noBody != record.NoBody {
		if served.noBody {
			problems = append(problems, fmt.Sprintf(
				"contract %d, the %s answer: the route writes no body and the record describes one. An answer that stopped writing a body is a shape change like any other.",
				key.contract, key.answer))
		} else {
			problems = append(problems, fmt.Sprintf(
				"contract %d, the %s answer: the route writes a body and the record says it writes none. A body on a route that answered 204 is a shape change the reader at %d never asked for.",
				key.contract, key.answer, key.contract))
		}
	}
	described := map[string]bool{}
	for _, path := range record.KeyPaths {
		described[path] = true
	}
	carried := map[string]bool{}
	for _, path := range served.paths {
		carried[path] = true
	}
	shaped := key.answer == AnswerState || key.answer == AnswerIssueRecord
	ownRow := key.answer == AnswerReleaseRecords || key.answer == AnswerRefusal
	for _, path := range served.paths {
		if !described[path] {
			advice := "Write a band that leaves the key out below the contract that adds it (shaping.go's stateNarrowings)."
			switch {
			case ownRow:
				advice = fmt.Sprintf("Write a band in the %s answer's row of shapeAnswer that leaves the key out below the contract that adds it, and return true from placedByPod (shaping.go) for the body that carries the key, so writeAnswer places its caller by its pod.", key.answer)
			case !shaped:
				advice = "Write a band that leaves the key out below the contract that adds it. " + unshapedServingDown("band", key.answer)
			}
			problems = append(problems, fmt.Sprintf(
				"contract %d, the %s answer: the body carries `%s` and the contract does not describe it. %s %s",
				key.contract, key.answer, path, advice, anEntryRecordsIt))
		}
	}
	for _, path := range record.KeyPaths {
		if !carried[path] {
			advice := fmt.Sprintf("Serve the key to this contract with a stand-in (shaping.go's withFixAttempts is one): a reader at %d may require the key, and the removed-key half of the serving rule stands for good.",
				key.contract)
			if !shaped && !ownRow {
				advice = fmt.Sprintf("Serve the key to this contract with a stand-in: a reader at %d may require the key, and the removed-key half of the serving rule stands for good. %s",
					key.contract, unshapedServingDown("stand-in", key.answer))
			}
			problems = append(problems, fmt.Sprintf(
				"contract %d, the %s answer: the body lacks `%s` and the contract describes it. %s %s",
				key.contract, key.answer, path, advice, anEntryRecordsIt))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(served.values)) {
		for _, value := range served.values[path] {
			if slices.Contains(record.Domains[path], value) {
				continue
			}
			problems = append(problems, fmt.Sprintf(
				"contract %d, the %s answer: the body carries `%s` at `%s` and the contract admits no such value. A reader at %d parses the field with a strict enumeration and refuses the whole body for a value it does not name, as it refuses a key it does not know, so serve the value down to this contract (shaping.go's shapeIssue). %s",
				key.contract, key.answer, value, path, key.contract, anEntryRecordsIt))
		}
	}
	return problems
}

func unshapedServingDown(kind string, id AnswerID) string {
	return fmt.Sprintf(
		"A %s reaches the %s answer only once placedByPod (shaping.go) returns true for it, so writeAnswer places its caller by its pod and carriedShapes places its bodies with the pod's claims. shapeAnswer then needs a row of its own for the %s answer to write the %s in, where today that answer shares the identity row (shaping.go).",
		kind, id, id, kind)
}

func allShapeProblems(records map[shapeKey]contractShape, served map[shapeKey]answerShape, contracts []int) []string {
	problems := []string{}
	for _, contract := range contracts {
		for _, answer := range Answers() {
			if answer.Since > contract {
				continue
			}
			key := shapeKey{contract: contract, answer: answer.ID}
			record, recorded := records[key]
			if !recorded {
				problems = append(problems, fmt.Sprintf("contract %d: the %s answer has no record", contract, answer.ID))
				continue
			}
			problems = append(problems, shapeProblems(key, served[key], record)...)
		}
	}
	return problems
}

// One record for each answer the table names, at each contract of SupportedContracts from the
// later of the floor and that answer's arrival up to this daemon's own, and no record for any
// other pair. The records are this build's: the frozen ones and those the entry fixtures compose
// (shapeRecordsOfBuild), each held to its own contract's rows (recordSetProblems), since an entry
// may undo an earlier one. An answer nobody recorded fails here rather than passing unseen, and an
// answer no plugin parses — the operator's claim answers, the controller's secret and credential —
// is no row of the table and has no record to keep.
//
// Each domain a record carries is one of an enumerated field of its answer, and holds the values
// whose arrival is at or below that contract (answers.go's EnumeratedFields, domainsOf). A field
// whose values a contract admits any of has its domain on that contract's record. A record that
// holds no domain for a field admits no value of it, as one holding an empty domain does, so a
// field whose every value arrived above a contract needs no domain on that contract's record:
// the records of older contracts stay as they are when an entry adds a field. A domain of a field
// the table dropped or renamed is red here rather than left standing.
func TestTheRecordSetIsOneRecordPerAnswerPerContract(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	for _, problem := range recordSetProblems(t) {
		t.Error(problem)
	}
}

func recordSetProblems(t *testing.T) []string {
	t.Helper()
	problems := []string{}
	errorf := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	onFile := shapeRecordsOfBuild(t)
	base := lastNumberedRecords(t)
	tables := map[int]contractRecords{}
	for _, contract := range SupportedContracts() {
		if contract <= LastNumberedContract {
			tables[contract] = base
		}
	}
	for _, contract := range buildRecords(t) {
		tables[contract.Contract] = contract
	}
	rows := map[shapeKey]Answer{}
	want := map[shapeKey]bool{}
	for contract, table := range tables {
		for _, answer := range table.Answers {
			if answer.Since > contract {
				continue
			}
			key := shapeKey{contract: contract, answer: answer.ID}
			rows[key] = answer
			if contract <= LastNumberedContract {
				want[key] = true
			}
		}
	}
	for _, answer := range Answers() {
		if answer.Since > DaemonAPIVersion() {
			errorf("the %s answer arrived at %d, above this daemon's own contract %d", answer.ID, answer.Since, DaemonAPIVersion())
		}
	}
	for _, field := range EnumeratedFields() {
		if !slices.ContainsFunc(Answers(), func(answer Answer) bool { return answer.ID == field.Answer }) {
			errorf("answers.go's EnumeratedFields declares `%s` of the %s answer, which is no row of Answers", field.KeyPath, field.Answer)
		}
		for _, value := range field.Values {
			if value.Since < ServingFloor || value.Since > DaemonAPIVersion() {
				errorf("answers.go's EnumeratedFields gives `%s` of `%s` the arrival %d, outside the floor %d and this daemon's own contract %d: a value older than the floor is recorded from the floor up, as an answer is",
					value.Value, field.KeyPath, value.Since, ServingFloor, DaemonAPIVersion())
			}
		}
	}
	seen := map[shapeKey]bool{}
	for _, record := range onFile {
		key := shapeKey{contract: record.Contract, answer: record.Answer}
		if seen[key] {
			errorf("the records hold the %s answer at contract %d twice", record.Answer, record.Contract)
		}
		seen[key] = true
		row, held := rows[key]
		if !held {
			errorf("the records hold the %s answer at contract %d, which is no pair of SupportedContracts and the answers of that contract's rows: the answer arrived later, or the contract is one this daemon describes no shape for",
				record.Answer, record.Contract)
			continue
		}
		frozen := record.Contract <= LastNumberedContract
		if frozen && record.NoBody != row.NoBody {
			errorf("the records hold the %s answer at contract %d with noBody %t and answers.go says %t",
				record.Answer, record.Contract, record.NoBody, row.NoBody)
		}
		if record.NoBody && len(record.KeyPaths) != 0 {
			errorf("the records hold the %s answer at contract %d as writing no body and give it %d key paths",
				record.Answer, record.Contract, len(record.KeyPaths))
		}
		if !slices.IsSorted(record.KeyPaths) {
			errorf("the records hold the %s answer at contract %d with its key paths out of order",
				record.Answer, record.Contract)
		}
		wantDomains := domainsOf(tables[record.Contract].EnumeratedFields, record.Answer, record.Contract)
		for path, domain := range record.Domains {
			admitted, declared := wantDomains[path]
			if !declared {
				errorf("the records hold a domain of `%s` on the %s answer at contract %d and the rows of that contract declare no such field of that answer",
					path, record.Answer, record.Contract)
				continue
			}
			if frozen && !slices.Equal(domain, admitted) {
				errorf("the records hold `%s` on the %s answer at contract %d admitting %v and the table says %v: a domain holds the sorted values whose arrival is at or below the contract",
					path, record.Answer, record.Contract, domain, admitted)
			}
			if !frozen && !slices.IsSorted(domain) {
				errorf("the records hold `%s` on the %s answer at contract %d admitting %v, out of order", path, record.Answer, record.Contract, domain)
			}
			for _, value := range domain {
				if !frozen && !slices.Contains(admitted, value) {
					errorf("the records hold `%s` on the %s answer at contract %d admitting `%s`, and the rows of that contract admit %v: a domain holds only values whose arrival is at or below the contract",
						path, record.Answer, record.Contract, value, admitted)
				}
			}
		}
		for path, admitted := range wantDomains {
			if _, recorded := record.Domains[path]; frozen && !recorded && len(admitted) > 0 {
				errorf("the records hold no domain of `%s` on the %s answer at contract %d, and the table admits %v there: a record that holds no domain for a field admits no value of it",
					path, record.Answer, record.Contract, admitted)
			}
		}
	}
	for key := range want {
		if !seen[key] {
			errorf("the records hold no record of the %s answer at contract %d: every answer the table names is recorded at every contract from its arrival up",
				key.answer, key.contract)
		}
	}
	return problems
}

// Every record of the state holds `settings` and, below it, exactly the top-level keys
// answers.go's typedSettings types at that record's contract, each as `settings.<key>`, so the
// declaration and the records agree in both directions. A typed key a record leaves out is a key
// whose removal the reader at that contract refuses and the gate would not see, and any other
// settings path is one no reader refuses the body for, which would make every new legion.yaml key
// a contract change. The declaration's rows are held to the contracts this daemon describes, an
// open end being written as no Until rather than as this daemon's own number, which moves.
func TestEveryStateRecordHoldsTheSettingsKeysItsReaderTypesAndNoOther(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	for _, setting := range typedSettings() {
		if setting.Since < ServingFloor || setting.Since > DaemonAPIVersion() ||
			(setting.Until != 0 && (setting.Until < setting.Since || setting.Until >= DaemonAPIVersion())) {
			t.Errorf("answers.go's typedSettings types `%s` from %d to %d, outside the floor %d and this daemon's own contract %d, with an end below its start, or with an end at or above %d that no Until writes",
				setting.Key, setting.Since, setting.Until, ServingFloor, DaemonAPIVersion(), DaemonAPIVersion())
		}
	}
	records := loadContractShapes(t)
	for _, contract := range SupportedContracts() {
		record, recorded := records[shapeKey{contract: contract, answer: AnswerState}]
		if !recorded {
			t.Errorf("contract %d: the state has no record", contract)
			continue
		}
		want := map[string]bool{}
		for _, setting := range typedSettings() {
			if typedAt(setting, contract) {
				want[settingsKeyPathPrefix+setting.Key] = true
			}
		}
		held := []string{}
		for _, path := range record.KeyPaths {
			if strings.HasPrefix(path, settingsKeyPathPrefix) {
				held = append(held, path)
			}
		}
		if typed := slices.Sorted(maps.Keys(want)); !slices.Equal(held, typed) {
			t.Errorf("contract %d: the state's record holds the settings paths %v, and answers.go's typedSettings types %v there: a record holds a settings key exactly where a reader at its contract types it",
				contract, held, typed)
		}
		if !slices.Contains(record.KeyPaths, "settings") {
			t.Errorf("contract %d: the state's record holds no `settings`, which every state body this daemon writes carries", contract)
		}
	}
}

// Each enumerated field arrived with the earliest value its list declares, which is what
// shaping.go's arrivalsOf reads the field's own arrival as, and this test reads it through that
// same function. A value strip tells a value newer than its field from one that came with it by
// that earliest arrival (fieldArrivals.heldBack). That holds while the list still declares a
// value the field arrived with. A change that removed every such value would leave the earliest
// arrival later than the field's, and a value arriving at that later contract would read as one
// that came with the field: no strip would take it, and a mixed pod whose older process knows
// the field from before that contract would be served it and refuse the whole body for it.
//
// The key's arrival is read from the records and written nowhere here: it is the earliest
// contract of SupportedContracts whose record of the row's answer carries the row's key path,
// which is the floor for a key the floor's record already carries. Every row the table writes is
// held to it, the state's and the registration's. The record answer's rows are the state's rows
// with the issue map's prefix gone (answers.go's enumeratedFields), so the state's rows hold
// them, and that answer's own records begin at the contract its route arrived at, which says
// nothing of when its fields did.
func TestEveryEnumeratedFieldsEarliestValueArrivedWithItsKey(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	records := loadContractShapes(t)
	for _, field := range EnumeratedFields() {
		if field.Answer == AnswerIssueRecord {
			continue
		}
		if len(field.Values) == 0 {
			t.Errorf("answers.go's EnumeratedFields declares `%s` of the %s answer with no value", field.KeyPath, field.Answer)
			continue
		}
		earliest := arrivalsOf(field.Values).field
		key := 0
		for _, contract := range SupportedContracts() {
			record, recorded := records[shapeKey{contract: contract, answer: field.Answer}]
			if recorded && slices.Contains(record.KeyPaths, field.KeyPath) && (key == 0 || contract < key) {
				key = contract
			}
		}
		switch {
		case key == 0:
			t.Errorf("no record of the %s answer carries `%s`, which answers.go's EnumeratedFields declares: a field is recorded from the contract its key arrived at",
				field.Answer, field.KeyPath)
		case earliest > key:
			t.Errorf("`%s` of the %s answer has its earliest value at %d and its key at %d, the earliest record carrying it: a value arriving at %d would be read as arriving with its field and served to a mixed pod whose older process refuses it (shaping.go's fieldArrivals)",
				field.KeyPath, field.Answer, earliest, key, earliest)
		case earliest < key:
			t.Errorf("`%s` of the %s answer has its earliest value at %d and its key at %d, the earliest record carrying it: a value arrives with its field or after it, and the table records each at the later of the two (answers.go's EnumeratedFields)",
				field.KeyPath, field.Answer, earliest, key)
		}
	}
}

// What the gate catches, shown by seven kinds of change a shape change would make, the fifth of
// them made to two fields, and what it lets pass by design: a settings key no reader types. Each
// is applied to a copy inside this case, or to a registry installed for one subtest, so none of
// them edits a file and none needs a commit.
//
// A shape change is a new entry: a scratch one here, whose number is next, one above this
// daemon's own, and whose body is this daemon's own body where the change makes no other, since a
// daemon serves the contract no band or strip stands at as the contract below it (atScratchEntry).
// Its fixture is the one `-update` writes, what the changed daemon serves at next less the record
// of this daemon's own contract, composed over that record as every entry's is
// (withScratchEntry).
func TestTheGateCatchesAShapeChangeWithNoServingDown(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	onFile := shapeRecordsOfBuild(t)
	next := DaemonAPIVersion() + 1
	contracts := append(slices.Clone(SupportedContracts()), next)
	carried := atScratchEntry(carriedShapes(t, callerKinds[0]), next)
	served := withoutUntypedSettings(carried, typedSettings())
	afterUpdate := func(changed map[shapeKey]answerShape, fields []EnumeratedField) map[shapeKey]contractShape {
		return recordsByKey(withScratchEntry(t, onFile, changed, fields, next))
	}

	t.Run("a key the current contract serves is removed with no stand-in", func(t *testing.T) {
		const removed = "daemon.project"
		changed := withoutServedKey(t, served, AnswerState, removed)
		problems := allShapeProblems(afterUpdate(changed, EnumeratedFields()), changed, contracts)
		wantProblemsNaming(t, problems, removed, contracts, next)
	})

	t.Run("a key is added with no serving-down", func(t *testing.T) {
		const added = "issues.*.check.nextLook"
		changed := withServedKey(t, served, AnswerState, added)
		problems := allShapeProblems(afterUpdate(changed, EnumeratedFields()), changed, contracts)
		wantProblemsNaming(t, problems, added, contracts, next)
	})

	t.Run("a record of a contract below this daemon's own is rewritten", func(t *testing.T) {
		const rewritten = "issues.*.check.role"
		rewrittenFile := slices.Clone(onFile)
		at := slices.IndexFunc(rewrittenFile, func(record contractShape) bool {
			return record.Contract == ServingFloor && record.Answer == AnswerState
		})
		if at < 0 {
			t.Fatalf("no record holds the state at the floor %d; this proves nothing", ServingFloor)
		}
		if slices.Contains(rewrittenFile[at].KeyPaths, rewritten) {
			t.Fatalf("the record of the state at the floor already describes `%s`; this proves nothing", rewritten)
		}
		rewrittenFile[at].KeyPaths = slices.Sorted(slices.Values(append(slices.Clone(rewrittenFile[at].KeyPaths), rewritten)))

		problems := allShapeProblems(recordsByKey(rewrittenFile), served, SupportedContracts())
		wantProblemsNaming(t, problems, rewritten, []int{ServingFloor}, 0)

		afterIt := withScratchEntry(t, rewrittenFile, served, EnumeratedFields(), next)
		wantProblemsNaming(t, allShapeProblems(recordsByKey(afterIt), served, contracts), rewritten, []int{ServingFloor}, 0)
		for _, record := range afterIt {
			if record.Contract == ServingFloor && record.Answer == AnswerState && !slices.Contains(record.KeyPaths, rewritten) {
				t.Errorf("`-update` rewrote the record of the state at the floor: an author who meets a red check could clear it by running the golden test")
			}
		}
	})

	t.Run("a body is added to a route that answers 204", func(t *testing.T) {
		changed := maps.Clone(served)
		for _, contract := range contracts {
			key := shapeKey{contract: contract, answer: AnswerNoContent}
			changed[key] = answerShape{paths: []string{"accepted"}}
		}
		problems := allShapeProblems(afterUpdate(changed, EnumeratedFields()), changed, contracts)
		var below []string
		for _, problem := range problems {
			if !strings.Contains(problem, string(AnswerNoContent)) {
				t.Errorf("the gate reported a problem of another answer: %s", problem)
				continue
			}
			below = append(below, problem)
		}
		if len(below) != 2*len(SupportedContracts()) {
			t.Errorf("a body on the 204 routes was caught at %d problems, want 2 for each of the %d contracts below the scratch entry:\n%s",
				len(below), len(SupportedContracts()), strings.Join(below, "\n"))
		}
		if len(below) > 0 {
			t.Logf("the gate reported %d problems, the first of them: %s", len(below), below[0])
			if !strings.Contains(below[0], "writes a body and the record says it writes none") {
				t.Errorf("the first problem reads %q, want the one that says the route writes a body the record knows nothing of", below[0])
			}
		}
	})

	t.Run("a value is declared and served past its strip", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			field string
			added string
		}{
			{name: "a tenth answeredBy", field: "issues.*.waitingOn.answeredBy", added: "recalled"},
			{name: "a fourth stranded state", field: "strandedClaims.*.state", added: "parked"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				widened := withDeclaredValue(t, EnumeratedFields(), AnswerState, tc.field, tc.added, next)
				changed := withServedValue(t, served, AnswerState, tc.field, tc.added)
				problems := allShapeProblems(afterUpdate(changed, widened), changed, contracts)
				wantProblemsNaming(t, problems, tc.field, contracts, next)
				for _, problem := range problems {
					if !strings.Contains(problem, "`"+tc.added+"`") {
						t.Errorf("the gate reported a problem naming the field and not the value `%s`: %s", tc.added, problem)
					}
				}
			})
		}
	})

	t.Run("a deployment role served below the entry, its drop taken away", func(t *testing.T) {
		added := entryNumber(deploymentRolesContract)
		checker := func(c StrandedClaim) bool { return c.Role == "checker" }
		if !slices.ContainsFunc(populatedState(t).StrandedClaims, checker) {
			t.Fatal("the golden state carries no stranded claim of the checker; this proves nothing")
		}
		entries := slices.Clone(registeredEntries)
		at := slices.IndexFunc(entries, func(entry contractEntry) bool {
			return entry.id == deploymentRolesContract
		})
		if at < 0 {
			t.Fatalf("this package registers no entry %d", deploymentRolesContract)
		}
		bands := slices.Clone(entries[at].bands)
		for place := range bands {
			bands[place].state, bands[place].left = nil, nil
		}
		entries[at].bands = bands
		installContractRegistry(t, testRegistry(t, "", entries...))
		undropped := servedShapes(t, callerKinds[0])
		problems := allShapeProblems(recordsByKey(onFile), undropped, SupportedContracts())
		var below []int
		for _, contract := range SupportedContracts() {
			if contract < added {
				below = append(below, contract)
			}
		}
		wantProblemsNaming(t, problems, "strandedClaims.*.role", below, 0)
		for _, problem := range problems {
			var contract int
			if _, err := fmt.Sscanf(problem, "contract %d, ", &contract); err != nil || contract >= added ||
				!strings.Contains(problem, "`checker`") {
				t.Errorf("the gate reported a problem other than `checker` below the entry's number %d: %s",
					added, problem)
			}
		}
	})

	t.Run("a settings key a reader types is declared at the entry with its fixture unwritten", func(t *testing.T) {
		const typedKey = "admission_cap"
		if settingsTyped(typedSettings(), next, typedKey) {
			t.Fatalf("answers.go's typedSettings already types `%s`; declaring it proves nothing", typedKey)
		}
		declared := append(slices.Clone(typedSettings()), TypedSetting{Key: typedKey, Since: next})
		changed := withoutUntypedSettings(carried, declared)
		problems := allShapeProblems(afterUpdate(served, EnumeratedFields()), changed, contracts)
		wantProblemsNaming(t, problems, settingsKeyPathPrefix+typedKey, []int{next}, 0)
		if len(problems) != 1 {
			t.Errorf("the gate reported %d problems for one typed key at the scratch entry, want one:\n%s",
				len(problems), strings.Join(problems, "\n"))
		}
		if after := allShapeProblems(afterUpdate(changed, EnumeratedFields()), changed, contracts); len(after) != 0 {
			t.Errorf("`-update-entry` left %d problems, the first: %s", len(after), after[0])
		}
	})

	t.Run("a settings key no reader types is added with no serving-down, and the gate stays quiet", func(t *testing.T) {
		changed := carried
		for _, added := range []string{"settings.a_later_legion_yaml_key", "settings.runtime.kubernetes.a_later_block_key"} {
			changed = withServedKey(t, changed, AnswerState, added)
		}
		if problems := allShapeProblems(recordsByKey(onFile), withoutUntypedSettings(changed, typedSettings()), SupportedContracts()); len(problems) != 0 {
			t.Errorf("a settings key no reader types turned the gate red at %d problems, the first: %s", len(problems), problems[0])
		}
	})
}

func atScratchEntry(served map[shapeKey]answerShape, next int) map[shapeKey]answerShape {
	with := maps.Clone(served)
	for key, shape := range served {
		if key.contract == DaemonAPIVersion() {
			with[shapeKey{contract: next, answer: key.answer}] = shape
		}
	}
	return with
}

func withScratchEntry(t *testing.T, records []contractShape, changed map[shapeKey]answerShape, fields []EnumeratedField, next int) []contractShape {
	t.Helper()
	before := contractRecords{Contract: DaemonAPIVersion()}
	for _, record := range records {
		if record.Contract == DaemonAPIVersion() {
			before.Records = append(before.Records, record)
		}
	}
	at := contractRecords{Contract: next}
	for _, record := range shapeRecords(changed, fields) {
		if record.Contract == next {
			at.Records = append(at.Records, record)
		}
	}
	fixture, err := entryFixtureOf(before, at)
	if err != nil {
		t.Fatalf("write the scratch entry's fixture: %v", err)
	}
	composed, err := composeEntries(before, []numberedFixture{{name: "scratch", number: next, fixture: fixture}})
	if err != nil {
		t.Fatalf("compose the scratch entry's record: %v", err)
	}
	return append(slices.Clone(records), composed[0].Records...)
}

func withoutServedKey(t *testing.T, served map[shapeKey]answerShape, id AnswerID, path string) map[shapeKey]answerShape {
	t.Helper()
	changed := maps.Clone(served)
	removed := 0
	for key, shape := range served {
		if key.answer != id || !slices.Contains(shape.paths, path) {
			continue
		}
		paths := slices.DeleteFunc(slices.Clone(shape.paths), func(carried string) bool { return carried == path })
		changed[key] = answerShape{noBody: shape.noBody, paths: paths, values: shape.values}
		removed++
	}
	if removed == 0 {
		t.Fatalf("no body of the %s answer carries `%s`; removing it proves nothing", id, path)
	}
	return changed
}

func withServedKey(t *testing.T, served map[shapeKey]answerShape, id AnswerID, path string) map[shapeKey]answerShape {
	t.Helper()
	changed := maps.Clone(served)
	added := 0
	for key, shape := range served {
		if key.answer != id {
			continue
		}
		if slices.Contains(shape.paths, path) {
			t.Fatalf("the %s answer already carries `%s` at contract %d; adding it proves nothing", id, path, key.contract)
		}
		changed[key] = answerShape{
			noBody: shape.noBody,
			paths:  slices.Sorted(slices.Values(append(slices.Clone(shape.paths), path))),
			values: shape.values,
		}
		added++
	}
	if added == 0 {
		t.Fatalf("the %s answer is served at no contract; adding a key to it proves nothing", id)
	}
	return changed
}

func withServedValue(t *testing.T, served map[shapeKey]answerShape, id AnswerID, path, value string) map[shapeKey]answerShape {
	t.Helper()
	changed := maps.Clone(served)
	added := 0
	for key, shape := range served {
		if key.answer != id {
			continue
		}
		carried, enumerated := shape.values[path]
		if !enumerated {
			t.Fatalf("no body of the %s answer carries a value at `%s` at contract %d; adding one proves nothing", id, path, key.contract)
		}
		if slices.Contains(carried, value) {
			t.Fatalf("the %s answer already carries `%s` at `%s` at contract %d; adding it proves nothing", id, value, path, key.contract)
		}
		values := maps.Clone(shape.values)
		values[path] = slices.Sorted(slices.Values(append(slices.Clone(carried), value)))
		changed[key] = answerShape{noBody: shape.noBody, paths: shape.paths, values: values}
		added++
	}
	if added == 0 {
		t.Fatalf("the %s answer is served at no contract; adding a value to it proves nothing", id)
	}
	return changed
}

func withDeclaredValue(t *testing.T, fields []EnumeratedField, id AnswerID, path, value string, since int) []EnumeratedField {
	t.Helper()
	widened := slices.Clone(fields)
	at := slices.IndexFunc(widened, func(field EnumeratedField) bool {
		return field.Answer == id && field.KeyPath == path
	})
	if at < 0 {
		t.Fatalf("answers.go's EnumeratedFields declares no `%s` of the %s answer; widening it proves nothing", path, id)
	}
	values := append(slices.Clone(widened[at].Values), EnumeratedValue{Value: value, Since: since})
	slices.SortFunc(values, func(a, b EnumeratedValue) int { return strings.Compare(a.Value, b.Value) })
	widened[at] = EnumeratedField{Answer: id, KeyPath: path, Values: values}
	return widened
}

func wantProblemsNaming(t *testing.T, problems []string, path string, contracts []int, quiet int) {
	t.Helper()
	if len(problems) == 0 {
		t.Fatalf("the gate reported no problem; it catches nothing")
	}
	t.Logf("the gate reported %d problems, the first of them: %s", len(problems), problems[0])
	naming := map[int]int{}
	for _, problem := range problems {
		if !strings.Contains(problem, "`"+path+"`") {
			t.Errorf("the gate reported a problem naming no `%s`: %s", path, problem)
			continue
		}
		var contract int
		if _, err := fmt.Sscanf(problem, "contract %d, ", &contract); err == nil {
			naming[contract]++
		}
	}
	for _, contract := range contracts {
		if contract == quiet {
			if naming[contract] != 0 {
				t.Errorf("the gate reported %d problems at contract %d, the scratch entry whose record `-update` wrote", naming[contract], contract)
			}
			continue
		}
		if naming[contract] != 1 {
			t.Errorf("the gate reported %d problems naming `%s` at contract %d, want exactly one", naming[contract], path, contract)
		}
	}
}

type answerField struct {
	answer AnswerID
	field  declaredField
}

var excludedDeclaredFields = map[answerField]string{
	{answer: AnswerState, field: declaredField{typ: "api.DeploySettings", name: "repo"}}:         deploysNeverFilled,
	{answer: AnswerState, field: declaredField{typ: "api.DeploySettings", name: "workflow"}}:     deploysNeverFilled,
	{answer: AnswerState, field: declaredField{typ: "api.DeploySettings", name: "step"}}:         deploysNeverFilled,
	{answer: AnswerProjectPause, field: declaredField{typ: "api.PauseView", name: "endedAt"}}:    pauseNeverEnded,
	{answer: AnswerProjectPause, field: declaredField{typ: "api.PauseView", name: "endedBy"}}:    pauseNeverEnded,
	{answer: AnswerWaveRelease, field: declaredField{typ: "record.BlockedIssue", name: "cycle"}}: heldChildNamesNoCycle,
}

const heldChildNamesNoCycle = "release_children builds each held child from its blocked_by links alone (releaseOutcome), so it names no children-first cycle, which only the state's `admission.blocked` and the tick notice carry"

const pauseNeverEnded = "the pause the route answers is the one it began, which no resume has ended, so no body of the answer carries an end (pauseProject)"

const deploysNeverFilled = "the daemon holds no deploy since contract 54, so `settings.projects.<KEY>.deploys` is `[]` on every body it writes (SettingsOf) and no entry of it can be realised"

// Every json field the answers' wire types declare is realised by a fixture body, so a record
// taken from these bodies describes the whole of each answer rather than the part a thin sample
// happened to carry. `issues.*.check.role` is the field this case exists for: contract 54 added
// it, an issue carries a check only while its production check is open, and a sample with no
// open check would record a state shape with no `role` in it at all. It reads the fixture bodies
// and not the records, so it asks the same of every field of the settings block, whose records
// hold only the keys a reader types (withoutUntypedSettings): a key typed later is then one the
// bodies already carry.
//
// A field is one json name of one Go type, so the two key paths of ClaimView.Capabilities —
// `architect.capabilities` and `workers.*.claim.capabilities` — are one field, and the fixture
// realises it wherever it carries one. The walk reads declared json tags (walkDeclaredType), so
// a hand-written marshaller's shadow struct declares the same set as the type it shadows, and
// the unexported flags the shaping sets are no json fields of any type and are walked by
// nothing (walkDeclaredType names them). What they do to a body is held all the same, by the
// records: the stand-ins PullRequestView.fixAttemptsShown and Settings.maxFixAttemptsShown put
// `fixAttempts` and `max_fix_attempts` into the records below 59, CheckView.roleHidden takes
// `check.role` out of the records below 54, and PhaseView.passHidden takes each worker's `pass`
// out of the records below 86.
func TestEveryDeclaredFieldOfAnAnswerIsRealisedByItsFixture(t *testing.T) {
	fixtures := answerFixtures(t)
	paths := map[answerField]string{}
	declared := map[answerField]bool{}
	realised := map[answerField]bool{}
	for _, answer := range Answers() {
		fixture := fixtures[answer.ID]
		if len(fixture.roots) == 0 {
			continue
		}
		shape := fixture.shape(t)
		for path, field := range shape.paths {
			key := answerField{answer: answer.ID, field: field}
			declared[key] = true
			if held, seen := paths[key]; !seen || len(path) < len(held) {
				paths[key] = path
			}
		}
		bodyPaths, _ := collectedShape(t, fixture.marshalled(t, answer.ID), shape, nil)
		for path := range bodyPaths {
			if field, isDeclared := shape.paths[path]; isDeclared {
				realised[answerField{answer: answer.ID, field: field}] = true
			}
		}
	}
	if len(declared) == 0 {
		t.Fatal("the walk declared no field at all; this proves nothing")
	}

	exclusions := maps.Clone(excludedDeclaredFields)
	for _, rows := range entriesTestRows() {
		maps.Copy(exclusions, rows.exclusions)
	}
	for _, key := range sortedAnswerFields(declared) {
		if realised[key] {
			continue
		}
		if reason, excluded := exclusions[key]; excluded {
			t.Logf("the %s answer declares %s (`%s`) and no fixture realises it: %s", key.answer, key.field, paths[key], reason)
			continue
		}
		t.Errorf("the %s answer declares %s and no fixture body realises it (`%s`): give the fixture a value for it, so the bodies every record is taken from carry every field the daemon can write, and a key a later reader types is one they already carry, rather than leaving the field out of the walk",
			key.answer, key.field, paths[key])
	}
	for _, key := range sortedAnswerFields(exclusions) {
		if !declared[key] {
			t.Errorf("an exclusion names %s of the %s answer and the walk declares no such field: the field is gone or renamed, so the exclusion goes with it",
				key.field, key.answer)
		}
		if realised[key] {
			t.Errorf("an exclusion names %s of the %s answer and a fixture realises it: the exclusion is dead and hides the next field that is not realised",
				key.field, key.answer)
		}
	}
}

// The census of the enumerated fields: every key path answers.go's EnumeratedFields declares is
// carried by some fixture body of its answer, and so is every value the table declares above the
// floor, at its own key path. The value comparison (shapeProblems) reads only the values the
// served bodies carry. A value no fixture body carries is held to no record, so a word served to
// a contract that does not admit it passes the gate. A key path no body carries is in no record
// at all, so neither the key comparison nor the value comparison reads it. The architect's
// `failure.cause`, `pendingCause` and `pendingTask.phase` were three such paths until
// stateCarryingEveryDeclaredValue gave the architect's view a failure and a held task.
//
// A value at the floor is not asked for. Every contract the records hold admits it, so no
// comparison can find it unadmitted.
func TestEveryDeclaredValueAndKeyPathIsCarriedByAFixtureBody(t *testing.T) {
	fixtures := answerFixtures(t)
	carriedPaths := map[AnswerID]map[string]bool{}
	carriedValues := map[AnswerID]map[string]map[string]bool{}
	for _, answer := range Answers() {
		fixture := fixtures[answer.ID]
		if len(fixture.roots) == 0 {
			continue
		}
		carriedPaths[answer.ID], carriedValues[answer.ID] = collectedShape(t, fixture.marshalled(t, answer.ID),
			fixture.shape(t), enumeratedPathsOf(EnumeratedFields(), answer.ID))
	}

	asked := 0
	for _, field := range EnumeratedFields() {
		if !carriedPaths[field.Answer][field.KeyPath] {
			t.Errorf("the %s answer: answers.go's EnumeratedFields declares `%s`, and no fixture body carries that key path, so no record describes it and the value comparison reads no value there. Give a fixture body of the answer (answerFixtures) a value at that key path.",
				field.Answer, field.KeyPath)
		}
		for _, value := range field.Values {
			if value.Since <= ServingFloor {
				continue
			}
			asked++
			if carriedValues[field.Answer][field.KeyPath][value.Value] {
				continue
			}
			t.Errorf("the %s answer: answers.go's EnumeratedFields declares `%s` at `%s`, arriving at %d, and no fixture body carries that value there, so the value comparison never holds it to the records of the contracts below %d. Give a fixture body of the answer (answerFixtures) that value at that key path.",
				field.Answer, value.Value, field.KeyPath, value.Since, value.Since)
		}
	}
	if asked == 0 {
		t.Fatal("answers.go's EnumeratedFields declares no value above the floor; this proves nothing")
	}
}

func sortedAnswerFields[V any](fields map[answerField]V) []answerField {
	sorted := slices.Collect(maps.Keys(fields))
	slices.SortFunc(sorted, func(a, b answerField) int {
		if a.answer != b.answer {
			return strings.Compare(string(a.answer), string(b.answer))
		}
		return strings.Compare(a.field.String(), b.field.String())
	})
	return sorted
}
