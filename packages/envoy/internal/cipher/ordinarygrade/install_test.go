package ordinarygrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	installTestUUID          = "0123456789abcdef0123456789abcdef"
	installTestMakerRequest  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	installTestProtectedPath = "example/project/.github/workflows/protected.yaml"
	installTestProtectedRef  = "refs/tags/grading"
	// installTestLauncher is the GitHub account that the policy names as the shared launcher.
	installTestLauncher = 31
	// installTestOtherActor is the GitHub account that GitHub names for the other modes' pushes.
	installTestOtherActor = 77
)

type installTestSources struct {
	want   InstallRequest
	event  InstallEvent
	caller InstallCaller
	run    InstallRun
	prior  InstallAdmission
	calls  []string
	// placement is the activity that a later event read answers; nil answers event again.
	placement *InstallEvent
	// fail makes the named read ("event", "caller", "run", or "placement" for a later event read)
	// fail with that error.
	fail map[string]error
}

func (s *installTestSources) ReadInstallEvent(_ context.Context, req InstallRequest) (InstallEvent, error) {
	again := strings.Contains(strings.Join(s.calls, ","), "event")
	s.calls = append(s.calls, "event")
	if req.RepositoryID != s.want.RepositoryID || req.Ref != s.want.Ref || req.Push.EventID != s.want.Push.EventID {
		return InstallEvent{}, errors.New("unexpected event coordinates")
	}
	if err := s.fail["event"]; err != nil {
		return InstallEvent{}, err
	}
	if again && s.fail["placement"] != nil {
		return InstallEvent{}, s.fail["placement"]
	}
	if again && s.placement != nil {
		return *s.placement, nil
	}
	return s.event, nil
}

func (s *installTestSources) ReadInstallCaller(_ context.Context, req InstallRequest) (InstallCaller, error) {
	s.calls = append(s.calls, "caller")
	if req.RepositoryID != s.want.RepositoryID || req.Ref != s.want.Ref || req.Push.After != s.want.Push.After ||
		req.CallerPath != s.want.CallerPath {
		return InstallCaller{}, errors.New("unexpected caller coordinates")
	}
	if err := s.fail["caller"]; err != nil {
		return InstallCaller{}, err
	}
	return s.caller, nil
}

func (s *installTestSources) ReadInstallRun(_ context.Context, req InstallRequest) (InstallRun, error) {
	s.calls = append(s.calls, "run")
	if req.RepositoryID != s.want.RepositoryID || req.CreationRunID != s.want.CreationRunID ||
		req.CreationRunAttempt != s.want.CreationRunAttempt {
		return InstallRun{}, errors.New("unexpected run coordinates")
	}
	if err := s.fail["run"]; err != nil {
		return InstallRun{}, err
	}
	return s.run, nil
}

func (s *installTestSources) ClaimOrdinaryGradeInstall(_ context.Context, claim InstallClaim) (InstallAdmission, error) {
	s.calls = append(s.calls, "claim")
	if s.prior.AdmissionID == "" {
		s.prior = InstallAdmission{AdmissionID: "fixture-admission", InstallClaim: claim}
	}
	if s.prior.InstallClaim != claim {
		return InstallAdmission{}, ErrInstallUnverified
	}
	return s.prior, nil
}

