package api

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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var deployProgram = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// deployImageDigest is the shape of a deploy's image_digest: an OCI sha256 digest.
var deployImageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// deployFingerprintMax is the longest config_fingerprint a deploy takes: a SHA-512 in hexadecimal.
const deployFingerprintMax = 128

func validDeployGeneration(generation int64) bool { return generation >= 1 }

func validDeployFingerprint(fingerprint string) bool {
	length := utf8.RuneCountInString(fingerprint)
	return length >= 1 && length <= deployFingerprintMax
}

type deployInput struct {
	Repo       string     `json:"repo" required:"true"`
	Program    string     `json:"program" required:"true"`
	Commit     string     `json:"commit" required:"true"`
	DeployedAt *time.Time `json:"deployed_at"`
	URL        string     `json:"url"`
	// Generation is the roll's number, 1 or more: a deploy that names one is keyed by its program
	// and its generation (delivery.RecordDeploy).
	Generation *int64 `json:"generation"`
	// ImageDigest is the deployed image's digest, sha256: and 64 lower-case hexadecimal characters.
	ImageDigest *string `json:"image_digest"`
	// ConfigFingerprint is a fingerprint of the deployed configuration, 1 to 128 characters.
	ConfigFingerprint *string `json:"config_fingerprint"`
}
type deployResponse struct {
	Deploy displaymodel.Deploy `json:"deploy"`
}
type deploysResponse struct {
	Repo    string                `json:"repo"`
	Deploys []displaymodel.Deploy `json:"deploys"`
}

type deploysQuery struct {
	Repo string `query:"repo" required:"true"`
}

// deploysV2Query is GET /api/v2/deploys's query: the repository, as GET /api/v1/deploys reads it,
// and one page of its programs' current deploys.
type deploysV2Query struct {
	pageQuery
	// Repo is the repository the deploys are of, owner/repo; any other value, the empty one
	// among them, is 400 DEPLOY_INPUT.
	Repo string `query:"repo"`
}

// deployWriterOf records the credential's resolved identity, never a body-selected writer.
func deployWriterOf(actor model.Actor) model.Actor {
	if actor.Kind == "session" && actor.ID == "" && actor.Owner != nil && actor.Credential != nil {
		credential := actor.Credential
		actor.Kind, actor.ID, actor.Owner = "user", *actor.Owner, nil
		actor.Proven = true
		actor.Act = &model.ActorAct{TokenID: credential.TokenID, TokenName: credential.TokenName, Scopes: credential.Scopes}
	}
	return actor.Recorded()
}

func deployRepository(value string) (string, error) {
	owner, repo, err := refs.ParseGitHubRepo(value)
	if err != nil {
		return "", errorf(apicode.DeployInput, "repo must be owner/repo")
	}
	return strings.ToLower(owner + "/" + repo), nil
}

type deployRecorderRow struct{ repo, program string }
type deployRecorderOwner struct{ service, session string }

// DeployRecorderRows names the one verified workflow and session allowed to write each row.
// Its zero value grants nothing.
type DeployRecorderRows map[deployRecorderRow]deployRecorderOwner

// ParseDeployRecorderRows parses whitespace-separated SERVICE=SESSION=REPO=PROGRAM entries.
func ParseDeployRecorderRows(value string) (DeployRecorderRows, error) {
	rows := make(DeployRecorderRows)
	for i, entry := range strings.Fields(value) {
		fields := strings.Split(entry, "=")
		if len(fields) != 4 || fields[0] == "" || fields[1] == "" {
			return nil, fmt.Errorf("entry %d must be SERVICE=SESSION=REPO=PROGRAM", i+1)
		}
		repo, err := deployRepository(fields[2])
		if err != nil || !deployProgram.MatchString(fields[3]) {
			return nil, fmt.Errorf("entry %d must name a valid repository and program", i+1)
		}
		row := deployRecorderRow{repo, fields[3]}
		if _, exists := rows[row]; exists {
			return nil, fmt.Errorf("entry %d repeats a deploy row", i+1)
		}
		rows[row] = deployRecorderOwner{fields[0], fields[1]}
	}
	return rows, nil
}

func (rows DeployRecorderRows) allows(actor model.Actor, repo, program string) bool {
	owner, ok := rows[deployRecorderRow{repo, program}]
	return ok && actor.Proven && actor.Service != nil && *actor.Service == owner.service && actor.ID == owner.session
}

// createDeploy is POST /api/v1/deploys: the record recordDeploy makes of the body, answered
// {deploy}.
func (s *server) createDeploy(w http.ResponseWriter, r *http.Request) {
	// The caller is resolved before the body is read, so a request with no credential is refused
	// whatever it sends.
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input deployInput
	if err := decodeJSON(r, &input); err != nil {
		writeError(w, r, apicode.DeployInput, err.Error())
		return
	}
	deploy, created, err := s.recordDeploy(r, actor, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, deployStatus(created), deployResponse{Deploy: deploy})
}

