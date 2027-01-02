package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var deployProgram = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

var deployImageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

const deployFingerprintMax = 128

func validDeployGeneration(generation int64) bool { return generation >= 1 }

func validDeployFingerprint(fingerprint string) bool {
	length := utf8.RuneCountInString(fingerprint)
	return length >= 1 && length <= deployFingerprintMax
}

type DeployInput struct {
	Repo              string             `json:"repo" required:"true"`
	Program           string             `json:"program" required:"true"`
	Commit            string             `json:"commit" required:"true"`
	DeployedAt        *time.Time         `json:"deployed_at"`
	URL               string             `json:"url"`
	Generation        *int64             `json:"generation"`
	ImageDigest       *string            `json:"image_digest"`
	ConfigFingerprint *string            `json:"config_fingerprint"`
	ApplyReceipt      *applyReceiptInput `json:"apply_receipt"`
}

type deploysResponse struct {
	Repo    string         `json:"repo"`
	Deploys []model.Deploy `json:"deploys"`
}

type deploysQuery struct {
	Repo               string `query:"repo" required:"true"`
	Program            string `query:"program"`
	OriginRepositoryID string `query:"origin_repository_id"`
	RunID              string `query:"run_id"`
	RunAttempt         string `query:"run_attempt"`
	RecordKey          string `query:"record_key"`
}

type deploysV2Query struct {
	core.PageQuery     `dispatch:"private"`
	Repo               string `query:"repo"`
	Program            string `query:"program"`
	OriginRepositoryID string `query:"origin_repository_id"`
	RunID              string `query:"run_id"`
	RunAttempt         string `query:"run_attempt"`
	RecordKey          string `query:"record_key"`
}

func (q deploysV2Query) key() deployKeyQuery {
	return deployKeyQuery{
		Program: q.Program, OriginRepositoryID: q.OriginRepositoryID,
		RunID: q.RunID, RunAttempt: q.RunAttempt, RecordKey: q.RecordKey,
	}
}

func deployWriterOf(actor model.Actor) model.Actor {
	if actor.Kind == "session" && actor.ID == "" && actor.Owner != nil && actor.Credential != nil {
		credential := actor.Credential
		actor.Kind, actor.ID, actor.Owner = "user", *actor.Owner, nil
		actor.Proven = true
		actor.Act = &model.ActorAct{TokenID: credential.TokenID, TokenName: credential.TokenName, Scopes: credential.Scopes}
	}
	return actor.Recorded()
}

func DeployRepository(value string) (string, error) {
	owner, repo, err := refs.ParseGitHubRepo(value)
	if err != nil {
		return "", core.InputErrorf("repo", apicode.DeployInput, "repo must be owner/repo")
	}
	return strings.ToLower(owner + "/" + repo), nil
}

func DeployBuildRefusal(program, commit string) error {
	const message = "program must be 1 to 64 lowercase letters, digits or hyphens, and commit must be " + commitid.Words
	if !deployProgram.MatchString(program) {
		return core.InputErrorf("program", apicode.DeployInput, message)
	}
	if !commitid.Valid(commit) {
		return core.InputErrorf("commit", apicode.DeployInput, message)
	}
	return nil
}

func DeployProvenanceRefusal(generation *int64, imageDigest *string) error {
	if generation != nil && !validDeployGeneration(*generation) {
		return core.Errorf(apicode.DeployInput, "generation must be an integer of 1 or more")
	}
	if imageDigest != nil && !deployImageDigest.MatchString(*imageDigest) {
		return core.Errorf(apicode.DeployInput, "image_digest must be sha256: and 64 lowercase hexadecimal characters")
	}
	return nil
}

func DeployFingerprintRefusal(fingerprint *string) error {
	if fingerprint != nil && !validDeployFingerprint(*fingerprint) {
		return core.Errorf(apicode.DeployInput, "config_fingerprint must be 1 to %d characters", deployFingerprintMax)
	}
	return nil
}

func DeployTimeOf(stated *time.Time, now time.Time) (time.Time, error) {
	deployedAt := now
	if stated != nil {
		deployedAt = stated.UTC()
	}
	if deployedAt.After(now.Add(5 * time.Minute)) {
		return time.Time{}, core.Errorf(apicode.DeployInput, "deployed_at must not be more than five minutes in the future")
	}
	return deployedAt, nil
}

// ParseDeployRecorderRows parses whitespace-separated SERVICE=SESSION=REPO=PROGRAM entries.
func ParseDeployRecorderRows(value string) (core.DeployRecorderRows, error) {
	rows := make(core.DeployRecorderRows)
	for i, entry := range strings.Fields(value) {
		fields := strings.Split(entry, "=")
		if len(fields) != 4 || fields[0] == "" || fields[1] == "" {
			return nil, fmt.Errorf("entry %d must be SERVICE=SESSION=REPO=PROGRAM", i+1)
		}
		repo, err := DeployRepository(fields[2])
		if err != nil || !deployProgram.MatchString(fields[3]) {
			return nil, fmt.Errorf("entry %d must name a valid repository and program", i+1)
		}
		if fields[3] == delivery.TimelineProgram {
			return nil, fmt.Errorf("entry %d names the program %s, which the delivery timeline writes itself", i+1, fields[3])
		}
		row := core.DeployRecorderRow{Repo: repo, Program: fields[3]}
		if _, exists := rows[row]; exists {
			return nil, fmt.Errorf("entry %d repeats a deploy row", i+1)
		}
		rows[row] = core.DeployRecorderOwner{Service: fields[0], Session: fields[1]}
	}
	return rows, nil
}