func installTestFixture(mode InstallMode) (*InstallEngine, *installTestSources, InstallActor, InstallRequest) {
	now := time.Date(2025, time.January, 15, 2, 0, 0, 0, time.UTC)
	actor := InstallActor{Kind: "session", Issuer: "issuer.example", Subject: "installer", SessionID: "example-session"}
	req := InstallRequest{
		InstallIdentity: InstallIdentity{ExperimentID: "example-run", MLflowExperimentID: 20, RunUUID: installTestUUID,
			Repository: "example/experiment", RepositoryID: 21, Ref: "refs/heads/main", Start: strings.Repeat("a", 40)},
		InstallPins: InstallPins{Release: "example-v1", ReleaseWrapper: strings.Repeat("c", 40), ReleaseCommit: strings.Repeat("d", 40),
			GradingImage: "registry.example/example/grade@sha256:" + strings.Repeat("e", 64), WorkflowSHA: strings.Repeat("f", 40),
			CallerPath: ".github/workflows/example.yaml", CallerBlob: strings.Repeat("1", 40)},
		Mode: mode,
		Push: InstallPush{Before: strings.Repeat("2", 40), After: strings.Repeat("b", 40), EventID: 22,
			Timestamp: now.Add(-time.Minute).Format(time.RFC3339Nano)},
	}
	eventType, eventActor := "push", int64(installTestOtherActor)
	switch mode {
	case InstallDedicatedLaunch:
		req.MakerRequestID, req.MakerRunID = installTestMakerRequest, 13
		req.Push.Before = strings.Repeat("0", 40)
		eventType = "branch_creation"
	case InstallSharedLaunch:
		req.Repository = "example/shared"
		req.Push.Before = strings.Repeat("0", 40)
		req.Ref = "refs/heads/runs/example-run/progress"
		req.Start = req.Push.After
		req.CreationRunID, req.CreationRunAttempt = 26, 1
		eventType, eventActor = "branch_creation", installTestLauncher
	case InstallPodMigration, InstallOwnerMigration:
		req.OperationID = "operation-1"
	}
	s := &installTestSources{
		want: req,
		event: InstallEvent{Ref: req.Ref, Push: req.Push, Type: eventType, ActorID: eventActor,
			Activity: []InstallActivity{{Ref: req.Ref, Type: eventType, InstallPush: req.Push}}},
		caller: InstallCaller{Path: req.CallerPath, Blob: req.CallerBlob, WorkflowID: 25},
		run: InstallRun{ID: 26, Attempt: 1, RepositoryID: 21, HeadRepositoryID: 21, WorkflowID: 25, Event: "push",
			HeadBranch: "runs/example-run/progress", HeadSHA: req.Push.After, Created: installTestAt(5)},
	}
	engine := &InstallEngine{
		Policy: InstallPolicy{Allows: func(InstallActor, InstallRequest) bool { return true }, GitHubInstallationID: 24,
			ProtectedWorkflow: installTestProtectedPath, ProtectedWorkflowRef: installTestProtectedRef,
			SharedRepository: "Example/Shared", SharedLauncherActorID: installTestLauncher},
		GitHub: s, Store: s, Now: func() time.Time { return now },
	}
	return engine, s, actor, req
}

// installTestAt is the GitHub time seconds after the fixture's push.
func installTestAt(seconds int) string {
	return time.Date(2025, time.January, 15, 1, 59, seconds, 0, time.UTC).Format(time.RFC3339)
}

// installTestRow is a row of the shared fixture's progress ref's activity, seconds after the
// fixture's push, of the type its transition has: a branch creation from all zeros, a branch
// deletion to all zeros, and a push otherwise.
func installTestRow(id int64, before, after string, seconds int) InstallActivity {
	kind, zero := "push", strings.Repeat("0", 40)
	switch {
	case before == zero:
		kind = "branch_creation"
	case after == zero:
		kind = "branch_deletion"
	}
	return InstallActivity{Ref: "refs/heads/runs/example-run/progress", Type: kind,
		InstallPush: InstallPush{EventID: id, Before: before, After: after, Timestamp: installTestAt(seconds)}}
}

// The refusals that every mode shares: GitHub's push or caller differs from the request.
var installTestUnverified = []struct {
	name   string
	change func(*installTestSources)
	calls  string
}{
	{"another ref", func(s *installTestSources) { s.event.Ref = "refs/heads/sibling" }, "event"},
	{"another push id", func(s *installTestSources) { s.event.Push.EventID++ }, "event"},
	{"another push before", func(s *installTestSources) { s.event.Push.Before = strings.Repeat("3", 40) }, "event"},
	{"another push after", func(s *installTestSources) { s.event.Push.After = strings.Repeat("3", 40) }, "event"},
	{"another push time", func(s *installTestSources) { s.event.Push.Timestamp = "2025-01-15T01:59:01Z" }, "event"},
	{"another caller path", func(s *installTestSources) { s.caller.Path = ".github/workflows/other.yaml" }, "event,caller"},
	{"another caller blob", func(s *installTestSources) { s.caller.Blob = strings.Repeat("5", 40) }, "event,caller"},
	{"no caller workflow", func(s *installTestSources) { s.caller.WorkflowID = 0 }, "event,caller"},
}