// createDeployV2 is POST /api/v2/deploys: the record POST /api/v1/deploys makes (recordDeploy) of
// the body the row's decoder read, answered as the deploy itself.
func (s *server) createDeployV2(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	deploy, created, err := s.recordDeploy(r, actor, v2Body[deployInput](r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, deployStatus(created), deploy)
}

// deployStatus is the status a deploy's record answers: 201 for a new deploy, 200 for the
// program's current build named again.
func deployStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

// recordDeploy records input as a program's deployed build, writer the credential's own identity
// (deployWriterOf), and answers the deploy and whether it is new. Both versions of POST deploys
// make it. It refuses 400 DEPLOY_INPUT for a repository, program, commit, deployed_at, generation,
// image_digest or config_fingerprint it does not take, 400 DEPLOY_COMMIT_UNKNOWN where GitHub proves
// the repository holds no such commit, and 409 DEPLOY_NOT_NEWEST for a deploy older than the
// program's current one, or a generation below the program's newest.
//
// A repeat, the program's current commit again with no generation or a stored generation at its
// own commit (delivery.RepeatedDeploy), is answered from the stored row before GitHub is asked,
// even where GitHub no longer holds the commit: a repeat records nothing, so a refusal would
// protect no row, and the commit was asked about when its row was recorded. A commit first
// recorded while GitHub could not be read was never proved, and its repeats are not proved either;
// the row exists already, and a repeat changes nothing stored. A generation named again at another
// commit is no repeat: GitHub is asked first, and RecordDeploy answers the generation's row.
func (s *server) recordDeploy(r *http.Request, actor model.Actor, input deployInput) (displaymodel.Deploy, bool, error) {
	ctx := r.Context()
	repo, err := deployRepository(input.Repo)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if !deployProgram.MatchString(input.Program) || !commitid.Valid(input.Commit) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployInput, "program must be 1 to 64 lowercase letters, digits or hyphens, and commit must be "+commitid.Words)
	}
	if actor.Credential != nil && actor.Credential.DeploysOnly && !s.deps.DeployRecorderRows.allows(actor, repo, input.Program) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeploysOnlyToken, "the deploy token cannot record this repository and program")
	}
	if input.Generation != nil && !validDeployGeneration(*input.Generation) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployInput, "generation must be an integer of 1 or more")
	}
	if input.ImageDigest != nil && !deployImageDigest.MatchString(*input.ImageDigest) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployInput, "image_digest must be sha256: and 64 lowercase hexadecimal characters")
	}
	warnOfALoneCR(r, "url", input.URL)
	if input.ConfigFingerprint != nil {
		warnOfALoneCR(r, "config_fingerprint", *input.ConfigFingerprint)
	}
	if input.ConfigFingerprint != nil && !validDeployFingerprint(*input.ConfigFingerprint) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployInput, "config_fingerprint must be 1 to %d characters", deployFingerprintMax)
	}
	now := s.clock().Now().UTC()
	deployedAt := now
	if input.DeployedAt != nil {
		deployedAt = input.DeployedAt.UTC()
	}
	if deployedAt.After(now.Add(5 * time.Minute)) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployInput, "deployed_at must not be more than five minutes in the future")
	}
	pool, err := s.readyPool()
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	record := displaymodel.Deploy{
		Repo: repo, Program: input.Program, Commit: input.Commit, DeployedAt: deployedAt,
		Source: "route", URL: input.URL, RecordedBy: deployWriterOf(actor),
		Generation: input.Generation, ImageDigest: input.ImageDigest, ConfigFingerprint: input.ConfigFingerprint,
	}
	stored, repeated, err := delivery.RepeatedDeploy(ctx, pool, record)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if repeated {
		return stored, false, nil
	}
	held, readErr := delivery.RepositoryHoldsCommit(ctx, s.deps.GitHub, repo, input.Commit)
	if readErr == nil && !held {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployCommitUnknown, "the repository holds no such commit")
	}
	// As refuseUnknownCommit does, refuse a proof of absence, not a read that failed.
	if readErr != nil {
		slog.Info("dispatch: GitHub could not prove a deploy's commit", "repo", repo, "commit", input.Commit, "error", readErr)
	}
	deploy, created, err := delivery.RecordDeploy(ctx, pool, s.deps.Events, record)
	if late := (*delivery.DeployNotNewest)(nil); errors.As(err, &late) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployNotNewest, "%s", late.Error())
	}
	if created {
		// A new deploy owes its deploy.recorded events, which the fan-out worker appends on the
		// issues that hold a live check of the program after this answer (delivery.RunDeployFanOut),
		// so the answer cannot name who the write reaches. A build named again records nothing
		// and owes no event.
		partialWriteRecipients(ctx)
	}
	return deploy, created, err
}

