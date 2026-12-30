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
	installTestOtherUUID     = "123456789abcdef0123456789abcdef0"
	installTestMakerRequest  = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	installTestProtectedPath = "example/project/.github/workflows/protected.yaml"
	installTestProtectedRef  = "refs/tags/grading"
)

type installTestSources struct {
	maker            InstallMakerRun
	launch           InstallLaunch
	clearance        InstallClearance
	lock             InstallMigrationLock
	event            InstallEvent
	caller           InstallCaller
	generation       int64
	prior            InstallAdmission
	calls            []string
	key              string
	missingClearance bool
	loseLockOnCaller bool
}

func (s *installTestSources) ReadInstallMakerRun(_ context.Context, repoID, workflowID, runID int64) (InstallMakerRun, error) {
	s.calls = append(s.calls, "maker")
	if repoID != 11 || workflowID != 12 || runID != 13 {
		return InstallMakerRun{}, errors.New("unexpected maker coordinates")
	}
	return s.maker, nil
}

func (s *installTestSources) ReadInstallLaunch(_ context.Context, id string) (InstallLaunch, error) {
	s.calls = append(s.calls, "launch")
	if id != installTestMakerRequest {
		return InstallLaunch{}, errors.New("unexpected launch key")
	}
	return s.launch, nil
}

func (s *installTestSources) ReadInstallClearance(_ context.Context, key string) (InstallClearance, int64, error) {
	s.calls = append(s.calls, "clearance")
	s.key = key
	if s.missingClearance {
		return InstallClearance{}, 0, errors.New("object missing")
	}
	return s.clearance, s.generation, nil
}

func (s *installTestSources) ReadInstallMigrationLock(_ context.Context, mode InstallMode, runUUID, operationID string) (InstallMigrationLock, error) {
	s.calls = append(s.calls, "lock")
	if mode != s.clearance.Mode || runUUID != installTestUUID || operationID != "operation-1" {
		return InstallMigrationLock{}, errors.New("unexpected lock coordinates")
	}
	return s.lock, nil
}

func (s *installTestSources) ReadInstallEvent(_ context.Context, repoID int64, ref string, eventID int64) (InstallEvent, error) {
	s.calls = append(s.calls, "event")
	if repoID != 21 || ref != "refs/heads/main" || eventID != 22 {
		return InstallEvent{}, errors.New("unexpected event coordinates")
	}
	return s.event, nil
}

func (s *installTestSources) ReadInstallCaller(_ context.Context, repoID int64, ref, revision, path string) (InstallCaller, error) {
	s.calls = append(s.calls, "caller")
	if repoID != 21 || ref != "refs/heads/main" || revision != strings.Repeat("b", 40) || path != ".github/workflows/example.yaml" {
		return InstallCaller{}, errors.New("unexpected caller coordinates")
	}
	if s.loseLockOnCaller {
		s.lock.Held = false
	}
	return s.caller, nil
}