func TestInstallDedicatedLaunchRequiresExactBranchCreationAndCaller(t *testing.T) {
	t.Parallel()
	cases := append([]struct {
		name   string
		change func(*installTestSources)
		calls  string
	}{
		{"valid", nil, "event,caller,claim"},
		{"push is not branch creation", func(s *installTestSources) { s.event.Type = "push" }, "event"},
	}, installTestUnverified...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallDedicatedLaunch)
			if tc.change != nil {
				tc.change(s)
			}
			got, err := engine.Admit(t.Context(), actor, req)
			if tc.change == nil {
				if err != nil || got.AdmissionID != "fixture-admission" || got.Install.WorkflowID != 25 ||
					got.Install.InstallRequest != req || got.EventType != "branch_creation" || got.InstallationID != 24 ||
					got.ProtectedWorkflow != installTestProtectedPath || got.ProtectedWorkflowRef != installTestProtectedRef ||
					got.Install.LauncherActorID != 0 {
					t.Fatalf("admit dedicated launch = %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
				t.Fatalf("crossed dedicated launch = %+v, %v", got, err)
			}
			if calls := strings.Join(s.calls, ","); calls != tc.calls {
				t.Fatalf("dedicated evidence sequence = %s, want %s", calls, tc.calls)
			}
		})
	}
}

// A shared launch is admitted only when GitHub shows each of its facts: the branch creation
// activity, created by the configured launcher's account, in the configured shared repository, on
// the experiment's progress ref, at the run's start, and the caller's workflow run that GitHub
// started for that push, at the attempt the installer names, which the ref's activity, read again
// after the run, places at that push. Each case removes one fact, and the broker refuses it and
// stores nothing. A fact of the request or the configuration is refused before any GitHub read.
func TestInstallSharedLaunchRequiresEachGitHubFact(t *testing.T) {
	t.Parallel()
	type change = func(*InstallEngine, *installTestSources, *InstallRequest)
	cases := []struct {
		name   string
		change change
		calls  string
	}{
		{"valid", nil, "event,caller,run,event,claim"},
		{"activity is a push, not the branch creation", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.event.Type = "push" }, "event"},
		{"another account created the branch", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) {
			s.event.ActorID = installTestOtherActor
		}, "event"},
		{"GitHub names no account for the branch creation", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.event.ActorID = 0 }, "event"},
		{"no launcher account is configured", func(e *InstallEngine, _ *installTestSources, _ *InstallRequest) { e.Policy.SharedLauncherActorID = 0 }, ""},
		{"no launcher account is configured and GitHub names none", func(e *InstallEngine, s *installTestSources, _ *InstallRequest) {
			e.Policy.SharedLauncherActorID, s.event.ActorID = 0, 0
		}, ""},
		{"repository is not the shared repository", func(e *InstallEngine, _ *installTestSources, _ *InstallRequest) {
			e.Policy.SharedRepository = "example/other"
		}, ""},
		{"no shared repository is configured", func(e *InstallEngine, _ *installTestSources, _ *InstallRequest) { e.Policy.SharedRepository = "" }, ""},
		{"ref is not the experiment's progress ref", func(_ *InstallEngine, _ *installTestSources, req *InstallRequest) {
			req.Ref = "refs/heads/runs/another-run/progress"
		}, ""},
		{"creation commit is not the run's start", func(_ *InstallEngine, _ *installTestSources, req *InstallRequest) {
			req.Start = strings.Repeat("a", 40)
		}, ""},
		{"run of another ID", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.run.ID = 27 }, "event,caller,run"},
		{"run at another attempt", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.run.Attempt = 2 }, "event,caller,run"},
		{"run at another commit", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) {
			s.run.HeadSHA = strings.Repeat("3", 40)
		}, "event,caller,run"},
		{"run on another branch", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) {
			s.run.HeadBranch = "runs/another-run/progress"
		}, "event,caller,run"},
		{"run in another repository", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.run.RepositoryID = 99 }, "event,caller,run"},
		{"run of a push from another repository", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.run.HeadRepositoryID = 99 }, "event,caller,run"},
		{"run of another workflow", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.run.WorkflowID = 99 }, "event,caller,run"},
		{"run that no push started", func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { s.run.Event = "workflow_dispatch" }, "event,caller,run"},
	}
	for _, shared := range installTestUnverified {
		cases = append(cases, struct {
			name   string
			change change
			calls  string
		}{shared.name, func(_ *InstallEngine, s *installTestSources, _ *InstallRequest) { shared.change(s) }, shared.calls})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallSharedLaunch)
			if tc.change != nil {
				tc.change(engine, s, &req)
			}
			got, err := engine.Admit(t.Context(), actor, req)
			if tc.change == nil {
				if err != nil || got.AdmissionID != "fixture-admission" || got.Install.InstallRequest != req ||
					got.Install.WorkflowID != 25 || got.Install.LauncherActorID != installTestLauncher ||
					got.EventType != "branch_creation" || got.InstallationID != 24 || got.Actor != actor {
					t.Fatalf("admit shared launch = %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
				t.Fatalf("shared launch without its fact = %+v, %v; want ErrInstallUnverified and no claim", got, err)
			}
			if calls := strings.Join(s.calls, ","); calls != tc.calls {
				t.Fatalf("shared evidence sequence = %s, want %s", calls, tc.calls)
			}
		})
	}
}

