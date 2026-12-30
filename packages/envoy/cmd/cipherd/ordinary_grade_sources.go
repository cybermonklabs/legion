package main

import (
	"context"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/redirects"
)

const ordinaryGradeObjectLimit = 2 << 20

var errOrdinaryGradeObjectMissing = errors.New("ordinary grade evidence object not found")

type ordinaryGradeObject struct {
	data       []byte
	generation int64
	issuer     string
}

type ordinaryGradeSources struct {
	settings     *config.OrdinaryGrades
	storage      ordinaryGradeStorage
	secretStore  secretstore.Store
	secretPrefix string
	app          secrets.GitHubApp
	http         *http.Client
}

func newOrdinaryGradeService(settings *config.OrdinaryGrades, st *store.Store, values secretstore.Store, prefix string, app secrets.GitHubApp, adc oauth2.TokenSource, client *http.Client) *api.OrdinaryGrades {
	if settings == nil {
		return nil
	}
	client = redirects.Refused(client)
	app.Base, app.HTTP = "", client
	s := ordinaryGradeSources{
		settings: settings, storage: ordinaryGradeStorage{adc: adc, http: client},
		secretStore: values, secretPrefix: prefix, app: app, http: client,
	}
	engine := &ordinarygrade.InstallEngine{
		Policy: ordinarygrade.InstallPolicy{
			Allows:               s.allowsInstall,
			AllowsCurrent:        s.allowsCurrentProducer,
			MakerRepositoryID:    settings.MakerRepositoryID,
			MakerWorkflowID:      settings.MakerWorkflowID,
			GitHubInstallationID: settings.GitHubInstallationID,
			ProtectedWorkflow:    settings.ProtectedWorkflow,
			ProtectedWorkflowRef: settings.ProtectedWorkflowRef,
			ClearanceIssuers:     settings.ClearanceIssuers,
		},
		Maker: s, Clearance: s, MigrationLock: s, GitHub: s,
	}
	return api.NewOrdinaryGrades(st, api.OrdinaryGradeSources{
		Writer: api.OrdinaryGradeWriter(settings.Writer), Installer: engine,
		InstallationID: settings.GitHubInstallationID, DownloadHosts: settings.DownloadHosts,
		AllowsRead: func(ctx context.Context, admission ordinarygrade.InstallAdmission) (bool, error) {
			req := admission.Install.InstallRequest
			if !admission.InstallClaim.Valid() || admission.InstallationID != settings.GitHubInstallationID ||
				admission.ProtectedWorkflow != settings.ProtectedWorkflow || admission.ProtectedWorkflowRef != settings.ProtectedWorkflowRef ||
				!s.allowsInstall(admission.Actor, req) {
				return false, nil
			}
			return s.currentProducer(ctx, admission.Actor, req)
		},
		ReadObservation: s.readObservation, ReadRuns: s.readRuns,
		InstallationToken: s.installationToken, ReadRate: s.readRate,
	})
}

func (s ordinaryGradeSources) allowsInstall(actor ordinarygrade.InstallActor, req ordinarygrade.InstallRequest) bool {
	writer := s.settings.Writer
	if actor.Issuer == writer.Issuer && actor.Subject == writer.Subject {
		return false
	}
	owner, repo, ok := strings.Cut(req.Repository, "/")
	return ok && strings.EqualFold(owner, s.settings.GitHubOwner) && githubname.ValidRepositoryName(repo)
}

type ordinaryGradeProducerScope struct {
	Identity  ordinarygrade.InstallIdentity `json:"identity"`
	Producers []ordinarygrade.InstallActor  `json:"producers"`
	ExpiresAt time.Time                     `json:"expires_at"`
	Excluded  bool                          `json:"excluded"`
}

func (s ordinaryGradeSources) allowsCurrentProducer(ctx context.Context, actor ordinarygrade.InstallActor, req ordinarygrade.InstallRequest) bool {
	allowed, err := s.currentProducer(ctx, actor, req)
	return err == nil && allowed
}