func (s *installTestSources) FindOrdinaryGradeInstallOperation(_ context.Context, uuid, operationID string) (InstallAdmission, bool, error) {
	s.calls = append(s.calls, "lookup")
	if s.prior.AdmissionID == "" || s.prior.Install.RunUUID != uuid || s.prior.Install.OperationKey() != operationID {
		return InstallAdmission{}, false, nil
	}
	return s.prior, true, nil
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
	var deployKeyID int64
	var eventActor InstallActor
	switch mode {
	case InstallDedicatedLaunch:
		req.MakerRequestID, req.MakerRunID = installTestMakerRequest, 13
		req.Push.Before = strings.Repeat("0", 40)
		eventType, deployKeyID = "branch_creation", 23
	case InstallSharedLaunch:
		req.Push.Before = strings.Repeat("0", 40)
		req.Ref = "refs/heads/runs/example-run/progress"
	case InstallPodMigration, InstallOwnerMigration:
		req.OperationID, eventActor = "operation-1", actor
	}
	s := &installTestSources{
		maker: InstallMakerRun{RunID: 13, RepositoryID: 11, WorkflowID: 12, Attempt: 1,
			RequestID: installTestMakerRequest, Operation: "make", Event: "workflow_dispatch", Ref: "refs/heads/main",
			Status: "completed", Conclusion: "success", TargetRepository: req.Repository, TargetRepositoryID: req.RepositoryID,
			DeployKeyID: 23, FinishedAt: now.Add(-10 * time.Minute)},
		launch: InstallLaunch{MakerRequestID: installTestMakerRequest, Identity: req.InstallIdentity, Pins: req.InstallPins,
			Actor: actor, After: req.Push.After, Held: true},
		clearance: InstallClearance{OperationID: "operation-1", Mode: mode, Identity: req.InstallIdentity, Pins: req.InstallPins,
			Actor: actor, Issuer: "example-clearance-issuer", PriorRevision: req.Push.Before, Change: "install_caller",
			RegistrationID: "registration-1", LockID: "lock-1", IssuedAt: now.Add(-5 * time.Minute), ExpiresAt: now.Add(5 * time.Minute)},
		lock: InstallMigrationLock{OperationID: "operation-1", Mode: mode, Identity: req.InstallIdentity, Actor: actor,
			RegistrationID: "registration-1", LockID: "lock-1", Held: true, OwnerAuthorized: mode == InstallOwnerMigration},
		event: InstallEvent{InstallationID: 24, RepositoryID: req.RepositoryID, Repository: req.Repository, Ref: req.Ref,
			Push: req.Push, Type: eventType, DeployKeyID: deployKeyID, Actor: eventActor},
		caller: InstallCaller{RepositoryID: req.RepositoryID, Repository: req.Repository, Ref: req.Ref, Revision: req.Push.After,
			WorkflowID: 25, ExperimentID: req.ExperimentID, Start: req.Start, Pins: req.InstallPins,
			ProtectedWorkflow: installTestProtectedPath, ProtectedWorkflowRef: installTestProtectedRef},
		generation: 123,
	}
	engine := &InstallEngine{
		Policy: InstallPolicy{Allows: func(InstallActor, InstallRequest) bool { return true },
			MakerRepositoryID: 11, MakerWorkflowID: 12, GitHubInstallationID: 24,
			ProtectedWorkflow: installTestProtectedPath, ProtectedWorkflowRef: installTestProtectedRef,
			ClearanceIssuers: []string{"example-clearance-issuer"}},
		Maker: s, Clearance: s, MigrationLock: s, GitHub: s, Store: s, Now: func() time.Time { return now },
	}
	return engine, s, actor, req
}