// The ref's activity that GitHub lists after the run read must place the run at the branch
// creation alone: GitHub created the run no earlier than the creation and no later than the ref's
// next activity, and no other push of the commit could hold it. A run of an earlier push of the
// commit, or of a later creation after the branch was deleted, is refused. The rows must first
// pass the forward path's checks of one history of the ref: each row is of the ref, has a
// positive activity ID, a known type that its transition has, commits of 40 hexadecimal digits
// and a time, no activity ID repeats, no row is newer than the row above it, each row's before is
// the after of the row below it, and the rows of one timestamp allow no other order. When GitHub
// links older rows, a row older than the creation must be listed, or the rows of the creation's
// timestamp may go on where the broker did not read.
func TestInstallSharedLaunchPlacesItsRunAtTheBranchCreation(t *testing.T) {
	t.Parallel()
	zero, head, other := strings.Repeat("0", 40), strings.Repeat("b", 40), strings.Repeat("4", 40)
	creation := installTestRow(22, zero, head, 0)
	below := installTestRow(21, other, zero, -30)
	sibling := installTestRow(23, head, other, 30)
	sibling.Ref = "refs/heads/runs/example-run/sibling"
	untimed := installTestRow(21, other, zero, 0)
	untimed.Timestamp = "not a time"
	unknown := installTestRow(23, head, other, 30)
	unknown.Type = "tag_push"
	misnamed := installTestRow(23, head, other, 30)
	misnamed.Type = "branch_creation"
	for _, tc := range []struct {
		name     string
		activity []InstallActivity
		more     bool
		created  string
		change   func(*InstallEvent)
		admitted bool
	}{
		{"the creation alone", []InstallActivity{creation}, false, installTestAt(5), nil, true},
		{"a run created in the creation's second", []InstallActivity{creation}, false, installTestAt(0), nil, true},
		{"a later push after GitHub created the run", []InstallActivity{installTestRow(23, head, other, 30), creation}, false, installTestAt(5), nil, true},
		{"older activity that GitHub links, below a listed row older than the creation",
			[]InstallActivity{creation, below}, true, installTestAt(5), nil, true},
		{"a run created in the creation's second, above a listed row older than the creation, while GitHub links older activity",
			[]InstallActivity{creation, below}, true, installTestAt(0), nil, true},
		{"older activity that GitHub links, with no listed row older than the creation",
			[]InstallActivity{creation}, true, installTestAt(5), nil, false},
		{"a later push in the creation's second, in the one order its transitions allow",
			[]InstallActivity{installTestRow(23, head, other, 0), creation}, false, installTestAt(0), nil, true},
		{"a run created before the creation", []InstallActivity{creation}, false, installTestAt(-1), nil, false},
		{"a run of an earlier push of the commit, before the branch was deleted",
			[]InstallActivity{creation, installTestRow(21, head, zero, -30), installTestRow(20, other, head, -60)}, false, installTestAt(-59), nil, false},
		{"a run of a later creation at the commit, after the branch was deleted",
			[]InstallActivity{installTestRow(24, zero, head, 10), installTestRow(23, head, zero, 8), creation}, false, installTestAt(12), nil, false},
		{"a force push back to the commit in the second GitHub created the run",
			[]InstallActivity{installTestRow(24, other, head, 10), installTestRow(23, head, other, 10), creation}, false, installTestAt(10), nil, false},
		{"a run created after the ref's next activity", []InstallActivity{installTestRow(23, head, other, 3), creation}, false, installTestAt(5), nil, false},
		{"a run that an older push GitHub did not list could hold", []InstallActivity{creation}, true, installTestAt(0), nil, false},
		{"activity out of time order", []InstallActivity{creation, installTestRow(21, other, zero, 10)}, false, installTestAt(5), nil, false},
		{"two creations and a deletion of the commit in one second",
			[]InstallActivity{creation, installTestRow(21, head, zero, 0), installTestRow(20, zero, head, 0)}, false, installTestAt(1), nil, false},
		{"a gap in the listed history", []InstallActivity{installTestRow(23, other, other, 30), creation}, false, installTestAt(5), nil, false},
		{"a second row with the creation's activity ID", []InstallActivity{installTestRow(22, head, other, 30), creation}, false, installTestAt(5), nil, false},
		{"a row of another ref", []InstallActivity{sibling, creation}, false, installTestAt(5), nil, false},
		{"a row whose time does not parse", []InstallActivity{creation, untimed}, false, installTestAt(5), nil, false},
		{"a row of an unknown activity type", []InstallActivity{unknown, creation}, false, installTestAt(5), nil, false},
		{"a row of a type its transition does not have", []InstallActivity{misnamed, creation}, false, installTestAt(5), nil, false},
		{"a row whose commit is not 40 hexadecimal digits",
			[]InstallActivity{installTestRow(23, head, "c0ffee", 30), creation}, false, installTestAt(5), nil, false},
		{"a row whose activity ID is not positive", []InstallActivity{installTestRow(0, head, other, 30), creation}, false, installTestAt(5), nil, false},
		{"no rows", nil, false, installTestAt(5), nil, false},
		{"a run time that does not parse", []InstallActivity{creation}, false, "", nil, false},
		{"no branch creation in the later activity", []InstallActivity{creation}, false, installTestAt(5), func(e *InstallEvent) { *e = InstallEvent{} }, false},
		{"another account in the later activity", []InstallActivity{creation}, false, installTestAt(5), func(e *InstallEvent) { e.ActorID = installTestOtherActor }, false},
		{"a push, not the branch creation, in the later activity", []InstallActivity{creation}, false, installTestAt(5), func(e *InstallEvent) { e.Type = "push" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallSharedLaunch)
			placement := s.event
			placement.Activity, placement.More = tc.activity, tc.more
			if tc.change != nil {
				tc.change(&placement)
			}
			s.placement, s.run.Created = &placement, tc.created
			got, err := engine.Admit(t.Context(), actor, req)
			calls := strings.Join(s.calls, ",")
			if tc.admitted && (err != nil || got.AdmissionID != "fixture-admission" || calls != "event,caller,run,event,claim") {
				t.Fatalf("placed shared launch = %+v, %v, calls %s; want admitted", got, err, calls)
			}
			if !tc.admitted && (!errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" || calls != "event,caller,run,event") {
				t.Fatalf("shared launch whose run is not placed = %+v, %v, calls %s; want ErrInstallUnverified and no claim", got, err, calls)
			}
		})
	}
}