// listDeploys is GET /api/v1/deploys: every program's current deploy in the repository ?repo=
// names (currentDeploysIn).
func (s *server) listDeploys(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	repo, deploys, err := s.currentDeploysIn(r.Context(), r.URL.Query().Get("repo"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, deploysResponse{Repo: repo, Deploys: deploys})
}

// listDeploysV2 is GET /api/v2/deploys: one page of the current deploys GET /api/v1/deploys lists
// whole (currentDeploysIn), each naming its repository.
func (s *server) listDeploysV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[deploysV2Query](r)
	_, deploys, err := s.currentDeploysIn(r.Context(), query.Repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(deploys, query.pageQuery))
}

// currentDeploysIn answers the repository value names, as Dispatch stores it (deployRepository),
// and each of its programs' current deploy, ordered by program.
func (s *server) currentDeploysIn(ctx context.Context, value string) (string, []displaymodel.Deploy, error) {
	repo, err := deployRepository(value)
	if err != nil {
		return "", nil, err
	}
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return "", nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	deploys, err := delivery.CurrentDeploys(ctx, s.deps.Store.Pool, repo)
	return repo, deploys, err
}

type currentDeploysAnswer struct {
	deploys []displaymodel.Deploy
	err     error
}

func programOf(check displaymodel.CheckBlock, deploys []displaymodel.Deploy) (string, string) {
	if check.Program != "" {
		return check.Program, ""
	}
	switch len(deploys) {
	case 0:
		return "", "no_deploy"
	case 1:
		return deploys[0].Program, ""
	default:
		return "", "program_not_named"
	}
}

// readsTheLiveDeploy reports whether the present read of check compares its results with the
// current deploy of the program the check reads (withLiveDeploy, markNotCounted): a check of
// production or of the graph, read after merge or on the default branch. A read at a cut makes no
// such comparison (checksAtTheCut).
func readsTheLiveDeploy(check displaymodel.CheckBlock) bool {
	return (check.Subject == "production" || check.Subject == "graph") &&
		(check.When == checkWhenAfterMerge || check.When == checkWhenDefaultBranch)
}

func (c *comparisonReader) withLiveDeploy(ctx context.Context, check displaymodel.CheckBlock, compared comparison) comparison {
	if !readsTheLiveDeploy(check) {
		return compared
	}
	compared.live = true
	repo, answered := c.repositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		compared.deployReason = "read_failed"
		return compared
	}
	var commitRepo *string
	if scope := ciRepoScope(check); scope != "" {
		repo, commitRepo = &scope, &scope
	}
	if c.deploys == nil {
		c.deploys = map[string]currentDeploysAnswer{}
	}
	answer, held := c.deploys[*repo]
	if !held {
		answer.deploys, answer.err = delivery.CurrentDeploys(ctx, c.server.deps.Store.Pool, *repo)
		c.deploys[*repo] = answer
	}
	if answer.err != nil {
		compared.deployReason = "read_failed"
		return compared
	}
	compared.program, compared.deployReason = programOf(check, answer.deploys)
	if compared.deployReason != "" {
		return compared
	}
	for _, deploy := range answer.deploys {
		if deploy.Program == compared.program {
			compared.deploy = &displaymodel.CheckDeploy{Program: deploy.Program, Commit: deploy.Commit, DeployedAt: deploy.DeployedAt}
			compared.deployHolds = c.commitStands(ctx, check, compared, displaymodel.CheckResult{
				CommitSHA: deploy.Commit, CheckIssueKey: check.IssueKey, CommitRepo: commitRepo,
			})
			return compared
		}
	}
	compared.deployReason = "no_deploy"
	return compared
}

// markNotCounted bounds a live reading to one build and one observation interval. A named
// historical read never sets comparison.live and therefore never reads today's deploy.
func markNotCounted(check *displaymodel.CheckBlock, compared comparison) {
	if !compared.live || compared.deploy == nil {
		return
	}
	for index := range check.Results {
		result := &check.Results[index]
		switch {
		case result.CommitSHA != compared.deploy.Commit:
			result.NotCounted = "it names a commit that the current deploy of the program this check reads does not run"
		case result.CreatedAt.Before(compared.deploy.DeployedAt):
			result.NotCounted = "it was recorded before the current deploy of the program this check reads"
		}
	}
}
