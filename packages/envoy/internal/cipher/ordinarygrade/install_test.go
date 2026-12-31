package ordinarygrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	installTestUUID          = "0123456789abcdef0123456789abcdef"
	installTestMakerRequest  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	installTestProtectedPath = "example/project/.github/workflows/protected.yaml"
	installTestProtectedRef  = "refs/tags/grading"
)

type installTestSources struct {
	event  InstallEvent
	caller InstallCaller
	prior  InstallAdmission
	calls  []string
	// fail makes the named read ("event" or "caller") fail with that error.
	fail map[string]error
}

func (s *installTestSources) ReadInstallEvent(_ context.Context, req InstallRequest) (InstallEvent, error) {
	s.calls = append(s.calls, "event")
	if req.RepositoryID != 21 || req.Ref != "refs/heads/main" || req.Push.EventID != 22 {
		return InstallEvent{}, errors.New("unexpected event coordinates")
	}
	if err := s.fail["event"]; err != nil {
		return InstallEvent{}, err
	}
	return s.event, nil
}

func (s *installTestSources) ReadInstallCaller(_ context.Context, req InstallRequest) (InstallCaller, error) {
	s.calls = append(s.calls, "caller")
	if req.RepositoryID != 21 || req.Ref != "refs/heads/main" || req.Push.After != strings.Repeat("b", 40) ||
		req.CallerPath != ".github/workflows/example.yaml" {
		return InstallCaller{}, errors.New("unexpected caller coordinates")
	}
	if err := s.fail["caller"]; err != nil {
		return InstallCaller{}, err
	}
	return s.caller, nil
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
	eventType := "push"
	switch mode {
	case InstallDedicatedLaunch:
		req.MakerRequestID, req.MakerRunID = installTestMakerRequest, 13
		req.Push.Before = strings.Repeat("0", 40)
		eventType = "branch_creation"
	case InstallSharedLaunch:
		req.Push.Before = strings.Repeat("0", 40)
		req.Ref = "refs/heads/runs/example-run/progress"
	case InstallPodMigration, InstallOwnerMigration:
		req.OperationID = "operation-1"
	}
	s := &installTestSources{
		event: InstallEvent{InstallationID: 24, RepositoryID: req.RepositoryID, Repository: req.Repository, Ref: req.Ref,
			Push: req.Push, Type: eventType},
		caller: InstallCaller{RepositoryID: req.RepositoryID, Repository: req.Repository, Ref: req.Ref, Revision: req.Push.After,
			Path: req.CallerPath, Blob: req.CallerBlob, WorkflowID: 25},
	}
	engine := &InstallEngine{
		Policy: InstallPolicy{Allows: func(InstallActor, InstallRequest) bool { return true }, GitHubInstallationID: 24,
			ProtectedWorkflow: installTestProtectedPath, ProtectedWorkflowRef: installTestProtectedRef},
		GitHub: s, Store: s, Now: func() time.Time { return now },
	}
	return engine, s, actor, req
}

// The refusals that every mode shares: GitHub's push or caller differs from the request.
var installTestUnverified = []struct {
	name   string
	change func(*installTestSources)
	calls  string
}{
	{"another installation", func(s *installTestSources) { s.event.InstallationID++ }, "event"},
	{"another repository ID", func(s *installTestSources) { s.event.RepositoryID++ }, "event"},
	{"another repository name", func(s *installTestSources) { s.event.Repository = "example/other" }, "event"},
	{"another ref", func(s *installTestSources) { s.event.Ref = "refs/heads/sibling" }, "event"},
	{"another push id", func(s *installTestSources) { s.event.Push.EventID++ }, "event"},
	{"another push before", func(s *installTestSources) { s.event.Push.Before = strings.Repeat("3", 40) }, "event"},
	{"another push after", func(s *installTestSources) { s.event.Push.After = strings.Repeat("3", 40) }, "event"},
	{"another push time", func(s *installTestSources) { s.event.Push.Timestamp = "2025-01-15T01:59:01Z" }, "event"},
	{"another caller repository", func(s *installTestSources) { s.caller.RepositoryID++ }, "event,caller"},
	{"another caller repository name", func(s *installTestSources) { s.caller.Repository = "example/other" }, "event,caller"},
	{"another caller ref", func(s *installTestSources) { s.caller.Ref = "refs/heads/sibling" }, "event,caller"},
	{"another caller revision", func(s *installTestSources) { s.caller.Revision = strings.Repeat("3", 40) }, "event,caller"},
	{"another caller path", func(s *installTestSources) { s.caller.Path = ".github/workflows/other.yaml" }, "event,caller"},
	{"another caller blob", func(s *installTestSources) { s.caller.Blob = strings.Repeat("5", 40) }, "event,caller"},
	{"no caller workflow", func(s *installTestSources) { s.caller.WorkflowID = 0 }, "event,caller"},
}