// A shared launch's operation is its branch creation: an exact retry returns the stored
// admission, and the same branch creation with another run attempt is refused by the store.
func TestInstallSharedLaunchOperationIsItsBranchCreation(t *testing.T) {
	t.Parallel()
	engine, s, actor, req := installTestFixture(InstallSharedLaunch)
	if key := req.OperationKey(); key != "shared_launch:22" {
		t.Fatalf("shared launch operation key = %q, want shared_launch:22", key)
	}
	got, err := engine.Admit(t.Context(), actor, req)
	if err != nil {
		t.Fatal(err)
	}
	s.calls = nil
	if replay, err := engine.Admit(t.Context(), actor, req); err != nil || replay != got || strings.Join(s.calls, ",") != "event,caller,run,event,claim" {
		t.Fatalf("exact replay = %+v, %v, calls %v; want the same admission", replay, err, s.calls)
	}
	req.CreationRunAttempt, s.run.Attempt, s.want.CreationRunAttempt = 2, 2, 2
	if other, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) {
		t.Fatalf("the same branch creation with another run attempt = %+v, %v; want ErrInstallUnverified", other, err)
	}
}

// The other modes neither read the caller's run nor compare the branch creation's account: a
// dedicated launch and a migration are admitted with a broker that configures no shared launcher
// and from an activity that names no account. One that names a creation run is refused before any
// read. A migration in the shared repository is admitted, and a dedicated launch there is refused
// before any read.
func TestInstallOtherModesIgnoreTheSharedLauncher(t *testing.T) {
	t.Parallel()
	for _, mode := range []InstallMode{InstallDedicatedLaunch, InstallPodMigration, InstallOwnerMigration} {
		t.Run(string(mode), func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			engine.Policy.SharedLauncherActorID, engine.Policy.SharedRepository = 0, ""
			s.event.ActorID = 0
			got, err := engine.Admit(t.Context(), actor, req)
			if err != nil || got.Install.InstallRequest != req || got.Install.LauncherActorID != 0 {
				t.Fatalf("%s without a shared launcher = %+v, %v; want admitted", mode, got, err)
			}
			if calls := strings.Join(s.calls, ","); calls != "event,caller,claim" {
				t.Fatalf("%s evidence sequence = %s, want event,caller,claim", mode, calls)
			}
		})
		t.Run(string(mode)+" with a creation run", func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			req.CreationRunID, req.CreationRunAttempt = 26, 1
			if got, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) || len(s.calls) != 0 {
				t.Fatalf("%s naming a creation run = %+v, %v, calls %v; want ErrInstallUnverified before any read", mode, got, err, s.calls)
			}
		})
		t.Run(string(mode)+" in the shared repository", func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			engine.Policy.SharedRepository = "Example/Experiment"
			got, err := engine.Admit(t.Context(), actor, req)
			if mode == InstallDedicatedLaunch {
				if !errors.Is(err, ErrInstallUnverified) || len(s.calls) != 0 {
					t.Fatalf("dedicated launch in the shared repository = %+v, %v, calls %v; want ErrInstallUnverified before any read", got, err, s.calls)
				}
				return
			}
			if err != nil || got.Install.InstallRequest != req || strings.Join(s.calls, ",") != "event,caller,claim" {
				t.Fatalf("%s in the shared repository = %+v, %v, calls %v; want admitted", mode, got, err, s.calls)
			}
		})
	}
}