func TestInstallDedicatedMakerRequiresIndependentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*InstallRequest, *installTestSources)
	}{
		{"valid", nil},
		{"forged request", func(_ *InstallRequest, s *installTestSources) {
			s.maker.RequestID = "01234567-89ab-4def-8123-456789abcdef"
		}},
		{"forged maker repository", func(_ *InstallRequest, s *installTestSources) { s.maker.RepositoryID++ }},
		{"forged maker workflow", func(_ *InstallRequest, s *installTestSources) { s.maker.WorkflowID++ }},
		{"forged maker ref", func(_ *InstallRequest, s *installTestSources) { s.maker.Ref = "refs/heads/other" }},
		{"non-manual event", func(_ *InstallRequest, s *installTestSources) { s.maker.Event = "push" }},
		{"rerun", func(_ *InstallRequest, s *installTestSources) { s.maker.Attempt++ }},
		{"unsuccessful", func(_ *InstallRequest, s *installTestSources) { s.maker.Conclusion = "failure" }},
		{"different operation", func(_ *InstallRequest, s *installTestSources) { s.maker.Operation = "delete" }},
		{"forged target repository", func(_ *InstallRequest, s *installTestSources) { s.maker.TargetRepositoryID++ }},
		{"crossed run UUID", func(r *InstallRequest, _ *installTestSources) { r.RunUUID = installTestOtherUUID }},
		{"lost launch reservation", func(_ *InstallRequest, s *installTestSources) { s.launch.Held = false }},
		{"wrong push key", func(_ *InstallRequest, s *installTestSources) { s.event.DeployKeyID++ }},
		{"wrong push id", func(_ *InstallRequest, s *installTestSources) { s.event.Push.EventID++ }},
		{"push is not branch creation", func(_ *InstallRequest, s *installTestSources) { s.event.Type = "push" }},
		{"wrong caller repo", func(_ *InstallRequest, s *installTestSources) { s.caller.RepositoryID++ }},
		{"wrong caller ref", func(_ *InstallRequest, s *installTestSources) { s.caller.Ref = "refs/heads/sibling" }},
		{"wrong caller revision", func(_ *InstallRequest, s *installTestSources) { s.caller.Revision = strings.Repeat("3", 40) }},
		{"wrong caller blob", func(_ *InstallRequest, s *installTestSources) { s.caller.Pins.CallerBlob = strings.Repeat("3", 40) }},
		{"wrong release pin", func(_ *InstallRequest, s *installTestSources) { s.caller.Pins.ReleaseWrapper = strings.Repeat("3", 40) }},
		{"wrong protected ref", func(_ *InstallRequest, s *installTestSources) { s.caller.ProtectedWorkflowRef = "refs/tags/other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallDedicatedLaunch)
			if tc.change != nil {
				tc.change(&req, s)
			}
			got, err := engine.Admit(t.Context(), actor, req)
			if tc.change == nil {
				if err != nil || got.AdmissionID != "fixture-admission" || got.Install.WorkflowID != 25 || got.Install.InstallRequest != req {
					t.Fatalf("admit dedicated launch = %+v, %v", got, err)
				}
				if actual := strings.Join(s.calls, ","); actual != "maker,launch,event,caller,claim" {
					t.Fatalf("dedicated evidence sequence = %s", actual)
				}
			} else if !errors.Is(err, ErrInstallUnverified) || s.prior.AdmissionID != "" {
				t.Fatalf("crossed dedicated launch = %+v, %v, calls %v", got, err, s.calls)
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

func TestInstallMigrationRejectsClearanceBeforeProtectedReads(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*InstallEngine, *InstallRequest, *installTestSources)
		calls  string
	}{
		{"no source", func(e *InstallEngine, _ *InstallRequest, _ *installTestSources) { e.Clearance = nil }, ""},
		{"missing object", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.missingClearance = true }, "clearance"},
		{"no generation", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.generation = 0 }, "clearance"},
		{"stale", func(e *InstallEngine, _ *InstallRequest, s *installTestSources) {
			s.clearance.ExpiresAt = e.Now().Add(-time.Second)
		}, "clearance"},
		{"crossed UUID", func(_ *InstallEngine, r *InstallRequest, _ *installTestSources) { r.RunUUID = installTestOtherUUID }, "clearance"},
		{"crossed operation", func(_ *InstallEngine, r *InstallRequest, _ *installTestSources) { r.OperationID = "operation-2" }, "clearance"},
		{"crossed repo", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.clearance.Identity.RepositoryID++ }, "clearance"},
		{"crossed ref", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) {
			s.clearance.Identity.Ref = "refs/heads/sibling"
		}, "clearance"},
		{"crossed issuer", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.clearance.Issuer = "other" }, "clearance"},
		{"crossed release", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) {
			s.clearance.Pins.ReleaseCommit = strings.Repeat("3", 40)
		}, "clearance"},
		{"crossed actor", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) {
			s.clearance.Actor.SessionID = "sibling-session"
		}, "clearance"},
		{"unapproved change", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.clearance.Change = "other" }, "clearance"},
		{"no lock source", func(e *InstallEngine, _ *InstallRequest, _ *installTestSources) { e.MigrationLock = nil }, ""},
		{"lost lock", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.lock.Held = false }, "clearance,lookup,lock"},
		{"crossed lock", func(_ *InstallEngine, _ *InstallRequest, s *installTestSources) { s.lock.LockID = "other-lock" }, "clearance,lookup,lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallPodMigration)
			tc.change(engine, &req, s)
			_, err := engine.Admit(t.Context(), actor, req)
			if !errors.Is(err, ErrInstallUnverified) || strings.Join(s.calls, ",") != tc.calls {
				t.Fatalf("migration = %v, calls = %v, want %s", err, s.calls, tc.calls)
			}
		})
	}
}