func (s ordinaryGradeSources) currentProducer(ctx context.Context, actor ordinarygrade.InstallActor, req ordinarygrade.InstallRequest) (bool, error) {
	key := "scopes/v1/" + req.RunUUID + ".json"
	scope, err := ordinaryGradeEvidence[ordinaryGradeProducerScope](ctx, s, key)
	if err != nil {
		return false, err
	}
	if scope.Excluded {
		return false, nil
	}
	if !time.Now().Before(scope.ExpiresAt) {
		return false, ordinarygrade.ErrForwardUnknown
	}
	return scope.Identity == req.InstallIdentity && len(scope.Producers) <= 32 && slices.Contains(scope.Producers, actor), nil
}

func ordinaryGradeEvidence[T any](ctx context.Context, s ordinaryGradeSources, key string) (T, error) {
	var value T
	object, err := s.storage.read(ctx, s.settings.EvidenceBucket, key, false)
	if err != nil {
		return value, err
	}
	if jsonv2.Unmarshal(object.data, &value, jsonv2.RejectUnknownMembers(true)) != nil {
		return value, ordinarygrade.ErrForwardUnknown
	}
	return value, nil
}

type ordinaryGradeObservationEvidence struct {
	AdmissionID         string                        `json:"admission_id"`
	Install             ordinarygrade.AdmittedInstall `json:"install"`
	Cutoff              time.Time                     `json:"cutoff"`
	Inventory           []byte                        `json:"inventory"`
	CallerBlobs         map[string]string             `json:"caller_blobs"`
	PublicationBucket   string                        `json:"publication_bucket"`
	PublicationLayout   string                        `json:"publication_layout"`
	PendingGrade        *ordinarygrade.PendingGrade   `json:"pending_grade,omitempty"`
	PendingGradeChecked bool                          `json:"pending_grade_checked,omitempty"`
}

func (s ordinaryGradeSources) readObservation(ctx context.Context, admission ordinarygrade.InstallAdmission) (api.OrdinaryGradeObservationInput, bool, error) {
	key := "observations/v1/" + admission.AdmissionID + ".json"
	evidence, err := ordinaryGradeEvidence[ordinaryGradeObservationEvidence](ctx, s, key)
	if errors.Is(err, errOrdinaryGradeObjectMissing) {
		return api.OrdinaryGradeObservationInput{}, false, nil
	}
	if err != nil || evidence.AdmissionID != admission.AdmissionID || evidence.Install != admission.Install {
		return api.OrdinaryGradeObservationInput{}, false, ordinarygrade.ErrForwardUnknown
	}
	return api.OrdinaryGradeObservationInput{
		Cutoff: evidence.Cutoff, Inventory: evidence.Inventory, CallerBlobs: evidence.CallerBlobs,
		PublicationBucket: evidence.PublicationBucket, PublicationLayout: evidence.PublicationLayout,
		PendingGrade:        evidence.PendingGrade,
		PendingGradeChecked: evidence.PendingGradeChecked,
	}, true, nil
}

type ordinaryGradeRunEvidence struct {
	AdmissionID       string                         `json:"admission_id"`
	Start             time.Time                      `json:"start"`
	End               time.Time                      `json:"end"`
	Hints             []ordinarygrade.ForwardRunHint `json:"hints"`
	MissingActivityID string                         `json:"missing_activity_id"`
}