func TestInstallOutOfScopeNeverVerifies(t *testing.T) {
	t.Parallel()
	for _, mode := range []InstallMode{InstallSharedLaunch, InstallDedicatedLaunch, InstallPodMigration} {
		t.Run(string(mode), func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			engine.Policy.Allows = func(InstallActor, InstallRequest) bool { return false }
			_, err := engine.Admit(t.Context(), actor, req)
			if !errors.Is(err, ErrInstallUnverified) || len(s.calls) != 0 {
				t.Fatalf("denied scope error = %v, calls = %v", err, s.calls)
			}
		})
	}
}

// A migration is admitted from the installer's authenticated request, the exact push
// and the caller blob. No clearance or migration-lock record exists to read.
func TestInstallMigrationAdmitsWithoutClearanceOrLock(t *testing.T) {
	t.Parallel()
	for _, mode := range []InstallMode{InstallPodMigration, InstallOwnerMigration} {
		t.Run(string(mode), func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			got, err := engine.Admit(t.Context(), actor, req)
			if err != nil || got.AdmissionID == "" || got.Install.InstallRequest != req || got.Actor != actor ||
				got.EventType != "push" || got.Install.WorkflowID != 25 {
				t.Fatalf("migration without clearance or lock = %+v, %v; want admitted (calls %v)", got, err, s.calls)
			}
			if calls := strings.Join(s.calls, ","); calls != "event,caller,claim" {
				t.Fatalf("migration evidence sequence = %s, want event,caller,claim", calls)
			}
			s.calls = nil
			replay, err := engine.Admit(t.Context(), actor, req)
			if err != nil || replay != got || strings.Join(s.calls, ",") != "event,caller,claim" {
				t.Fatalf("exact replay = %+v, %v, calls %v; want the same admission", replay, err, s.calls)
			}
		})
	}
}

// A migration whose push or caller GitHub does not report exactly is refused before the store.
func TestInstallMigrationRefusesAnUnverifiedPushOrCaller(t *testing.T) {
	t.Parallel()
	cases := append([]struct {
		name   string
		change func(*installTestSources)
		calls  string
	}{
		{"push is branch creation", func(s *installTestSources) { s.event.Type = "branch_creation" }, "event"},
	}, installTestUnverified...)
	for _, mode := range []InstallMode{InstallPodMigration, InstallOwnerMigration} {
		for _, tc := range cases {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				engine, s, actor, req := installTestFixture(mode)
				tc.change(s)
				got, err := engine.Admit(t.Context(), actor, req)
				if !errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
					t.Fatalf("unverified migration = %+v, %v; want ErrInstallUnverified", got, err)
				}
				if calls := strings.Join(s.calls, ","); calls != tc.calls {
					t.Fatalf("migration evidence sequence = %s, want %s", calls, tc.calls)
				}
			})
		}
	}
}

// A GitHub read that fails (a network error, a 5xx, a rate limit) is unavailable evidence, which
// the route answers 503 so the installer retries. Only GitHub's answer with other facts, or a
// resource GitHub reports missing, is the refusal ErrInstallUnverified.
func TestInstallGitHubFailureIsUnavailableNotARefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode InstallMode
		step string
	}{{InstallPodMigration, "event"}, {InstallPodMigration, "caller"}, {InstallSharedLaunch, "event"}, {InstallSharedLaunch, "caller"}, {InstallSharedLaunch, "run"}, {InstallSharedLaunch, "placement"}} {
		t.Run(string(tc.mode)+"/"+tc.step, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(tc.mode)
			s.fail = map[string]error{tc.step: ErrForwardUnknown}
			got, err := engine.Admit(t.Context(), actor, req)
			if !errors.Is(err, ErrForwardUnknown) || errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
				t.Fatalf("admission when the %s read fails = %+v, %v; want ErrForwardUnknown and no claim", tc.step, got, err)
			}
		})
	}
	for _, tc := range []struct {
		mode InstallMode
		step string
	}{{InstallPodMigration, "caller"}, {InstallSharedLaunch, "run"}} {
		engine, s, actor, req := installTestFixture(tc.mode)
		s.fail = map[string]error{tc.step: ErrInstallUnverified}
		if _, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
			t.Fatalf("%s admission when GitHub reports no %s = %v; want ErrInstallUnverified", tc.mode, tc.step, err)
		}
	}
}