func TestInstallMigrationRequiresSeparateLockEventAndCaller(t *testing.T) {
	for _, mode := range []InstallMode{InstallPodMigration, InstallOwnerMigration} {
		t.Run(string(mode), func(t *testing.T) {
			engine, s, actor, req := installTestFixture(mode)
			first, err := engine.Admit(t.Context(), actor, req)
			if err != nil || first.AdmissionID == "" || first.ClearanceGeneration != 123 || first.Install.InstallRequest != req {
				t.Fatalf("first admission = %+v, %v", first, err)
			}
			if s.key != "clearance/v1/0123456789abcdef0123456789abcdef/operation-1.json" ||
				strings.Join(s.calls, ",") != "clearance,lookup,lock,event,caller,lock,claim" {
				t.Fatalf("first exact key = %q, calls = %v", s.key, s.calls)
			}
			s.calls, s.key = nil, ""
			replay, err := engine.Admit(t.Context(), actor, req)
			if err != nil || replay != first || s.key != "clearance/v1/0123456789abcdef0123456789abcdef/operation-1.json" ||
				strings.Join(s.calls, ",") != "clearance,lookup,lock,event,caller,lock,claim" {
				t.Fatalf("replay = %+v, %v, key = %q, calls = %v", replay, err, s.key, s.calls)
			}
			crossed := req
			crossed.Push.After = strings.Repeat("3", 40)
			s.calls = nil
			if _, err := engine.Admit(t.Context(), actor, crossed); !errors.Is(err, ErrInstallUnverified) || strings.Join(s.calls, ",") != "clearance,lookup" {
				t.Fatalf("crossed replay = %v, calls = %v", err, s.calls)
			}
			s.calls = nil
			s.generation++
			if _, err := engine.Admit(t.Context(), actor, req); !errors.Is(err, ErrInstallUnverified) || strings.Join(s.calls, ",") != "clearance,lookup" {
				t.Fatalf("replacement generation = %v, calls = %v", err, s.calls)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		change func(*installTestSources)
		calls  string
	}{
		{"unverified owner", func(s *installTestSources) { s.lock.OwnerAuthorized = false }, "clearance,lookup,lock"},
		{"another push actor", func(s *installTestSources) { s.event.Actor.Subject = "other-owner" }, "clearance,lookup,lock,event"},
		{"another post-push blob", func(s *installTestSources) { s.caller.Pins.CallerBlob = strings.Repeat("5", 40) }, "clearance,lookup,lock,event,caller"},
		{"lock lost during caller read", func(s *installTestSources) { s.loseLockOnCaller = true }, "clearance,lookup,lock,event,caller,lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, s, actor, req := installTestFixture(InstallOwnerMigration)
			tc.change(s)
			_, err := engine.Admit(t.Context(), actor, req)
			if !errors.Is(err, ErrInstallUnverified) || strings.Join(s.calls, ",") != tc.calls {
				t.Fatalf("migration = %v, calls = %v", err, s.calls)
			}
		})
	}
}

func TestInstallActivationRechecksExactAdmittedMigrationClearance(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*InstallEngine, *installTestSources)
		reason string
	}{
		{"matching", func(*InstallEngine, *installTestSources) {}, ""},
		{"missing source", func(e *InstallEngine, _ *installTestSources) { e.Clearance = nil }, "activation_clearance_unavailable"},
		{"missing object", func(_ *InstallEngine, s *installTestSources) { s.missingClearance = true }, "activation_clearance_unavailable"},
		{"replacement", func(_ *InstallEngine, s *installTestSources) { s.generation++ }, "activation_clearance_changed"},
		{"crossed operation", func(_ *InstallEngine, s *installTestSources) { s.clearance.OperationID = "other-operation" }, "activation_clearance_unavailable"},
		{"crossed actor", func(_ *InstallEngine, s *installTestSources) { s.clearance.Actor.SessionID = "other-session" }, "activation_clearance_unavailable"},
		{"expired", func(e *InstallEngine, s *installTestSources) {
			e.Now = func() time.Time { return s.clearance.ExpiresAt }
		}, "activation_clearance_expired"},
		{"issuer no longer allowed", func(e *InstallEngine, _ *installTestSources) { e.Policy.ClearanceIssuers = nil }, "activation_clearance_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, sources, actor, req := installTestFixture(InstallOwnerMigration)
			admission, err := engine.Admit(t.Context(), actor, req)
			if err != nil {
				t.Fatal(err)
			}
			sources.calls = nil
			tc.change(engine, sources)
			expiry, reason := engine.ActivationWindow(t.Context(), admission)
			if reason != tc.reason || (reason != "" && !expiry.IsZero()) ||
				(reason == "" && !expiry.Equal(sources.clearance.ExpiresAt)) {
				t.Fatalf("activation = %v, %q, want reason %q", expiry, reason, tc.reason)
			}
			if reason == "" && (strings.Join(sources.calls, ",") != "clearance" ||
				sources.key != "clearance/v1/0123456789abcdef0123456789abcdef/operation-1.json") {
				t.Fatalf("activation read %q, calls %v", sources.key, sources.calls)
			}
		})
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
