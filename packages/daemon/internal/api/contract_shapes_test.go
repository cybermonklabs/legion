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
		Settings:  SettingsOf(apifixture.LoadSettings(t, shapeSettingsFile+"role_types: [security]\nmodels: [checker-model]\n")),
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
	whyWords := []WhyState{"claim_stopped", WhyWaiting, WhyBlocked, WhyUnlisted}
	groupWords := []string{config.MemoryVariantMemory, config.MemoryVariantNone}
	modeWords := []config.ExperimentMode{config.ExperimentOff, config.ExperimentOn, config.ExperimentRandom}
	heldWords := []record.HeldReason{record.HeldTreeClosed, record.HeldTreeParked, record.HeldLabelOff,
		record.HeldAncestry, record.HeldRootAwaitingPerson, record.HeldAwaitingChildren, record.HeldDesignGate,
		record.HeldDispatchBlocker, record.HeldChildrenFirst, "accepted_ancestor", heldChildrenBeforeRetro,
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
		AnswerGrant: {roots: typesOf(GrantResponse{}), bodies: []any{GrantResponse{
			GrantID: "grant-for-one-command", ExpiresAt: "2026-09-23T12:01:00Z",
		}}},
		AnswerHandoffComplete: {roots: typesOf(HandoffCompleteResponse{}), bodies: []any{HandoffCompleteResponse{}}},
		AnswerEmptyObject: {
			roots: typesOf(EmptyResponse{}, IssueStatusResponse{}, GateRegisterResponse{},
				PhaseBackwardResponse{}, SignOffResponse{}),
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

func answerRetired(answer Answer) bool {
	removed := RemovedRoutes()
	return len(answer.Routes) > 0 && !slices.ContainsFunc(answer.Routes, func(route string) bool {
		_, gone := removed[route]
		return !gone
	})
}

func TestAnAnswerIsRetiredOnceEveryRouteThatWritesItIsRemoved(t *testing.T) {
	const removed, live = "POST /legion/v1/claims/release-records", "POST /legion/v1/grants"
	for _, tc := range []struct {
		name    string
		answer  Answer
		retired bool
	}{
		{"every route removed", Answer{ID: "every-route-removed", Routes: []string{removed, "POST /legion/v1/children/park"}}, true},
		{"a route left", Answer{ID: "a-route-left", Routes: []string{removed, live}}, false},
		{"no route of its own", Answer{ID: AnswerRefusal, Routes: []string{}}, false},
	} {
		if got := answerRetired(tc.answer); got != tc.retired {
			t.Errorf("%s: answerRetired = %t, want %t", tc.name, got, tc.retired)
		}
	}
	for _, answer := range Answers() {
		if got, want := answerRetired(answer), answer.ID == AnswerReleaseRecords; got != want {
			t.Errorf("the %s answer (routes %v) is retired: %t, want %t", answer.ID, answer.Routes, got, want)
		}
	}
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
			if answer.Since > contract || answerRetired(answer) {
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

func recordsByKey(records []contractShape) map[shapeKey]contractShape {
	byKey := make(map[shapeKey]contractShape, len(records))
	for _, record := range records {
		byKey[shapeKey{contract: record.Contract, answer: record.Answer}] = record
	}
	return byKey
}

func TestEveryAnswerAtEveryContractIsTheShapeItsRecordDescribes(t *testing.T) {
	t.Parallel()
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	shapeGate(t)
}

func shapeGate(t *testing.T) {
	t.Helper()
	records := recordsByKey(shapeRecordsOfBuild(t))
	retired := retirementsOfBuild(t)
	for _, caller := range callerKinds {
		t.Run(caller.name, func(t *testing.T) {
			served := servedShapes(t, caller)
			for _, contract := range SupportedContracts() {
				if !caller.reaches(contract) {
					continue
				}
				for _, answer := range Answers() {
					if answer.Since > contract || answerRetired(answer) {
						continue
					}
					key := shapeKey{contract: contract, answer: answer.ID}
					record, recorded := records[key]
					if !recorded {
						t.Errorf("contract %d: the %s answer has no record", contract, answer.ID)
						continue
					}
					for _, problem := range shapeProblems(key, served[key], record, retired) {
						t.Error(problem)
					}
				}
			}
		})
	}
}

const anEntryRecordsIt = "A change of what the daemon serves is a new entry (scripts/daemon-contract-entry.sh), whose fixture `go test ./internal/api/ -update` writes from what the daemon serves at the entry's number (`-update-entry=<id>` writes it again); the records of the contracts below it stay as they are."

const schemaKeyPathsFixture = "schema-required-key-paths.json"

// retirements holds what the build records of a key path that a contract's record names and the
// daemon no longer serves: the first numbered entry that records its removal, and the key paths
// the schema a reader installs requires of each answer. Every key a frozen contract's record
// names is still served to a reader at that contract, unless a later entry records that key's
// removal and that reader's own schema can read a body without it.
type retirements struct {
	removedAt map[AnswerID]map[string]int
	required  map[AnswerID]map[string]bool
}

// stillServed says why the key path is still owed to a reader at the contract, or "" where its
// retirement is recorded and no reader needs it.
func (r retirements) stillServed(answer AnswerID, path string, contract int) string {
	at, recorded := r.removedAt[answer][path]
	if !recorded || at <= contract {
		return fmt.Sprintf("no entry above contract %d records the removal of this key", contract)
	}
	required, read := r.required[answer]
	switch {
	case !read:
		return fmt.Sprintf("entry %d records the removal of this key, and %s names no required key path for the %s answer, so nothing says a reader at this contract parses a body without it",
			at, schemaKeyPathsFixture, answer)
	case required[path]:
		return fmt.Sprintf("entry %d records the removal of this key, and %s says the schema a reader installs requires `%s`, so a body without it does not parse",
			at, schemaKeyPathsFixture, path)
	}
	return ""
}

func retirementsOfBuild(t *testing.T) retirements {
	t.Helper()
	return retirements{removedAt: recordedRemovals(t), required: requiredKeyPathsOfAnswers(t)}
}

// requiredKeyPathsOfAnswers reads the key paths the installed schema requires of each answer,
// which packages/contracts writes from its own schemas.
func requiredKeyPathsOfAnswers(t *testing.T) map[AnswerID]map[string]bool {
	t.Helper()
	encoded, err := os.ReadFile(apifixture.Path(schemaKeyPathsFixture))
	if err != nil {
		t.Fatalf("read %s: %v. It holds the key paths the schema a reader installs requires of each answer, and `bun run gen:daemon-key-paths`, run in packages/contracts, writes it from those schemas",
			schemaKeyPathsFixture, err)
	}
	var record struct {
		Answers map[AnswerID][]string `json:"answers"`
	}
	if err := json.Unmarshal(encoded, &record); err != nil {
		t.Fatalf("decode %s: %v", schemaKeyPathsFixture, err)
	}
	if len(record.Answers) == 0 {
		t.Fatalf("%s names no answer: `bun run gen:daemon-key-paths`, run in packages/contracts, writes it from this package's schemas", schemaKeyPathsFixture)
	}
	required := make(map[AnswerID]map[string]bool, len(record.Answers))
	for answer, paths := range record.Answers {
		required[answer] = setOf(paths)
	}
	return required
}

func shapeProblems(key shapeKey, served answerShape, record contractShape, retired retirements) []string {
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
	ownRow := key.answer == AnswerRefusal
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
		if carried[path] || underEmptyArrayStandIn(path, carried) {
			continue
		}
		if _, optional := optionalKeysNoLongerWritten[answerKeyPath{answer: key.answer, path: path}]; optional {
			continue
		}
		owed := retired.stillServed(key.answer, path, key.contract)
		if owed == "" {
			continue
		}
		advice := fmt.Sprintf("Serve the key to this contract with a stand-in (shaping.go's withFixAttempts is one), or record its removal in a new entry once no reader needs it: a reader at %d may require the key, and the removed-key half of the serving rule stands for good.",
			key.contract)
		if !shaped && !ownRow {
			advice = fmt.Sprintf("Serve the key to this contract with a stand-in: a reader at %d may require the key, and the removed-key half of the serving rule stands for good. %s",
				key.contract, unshapedServingDown("stand-in", key.answer))
		}
		problems = append(problems, fmt.Sprintf(
			"contract %d, the %s answer: the body lacks `%s` and the contract describes it (%s). %s %s",
			key.contract, key.answer, path, owed, advice, anEntryRecordsIt))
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

var emptyArrayStandIns = []string{"strandedClaims"}

func underEmptyArrayStandIn(path string, carried map[string]bool) bool {
	for _, key := range emptyArrayStandIns {
		if carried[key] && strings.HasPrefix(path, key+".*") {
			return true
		}
	}
	return false
}

type answerKeyPath struct {
	answer AnswerID
	path   string
}

var optionalKeysNoLongerWritten = map[answerKeyPath]string{
	{answer: AnswerRefusal, path: "setting"}: "idle-release-removed (20261225163405): only a PAUSE_UNAVAILABLE refusal for a configuration named " +
		"a setting, every other refusal of every contract since pauseContract left the key out, and no daemon refuses a pause for a configuration now",
	{answer: AnswerAgentAction, path: "suspendedBy"}: "claim-suspension-removed (20261225163407): no claim is suspended; every reader since " +
		"agentActionsContract takes the key as optional (legionSuspendedBy.optional() in pi-legion v25.5.0's contracts)",
	{answer: AnswerAgentAction, path: "suspensionHeld"}: "claim-suspension-removed (20261225163407): no suspension is held; every reader since " +
		"agentActionsContract takes the key as optional (z.literal(true).optional())",
	{answer: AnswerAgentAction, path: "suspensionHeldBy"}: "claim-suspension-removed (20261225163407): no suspension is held; every reader since " +
		"agentActionsContract takes the key as optional",
	{answer: AnswerRefusal, path: "heldPods"}:            heldPodsNoLongerWritten,
	{answer: AnswerRefusal, path: "heldPods.*"}:          heldPodsNoLongerWritten,
	{answer: AnswerRefusal, path: "heldPods.*.issue"}:    heldPodsNoLongerWritten,
	{answer: AnswerRefusal, path: "heldPods.*.pause"}:    heldPodsNoLongerWritten,
	{answer: AnswerRefusal, path: "heldPods.*.heldAt"}:   heldPodsNoLongerWritten,
	{answer: AnswerRefusal, path: "heldPods.*.claims"}:   heldPodsNoLongerWritten,
	{answer: AnswerRefusal, path: "heldPods.*.claims.*"}: heldPodsNoLongerWritten,
}

const heldPodsNoLongerWritten = "idle-release-removed (20261225163405): no pause holds a pod after the project's resume, so no " +
	"refusal names a held pod; only a project release's PROJECT_PAUSED refusal while a pod was held ever carried the key " +
	"(api.PauseFailure's `heldPods,omitempty`), and every reader since projectReleaseContract takes it as optional " +
	"(heldPods: z.array(legionPauseHeldPod).optional() in the contracts' LegionPauseFailureResponse; the daemon client " +
	"reads a refusal's code and sentence alone)"

func TestEveryOptionalKeyNoLongerWrittenIsDescribedAndUnwritten(t *testing.T) {
	records := shapeRecordsOfBuild(t)
	served := servedShapes(t, callerKinds[0])
	for exempt := range optionalKeysNoLongerWritten {
		described := false
		for _, record := range records {
			if record.Answer == exempt.answer && slices.Contains(record.KeyPaths, exempt.path) {
				described = true
				break
			}
		}
		if !described {
			t.Errorf("optionalKeysNoLongerWritten names `%s` of the %s answer, which no record describes", exempt.path, exempt.answer)
		}
		for key, shape := range served {
			if key.answer == exempt.answer && slices.Contains(shape.paths, exempt.path) {
				t.Errorf("optionalKeysNoLongerWritten names `%s` of the %s answer, which a body served at contract %d carries", exempt.path, exempt.answer, key.contract)
			}
		}
	}
}

func unshapedServingDown(kind string, id AnswerID) string {
	return fmt.Sprintf(
		"A %s reaches the %s answer only once placedByPod (shaping.go) returns true for it, so writeAnswer places its caller by its pod and carriedShapes places its bodies with the pod's claims. shapeAnswer then needs a row of its own for the %s answer to write the %s in, where today that answer shares the identity row (shaping.go).",
		kind, id, id, kind)
}

func TestAKeyOfAFrozenRecordGoesUnservedOnlyWhereAnEntryRecordsItAndTheSchemaReadsWithoutIt(t *testing.T) {
	t.Parallel()
	const gone = "issues.*.waitingLine.priority"
	at := shapeKey{contract: LastNumberedContract, answer: AnswerState}
	record := contractShape{Contract: at.contract, Answer: at.answer, KeyPaths: []string{gone}, Domains: map[string][]string{}}
	served := answerShape{paths: []string{}, values: map[string][]string{}}
	build := retirementsOfBuild(t)
	removedAt, recorded := build.removedAt[AnswerState][gone]
	switch {
	case !recorded:
		t.Fatalf("no entry records the removal of `%s` from the %s answer, so the cases below prove nothing", gone, AnswerState)
	case removedAt <= at.contract:
		t.Fatalf("entry %d records the removal of `%s` at or below contract %d", removedAt, gone, at.contract)
	case build.required[AnswerState][gone]:
		t.Fatalf("%s says the installed schema requires `%s`, so the quiet case below proves nothing", schemaKeyPathsFixture, gone)
	}
	planted := func(change func(fault retirements)) retirements {
		fault := retirements{removedAt: map[AnswerID]map[string]int{}, required: map[AnswerID]map[string]bool{}}
		for answer, paths := range build.removedAt {
			fault.removedAt[answer] = maps.Clone(paths)
		}
		for answer, paths := range build.required {
			fault.required[answer] = maps.Clone(paths)
		}
		change(fault)
		return fault
	}
	for _, fault := range []struct {
		name    string
		retired retirements
		refusal string
	}{
		{
			name:    "no entry records the removal",
			retired: planted(func(fault retirements) { delete(fault.removedAt[AnswerState], gone) }),
			refusal: "no entry above contract",
		},
		{
			name:    "the installed schema requires the key",
			retired: planted(func(fault retirements) { fault.required[AnswerState][gone] = true }),
			refusal: "the schema a reader installs requires",
		},
		{
			name: "the removal is recorded for another answer",
			retired: planted(func(fault retirements) {
				delete(fault.removedAt[AnswerState], gone)
				fault.removedAt[AnswerIssueRecord] = map[string]int{gone: removedAt}
			}),
			refusal: "no entry above contract",
		},
		{name: "the removal is recorded and no reader requires the key"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			retired := fault.retired
			if fault.refusal == "" {
				retired = build
			}
			problems := shapeProblems(at, served, record, retired)
			if fault.refusal == "" {
				if len(problems) > 0 {
					t.Errorf("the gate refuses a recorded retirement that no reader's schema requires: %v", problems)
				}
				return
			}
			if len(problems) != 1 {
				t.Fatalf("the gate gives %d problems, want the one that names `%s`: %v", len(problems), gone, problems)
			}
			if !strings.Contains(problems[0], gone) || !strings.Contains(problems[0], fault.refusal) {
				t.Errorf("the refusal %q does not name `%s` and %q", problems[0], gone, fault.refusal)
			}
		})
	}
}

type answerField struct {
	answer AnswerID
	field  declaredField
}

var excludedDeclaredFields = map[answerField]string{
	{answer: AnswerState, field: declaredField{typ: "api.DeploySettings", name: "repo"}}:      deploysNeverFilled,
	{answer: AnswerState, field: declaredField{typ: "api.DeploySettings", name: "workflow"}}:  deploysNeverFilled,
	{answer: AnswerState, field: declaredField{typ: "api.DeploySettings", name: "step"}}:      deploysNeverFilled,
	{answer: AnswerProjectPause, field: declaredField{typ: "api.PauseView", name: "endedAt"}}: pauseNeverEnded,
	{answer: AnswerProjectPause, field: declaredField{typ: "api.PauseView", name: "endedBy"}}: pauseNeverEnded,
}

const pauseNeverEnded = "the pause the route answers is the one it began, which no resume has ended, so no body of the answer carries an end (pauseProject)"

const deploysNeverFilled = "the daemon holds no deploy since contract 54, so `settings.projects.<KEY>.deploys` is `[]` on every body it writes (SettingsOf) and no entry of it can be realised"

func TestEveryDeclaredFieldOfAnAnswerIsRealisedByItsFixture(t *testing.T) {
	t.Parallel()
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

func TestEveryDeclaredValueAndKeyPathIsCarriedByAFixtureBody(t *testing.T) {
	t.Parallel()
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
		if _, gone := keyPathsNoLongerWritten[field.KeyPath]; gone {
			if carriedPaths[field.Answer][field.KeyPath] {
				t.Errorf("the %s answer: a fixture body carries `%s`, which keyPathsNoLongerWritten says no body carries: the exemption is dead", field.Answer, field.KeyPath)
			}
			continue
		}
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
	declared := map[string]bool{}
	for _, field := range EnumeratedFields() {
		declared[field.KeyPath] = true
	}
	for path := range keyPathsNoLongerWritten {
		if !declared[path] {
			t.Errorf("keyPathsNoLongerWritten names `%s`, which answers.go's EnumeratedFields does not declare: the exemption goes with the row", path)
		}
	}
}

var keyPathsNoLongerWritten = map[string]string{
	"strandedClaims.*.role":  "claim-suspension-removed (20261225163407)",
	"strandedClaims.*.state": "claim-suspension-removed (20261225163407)",
	"suspendedBy":            "claim-suspension-removed (20261225163407)",
	"suspensionHeldBy":       "claim-suspension-removed (20261225163407)",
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