func TestInstallRefusesAPushAfterTheBrokerClock(t *testing.T) {
	t.Parallel()
	engine, s, actor, req := installTestFixture(InstallPodMigration)
	engine.Now = func() time.Time { return req.Push.At().Add(-time.Second) }
	if _, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) || len(s.calls) != 0 {
		t.Fatalf("a push after the broker clock = %v, calls %v; want refused before any read", err, s.calls)
	}
}

func TestInstallClaimValidBindsModeToEventType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode      InstallMode
		eventType string
		launcher  int64
		valid     bool
	}{
		{InstallDedicatedLaunch, "branch_creation", 0, true},
		{InstallDedicatedLaunch, "push", 0, false},
		{InstallDedicatedLaunch, "branch_creation", installTestLauncher, false},
		{InstallSharedLaunch, "branch_creation", installTestLauncher, true},
		{InstallSharedLaunch, "push", installTestLauncher, false},
		{InstallSharedLaunch, "branch_creation", 0, false},
		{InstallSharedLaunch, "branch_creation", -1, false},
		{InstallPodMigration, "push", 0, true},
		{InstallPodMigration, "branch_creation", 0, false},
		{InstallPodMigration, "push", installTestLauncher, false},
		{InstallPodMigration, "push", -1, false},
		{InstallOwnerMigration, "push", 0, true},
		{InstallOwnerMigration, "", 0, false},
	} {
		engine, _, actor, req := installTestFixture(tc.mode)
		claim := InstallClaim{Install: AdmittedInstall{InstallRequest: req, WorkflowID: 25, LauncherActorID: tc.launcher}, Actor: actor,
			InstallationID: 24, ProtectedWorkflow: engine.Policy.ProtectedWorkflow,
			ProtectedWorkflowRef: engine.Policy.ProtectedWorkflowRef, EventType: tc.eventType}
		if claim.Valid() != tc.valid {
			t.Errorf("%s claim with event %q and launcher %d valid = %v, want %v", tc.mode, tc.eventType, tc.launcher, !tc.valid, tc.valid)
		}
	}
}