func (s *Server) createDeployV2(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	deploy, created, err := s.recordDeploy(r, actor, core.V2Body[DeployInput](r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, deployStatus(created), deploy)
}

func deployStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

func (s *Server) recordDeploy(r *http.Request, actor model.Actor, input DeployInput) (model.Deploy, bool, error) {
	ctx := r.Context()
	repo, err := DeployRepository(input.Repo)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if err := DeployBuildRefusal(input.Program, input.Commit); err != nil {
		return model.Deploy{}, false, err
	}
	if err := s.Deps.DeployRecorderRows.Refusal(actor, repo, input.Program); err != nil {
		return model.Deploy{}, false, err
	}
	if err := DeployProvenanceRefusal(input.Generation, input.ImageDigest); err != nil {
		return model.Deploy{}, false, err
	}
	apiform.WarnLoneCR(r.Context(), "url", input.URL)
	if input.ConfigFingerprint != nil {
		apiform.WarnLoneCR(r.Context(), "config_fingerprint", *input.ConfigFingerprint)
	}
	if err := DeployFingerprintRefusal(input.ConfigFingerprint); err != nil {
		return model.Deploy{}, false, err
	}
	deployedAt, err := DeployTimeOf(input.DeployedAt, s.Clock().Now().UTC())
	if err != nil {
		return model.Deploy{}, false, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return model.Deploy{}, false, err
	}
	record := model.Deploy{
		Repo: repo, Program: input.Program, Commit: input.Commit, DeployedAt: deployedAt,
		Source: "route", URL: input.URL, RecordedBy: deployWriterOf(actor),
		Generation: input.Generation, ImageDigest: input.ImageDigest, ConfigFingerprint: input.ConfigFingerprint,
	}
	if input.ApplyReceipt != nil {
		return s.recordReceiptDeploy(ctx, actor, input, record)
	}
	if err := s.refuseClosedRepository(ctx, actor, record); err != nil {
		return model.Deploy{}, false, err
	}
	stored, repeated, err := delivery.RepeatedDeploy(ctx, pool, record)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if repeated {
		return stored, false, nil
	}
	held, readErr := delivery.RepositoryHoldsCommit(ctx, s.Deps.GitHub, repo, input.Commit)
	if readErr == nil && !held {
		return model.Deploy{}, false, core.Errorf(apicode.DeployCommitUnknown, "the repository holds no such commit")
	}
	// As refuseUnknownCommit does, refuse a proof of absence, not a read that failed.
	if readErr != nil {
		slog.Info("dispatch: GitHub could not prove a deploy's commit",
			append([]any{"repo", repo, "commit", input.Commit}, apirefusal.LogFields(readErr)...)...)
	}
	deploy, created, err := delivery.RecordDeploy(ctx, pool, s.Deps.Events, record)
	if late := (*delivery.DeployNotNewest)(nil); errors.As(err, &late) {
		return model.Deploy{}, false, core.Errorf(apicode.DeployNotNewest, "%s", late.Error())
	}
	if created {
		conversationkit.PartialWriteRecipients(ctx)
	}
	return deploy, created, err
}

// refuseClosedRepository refuses a deploy of a repository whose stored rows are closed to actor, unless actor is the configured
// recorder of the program. The refusal compares nothing, so that it tells nothing of the deploys that are stored.
func (s *Server) refuseClosedRepository(ctx context.Context, actor model.Actor, record model.Deploy) error {
	if s.Deps.DeployRecorderRows.Allows(actor, record.Repo, record.Program) {
		return nil
	}
	closed := false
	if err := s.WithRowReader(ctx, func(q store.Queryer, reader delivery.RowReader) error {
		return store.AsOwnerIn(ctx, q, store.OwnerRecordsDeploys, func(q store.Queryer) (err error) {
			closed, err = delivery.RepositoryClosed(ctx, q, record.Repo, reader)
			return err
		})
	}); err != nil || !closed {
		return err
	}
	return core.Errorf(apicode.DeployNotNewest, "Dispatch does not take a deploy of this repository from you, since its deploys are closed to you. "+
		"The recorder that the deployment configures for the program can record it")
}

func (s *Server) listDeploys(w http.ResponseWriter, r *http.Request) {
	repo, deploys, err := s.deploysIn(r.Context(), r.URL.Query().Get("repo"), deployKeyOf(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, deploysResponse{Repo: repo, Deploys: deploys})
}

func (s *Server) listDeploysV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[deploysV2Query](r)
	_, deploys, err := s.deploysIn(r.Context(), query.Repo, query.key())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(deploys, query.PageQuery))
}

func (s *Server) deploysIn(ctx context.Context, value string, key deployKeyQuery) (string, []model.Deploy, error) {
	repo, err := DeployRepository(value)
	if err != nil {
		return "", nil, err
	}
	if !key.empty() {
		deploys, err := s.keyedDeploy(ctx, repo, key)
		return repo, deploys, err
	}
	return s.currentDeploysIn(ctx, repo)
}

func (s *Server) currentDeploysIn(ctx context.Context, repo string) (string, []model.Deploy, error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return "", nil, core.Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	var deploys []model.Deploy
	err := s.WithRowReader(ctx, func(q store.Queryer, reader delivery.RowReader) (err error) {
		deploys, err = delivery.ListedDeploys(ctx, q, repo, reader)
		return err
	})
	return repo, deploys, err
}