func TestInstallDedicatedLaunchRequiresExactBranchCreationAndCaller(t *testing.T) {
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
					got.ProtectedWorkflow != installTestProtectedPath || got.ProtectedWorkflowRef != installTestProtectedRef {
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

func TestInstallSharedAndExcludedScopesNeverVerify(t *testing.T) {
	for _, mode := range []InstallMode{InstallSharedLaunch, InstallDedicatedLaunch, InstallPodMigration} {
		t.Run(string(mode), func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			engine.Policy.Allows = func(InstallActor, InstallRequest) bool { return mode == InstallSharedLaunch }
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
	for _, step := range []string{"event", "caller"} {
		t.Run(step, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallPodMigration)
			s.fail = map[string]error{step: ErrForwardUnknown}
			got, err := engine.Admit(t.Context(), actor, req)
			if !errors.Is(err, ErrForwardUnknown) || errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
				t.Fatalf("admission when the %s read fails = %+v, %v; want ErrForwardUnknown and no claim", step, got, err)
			}
		})
	}
	engine, s, actor, req := installTestFixture(InstallPodMigration)
	s.fail = map[string]error{"caller": ErrInstallUnverified}
	if _, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
		t.Fatalf("admission when GitHub reports no caller file = %v; want ErrInstallUnverified", err)
	}
}

func TestInstallRefusesAPushAfterTheBrokerClock(t *testing.T) {
	engine, s, actor, req := installTestFixture(InstallPodMigration)
	engine.Now = func() time.Time { return req.Push.At().Add(-time.Second) }
	if _, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) || len(s.calls) != 0 {
		t.Fatalf("a push after the broker clock = %v, calls %v; want refused before any read", err, s.calls)
	}
}

func TestInstallClaimValidBindsModeToEventType(t *testing.T) {
	for _, tc := range []struct {
		mode      InstallMode
		eventType string
		valid     bool
	}{
		{InstallDedicatedLaunch, "branch_creation", true},
		{InstallDedicatedLaunch, "push", false},
		{InstallPodMigration, "push", true},
		{InstallPodMigration, "branch_creation", false},
		{InstallOwnerMigration, "push", true},
		{InstallOwnerMigration, "", false},
	} {
		engine, _, actor, req := installTestFixture(tc.mode)
		claim := InstallClaim{Install: AdmittedInstall{InstallRequest: req, WorkflowID: 25}, Actor: actor,
			InstallationID: 24, ProtectedWorkflow: engine.Policy.ProtectedWorkflow,
			ProtectedWorkflowRef: engine.Policy.ProtectedWorkflowRef, EventType: tc.eventType}
		if claim.Valid() != tc.valid {
			t.Errorf("%s claim with event %q valid = %v, want %v", tc.mode, tc.eventType, !tc.valid, tc.valid)
		}
	}
}

func TestDecodeInstallRequestClosesJSONShape(t *testing.T) {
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
		"duplicate field":       `{"run_uuid":"11111111111111111111111111111111",` + body[1:],
		"capitalized field":     strings.Replace(body, `"run_uuid"`, `"RUN_UUID"`, 1),
		"client generation":     `{"generation":123,` + body[1:],
		"client clearance":      `{"clearance":{},` + body[1:],
		"client actor":          `{"actor":{},` + body[1:],
		"wrong mode field":      `{"maker_run_id":null,` + body[1:],
		"non-canonical key":     strings.Replace(body, `"operation-1"`, `"../operation-1"`, 1),
		"no operation":          strings.Replace(body, `,"operation_id":"operation-1"`, "", 1),
		"duplicate push id":     strings.Replace(body, `"push":{`, `"push":{"event_id":999,`, 1),
		"trailing value":        body + ` {}`,
		"numeric ID as string":  strings.Replace(body, `"repository_id":21`, `"repository_id":"21"`, 1),
		"timestamp without UTC": strings.Replace(body, req.Push.Timestamp, strings.TrimSuffix(req.Push.Timestamp, "Z")+"+00:00", 1),
		"invalid branch":        strings.Replace(body, "refs/heads/main", "refs/heads/branch..other", 1),
		"oversized body":        fmt.Sprintf("%s%s", strings.Repeat(" ", 20_000), body),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeInstallRequest(strings.NewReader(invalid)); !errors.Is(err, ErrInvalidInstallRequest) {
				t.Fatalf("invalid JSON accepted or returned unexpected error %v", err)
			}
		})
	}
}