func TestDecodeInstallRequestClosesJSONShape(t *testing.T) {
	t.Parallel()
	for _, mode := range []InstallMode{InstallDedicatedLaunch, InstallSharedLaunch, InstallPodMigration, InstallOwnerMigration} {
		t.Run(string(mode), func(t *testing.T) {
			_, _, _, req := installTestFixture(mode)
			data, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeInstallRequest(strings.NewReader(string(data)))
			if err != nil || got != req {
				t.Fatalf("decode = %+v, %v", got, err)
			}
		})
	}
	_, _, _, req := installTestFixture(InstallPodMigration)
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for name, invalid := range map[string]string{
		"duplicate field":           `{"run_uuid":"11111111111111111111111111111111",` + body[1:],
		"capitalized field":         strings.Replace(body, `"run_uuid"`, `"RUN_UUID"`, 1),
		"client generation":         `{"generation":123,` + body[1:],
		"client clearance":          `{"clearance":{},` + body[1:],
		"client actor":              `{"actor":{},` + body[1:],
		"wrong mode field":          `{"maker_run_id":null,` + body[1:],
		"non-canonical key":         strings.Replace(body, `"operation-1"`, `"../operation-1"`, 1),
		"no operation":              strings.Replace(body, `,"operation_id":"operation-1"`, "", 1),
		"duplicate push id":         strings.Replace(body, `"push":{`, `"push":{"event_id":999,`, 1),
		"trailing value":            body + ` {}`,
		"numeric ID as string":      strings.Replace(body, `"repository_id":21`, `"repository_id":"21"`, 1),
		"timestamp without UTC":     strings.Replace(body, req.Push.Timestamp, strings.TrimSuffix(req.Push.Timestamp, "Z")+"+00:00", 1),
		"invalid branch":            strings.Replace(body, "refs/heads/main", "refs/heads/branch..other", 1),
		"oversized body":            fmt.Sprintf("%s%s", strings.Repeat(" ", 20_000), body),
		"migration with a run":      `{"creation_run_id":26,"creation_run_attempt":1,` + body[1:],
		"migration with a zero run": `{"creation_run_id":0,"creation_run_attempt":0,` + body[1:],
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeInstallRequest(strings.NewReader(invalid)); !errors.Is(err, ErrInvalidInstallRequest) {
				t.Fatalf("invalid JSON accepted or returned unexpected error %v", err)
			}
		})
	}
	_, _, _, shared := installTestFixture(InstallSharedLaunch)
	data, err = json.Marshal(shared)
	if err != nil {
		t.Fatal(err)
	}
	body = string(data)
	for name, invalid := range map[string]string{
		"no run":                  strings.Replace(body, `,"creation_run_id":26`, "", 1),
		"no run attempt":          strings.Replace(body, `,"creation_run_attempt":1`, "", 1),
		"run ID zero":             strings.Replace(body, `"creation_run_id":26`, `"creation_run_id":0`, 1),
		"run attempt zero":        strings.Replace(body, `"creation_run_attempt":1`, `"creation_run_attempt":0`, 1),
		"another experiment's":    strings.Replace(body, "refs/heads/runs/example-run/progress", "refs/heads/runs/another-run/progress", 1),
		"a branch of no progress": strings.Replace(body, "refs/heads/runs/example-run/progress", "refs/heads/main", 1),
		"a push not at the start": strings.Replace(body, `"start":"`+shared.Start, `"start":"`+strings.Repeat("a", 40), 1),
		"a push to a branch":      strings.Replace(body, `"before":"`+shared.Push.Before, `"before":"`+strings.Repeat("a", 40), 1),
		"a maker request":         `{"maker_request_id":"` + installTestMakerRequest + `","maker_run_id":13,` + body[1:],
		"an operation ID":         `{"operation_id":"operation-1",` + body[1:],
	} {
		t.Run("shared launch/"+name, func(t *testing.T) {
			if _, err := DecodeInstallRequest(strings.NewReader(invalid)); !errors.Is(err, ErrInvalidInstallRequest) {
				t.Fatalf("invalid shared launch accepted or returned unexpected error %v", err)
			}
		})
	}
}

// The install reader takes an activity page's next cursor from the forward path's parser of the
// Link field: GitHub's form, with the next link among others, gives its after cursor, and no Link
// field or no next link gives none. A rel that is not quoted, a relation type named twice, two
// Link fields, a next link with no after cursor or with two, and text that is no link cannot be
// read.
func TestActivityNextCursorReadsGitHubsLinkForm(t *testing.T) {
	t.Parallel()
	const page = "https://api.github.com/repositories/42/activity?ref=refs%2Fheads%2Fmain&per_page=100"
	for _, tc := range []struct {
		name   string
		fields []string
		cursor string
		ok     bool
	}{
		{"no Link field", nil, "", true},
		{"GitHub's form", []string{`<` + page + `&after=Y3Vyc29y>; rel="next", <` + page + `&before=b2xk>; rel="prev"`}, "Y3Vyc29y", true},
		{"the next link after the others", []string{`<` + page + `>; rel="first", <` + page + `&after=abc>; rel="next"`}, "abc", true},
		{"no next link", []string{`<` + page + `&before=b2xk>; rel="prev", <` + page + `>; rel="first"`}, "", true},
		{"a rel that is not quoted", []string{`<` + page + `&after=abc>; rel=next`}, "", false},
		{"a relation type named twice", []string{`<` + page + `&after=abc>; rel="next", <` + page + `&after=def>; rel="next"`}, "", false},
		{"two Link fields", []string{`<` + page + `&before=b2xk>; rel="prev"`, `<` + page + `&after=abc>; rel="next"`}, "", false},
		{"a next link without a cursor", []string{`<` + page + `>; rel="next"`}, "", false},
		{"a next link with two cursors", []string{`<` + page + `&after=abc&after=def>; rel="next"`}, "", false},
		{"text that is no link", []string{`next`}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			header := make(http.Header)
			for _, field := range tc.fields {
				header.Add("Link", field)
			}
			if cursor, ok := ActivityNextCursor(header); cursor != tc.cursor || ok != tc.ok {
				t.Errorf("next cursor of %q = %q, %v; want %q, %v", tc.fields, cursor, ok, tc.cursor, tc.ok)
			}
		})
	}
}