func (s ordinaryGradeSources) readRuns(ctx context.Context, admission ordinarygrade.InstallAdmission, start, end time.Time, targetActivity string, limit int) ([]ordinarygrade.ForwardRunHint, bool, error) {
	key := "runs/v1/" + admission.AdmissionID + "/" + ordinaryGradeKey(start.UTC().Format(time.RFC3339Nano)) + "/" + ordinaryGradeKey(end.UTC().Format(time.RFC3339Nano)) + ".json"
	evidence, err := ordinaryGradeEvidence[ordinaryGradeRunEvidence](ctx, s, key)
	if err != nil || evidence.AdmissionID != admission.AdmissionID || !evidence.Start.Equal(start) || !evidence.End.Equal(end) ||
		len(evidence.Hints) >= limit || (evidence.MissingActivityID != "" && evidence.MissingActivityID != targetActivity) {
		return nil, false, ordinarygrade.ErrForwardUnknown
	}
	return evidence.Hints, evidence.MissingActivityID != "", nil
}

func (s ordinaryGradeSources) ReadInstallMakerRun(ctx context.Context, repository, workflow, run int64) (ordinarygrade.InstallMakerRun, error) {
	if repository != s.settings.MakerRepositoryID || workflow != s.settings.MakerWorkflowID || run <= 0 {
		return ordinarygrade.InstallMakerRun{}, ordinarygrade.ErrInstallUnverified
	}
	return ordinaryGradeEvidence[ordinarygrade.InstallMakerRun](ctx, s, fmt.Sprintf("maker-runs/v1/%d/%d/%d.json", repository, workflow, run))
}

type ordinaryGradeLiveCustody[T any] struct {
	Record    T         `json:"record"`
	ExpiresAt time.Time `json:"expires_at"`
}

func readOrdinaryGradeCustody[T any](ctx context.Context, s ordinaryGradeSources, key string) (T, error) {
	custody, err := ordinaryGradeEvidence[ordinaryGradeLiveCustody[T]](ctx, s, key)
	if err != nil || !time.Now().Before(custody.ExpiresAt) {
		var value T
		return value, ordinarygrade.ErrInstallUnverified
	}
	return custody.Record, nil
}

func (s ordinaryGradeSources) ReadInstallLaunch(ctx context.Context, makerRequest string) (ordinarygrade.InstallLaunch, error) {
	return readOrdinaryGradeCustody[ordinarygrade.InstallLaunch](ctx, s, "launches/v1/"+makerRequest+".json")
}

func (s ordinaryGradeSources) ReadInstallMigrationLock(ctx context.Context, mode ordinarygrade.InstallMode, run, operation string) (ordinarygrade.InstallMigrationLock, error) {
	key := "migration-locks/v1/" + string(mode) + "/" + run + "/" + operation + ".json"
	return readOrdinaryGradeCustody[ordinarygrade.InstallMigrationLock](ctx, s, key)
}

func (s ordinaryGradeSources) ReadInstallClearance(ctx context.Context, key string) (ordinarygrade.InstallClearance, int64, error) {
	var clearance ordinarygrade.InstallClearance
	object, err := s.storage.read(ctx, s.settings.ClearanceBucket, key, true)
	if err != nil || !slices.Contains(s.settings.ClearanceIssuers, object.issuer) ||
		jsonv2.Unmarshal(object.data, &clearance, jsonv2.RejectUnknownMembers(true)) != nil || clearance.Issuer != object.issuer {
		return ordinarygrade.InstallClearance{}, 0, ordinarygrade.ErrInstallUnverified
	}
	return clearance, object.generation, nil
}

func (s ordinaryGradeSources) ReadInstallEvent(ctx context.Context, repository int64, _ string, event int64) (ordinarygrade.InstallEvent, error) {
	return ordinaryGradeEvidence[ordinarygrade.InstallEvent](ctx, s, fmt.Sprintf("events/v1/%d/%d.json", repository, event))
}

func (s ordinaryGradeSources) ReadInstallCaller(ctx context.Context, repository int64, ref, revision, path string) (ordinarygrade.InstallCaller, error) {
	key := fmt.Sprintf("callers/v1/%d/%s/%s/%s.json", repository, ordinaryGradeKey(ref), revision, ordinaryGradeKey(path))
	return ordinaryGradeEvidence[ordinarygrade.InstallCaller](ctx, s, key)
}

func ordinaryGradeKey(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}
