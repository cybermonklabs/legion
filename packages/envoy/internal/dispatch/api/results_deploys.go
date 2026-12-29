package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var deployProgram = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

var deployImageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

const (
	deployFingerprintMax = 128
	// hiddenDeployStands answers alike for a hidden deploy of the program, a closed repository and a commit that Dispatch
	// does not know, so that it tells nobody which of them it is.
	hiddenDeployStands = "this deploy can't be recorded: a deploy of this program stands at or past this point, or it concerns something that you can't see. " +
		"If its commit is not on the default branch yet, try again once it is."
)

func validDeployGeneration(generation int64) bool { return generation >= 1 }

func validDeployFingerprint(fingerprint string) bool {
	length := utf8.RuneCountInString(fingerprint)
	return length >= 1 && length <= deployFingerprintMax
}

type deployInput struct {
	Repo              string     `json:"repo" required:"true"`
	Program           string     `json:"program" required:"true"`
	Commit            string     `json:"commit" required:"true"`
	DeployedAt        *time.Time `json:"deployed_at"`
	URL               string     `json:"url"`
	Generation        *int64     `json:"generation"`
	ImageDigest       *string    `json:"image_digest"`
	ConfigFingerprint *string    `json:"config_fingerprint"`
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

type deploysV2Query struct {
	pageQuery
	Repo string `query:"repo"`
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

func deployRepository(value string) (string, error) {
	owner, repo, err := refs.ParseGitHubRepo(value)
	if err != nil {
		return "", errorf(apicode.DeployInput, "repo must be owner/repo")
	}
	return strings.ToLower(owner + "/" + repo), nil
}

// everyDeployProgram stands in a recorder's row for each program of the repository that has no row of its own. No program
// has that name.
const everyDeployProgram = "*"

type deployRecorderRow struct{ repo, program string }
type deployRecorderOwner struct{ service, session string }

// DeployRecorderRows names the one verified workflow and session allowed to write each row.
// Its zero value grants nothing.
type DeployRecorderRows map[deployRecorderRow]deployRecorderOwner

// ParseDeployRecorderRows parses whitespace-separated SERVICE=SESSION=REPO=PROGRAM entries, whose program can be
// everyDeployProgram.
func ParseDeployRecorderRows(value string) (DeployRecorderRows, error) {
	rows := make(DeployRecorderRows)
	for i, entry := range strings.Fields(value) {
		fields := strings.Split(entry, "=")
		if len(fields) != 4 || fields[0] == "" || fields[1] == "" {
			return nil, fmt.Errorf("entry %d must be SERVICE=SESSION=REPO=PROGRAM", i+1)
		}
		repo, err := deployRepository(fields[2])
		if err != nil || fields[3] != everyDeployProgram && !deployProgram.MatchString(fields[3]) {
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
	if !ok {
		owner, ok = rows[deployRecorderRow{repo, everyDeployProgram}]
	}
	return ok && actor.Proven && actor.Service != nil && *actor.Service == owner.service && actor.ID == owner.session
}

func (s *server) createDeploy(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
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

func (s *server) createDeployV2(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	deploy, created, err := s.recordDeploy(r, actor, v2Body[deployInput](r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, deployStatus(created), deploy)
}

func deployStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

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
	recorder := s.deps.DeployRecorderRows.allows(actor, repo, input.Program)
	stored, repeated, err := s.readRepeatedDeploy(ctx, pool, record, recorder)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if repeated {
		return stored, false, nil
	}
	var held bool
	var readErr error
	if recorder {
		held, readErr = delivery.RepositoryHoldsCommit(ctx, s.deps.GitHub, repo, input.Commit)
	} else if held, readErr, err = s.askRepositoryHoldsCommit(ctx, s.deps.GitHub, repo, input.Commit); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if readErr == nil && !held {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployCommitUnknown, "the repository holds no such commit")
	}
	// As refuseUnknownCommit does, refuse a proof of absence, not a read that failed.
	if readErr != nil {
		slog.Info("dispatch: GitHub could not prove a deploy's commit", "repo", repo, "commit", input.Commit, "error", readErr)
	}
	var deploy displaymodel.Deploy
	var created bool
	if recorder {
		deploy, created, err = delivery.RecordConfiguredDeploy(ctx, pool, s.deps.Events, record)
	} else {
		if mayMissProject(viewerOrNobody(ctx, true)) {
			s.branches.LearnOnDefaultBranch(ctx, pool, s.deps.GitHub, repo, input.Commit, s.resultsNow())
		}
		var viewer model.Viewer
		deploy, created, err = delivery.RecordAdmittedDeploy(ctx, pool, s.deps.Events, record, func(ctx context.Context, tx pgx.Tx) (err error) {
			viewer, err = s.admitDeployWriteAfterLock(ctx, tx, repo, input.Program)
			return err
		}, func(ctx context.Context, tx pgx.Tx, id int64) error {
			return acceptDeployCommit(ctx, tx, viewer, id)
		})
	}
	late := (*delivery.DeployNotNewest)(nil)
	if errors.As(err, &late) {
		noteRefusalItem(ctx, refusalItem{Table: "deploys", ID: strconv.FormatInt(late.BlockingDeployID(), 10)})
		return displaymodel.Deploy{}, false, errorf(apicode.DeployNotNewest, "%s", late.Error())
	}
	if !recorder {
		if refused, policy := privilegeRefusal(err); policy && (refused.TableName == "deploys" || strings.Contains(refused.Message, `"deploys"`)) {
			return displaymodel.Deploy{}, false, errorf(apicode.DeployNotNewest, hiddenDeployStands)
		}
	}
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if created {
		partialWriteRecipients(ctx)
	}
	return deploy, created, nil
}

func (s *server) readRepeatedDeploy(ctx context.Context, pool *store.Pool, record displaymodel.Deploy, recorder bool) (displaymodel.Deploy, bool, error) {
	if recorder {
		var stored displaymodel.Deploy
		var repeated bool
		err := store.AsOwnerIn(ctx, pool, store.OwnerRecordsConfiguredDeploy, func(q store.Queryer) error {
			var err error
			stored, repeated, err = delivery.RepeatedDeploy(ctx, q, record)
			return err
		})
		return stored, repeated, err
	}
	if !viewerHidesRows(ctx) {
		return delivery.RepeatedDeploy(ctx, pool, record)
	}
	ctx, tx, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := s.admitDeployWriteOn(ctx, tx, viewer, record.Repo, record.Program); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	return delivery.RepeatedDeploy(ctx, tx, record)
}

func (s *server) admitDeployWriteAfterLock(ctx context.Context, tx pgx.Tx, repo, program string) (model.Viewer, error) {
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil || access.SeesEveryRow(viewer) {
		return viewer, err
	}
	if err := store.SetViewer(ctx, tx, storeViewerOf(viewer)); err != nil {
		return viewer, err
	}
	return viewer, s.admitDeployWriteOn(ctx, tx, viewer, repo, program)
}

func mayMissProject(viewer model.Viewer) bool {
	return !access.SeesEveryRow(viewer) && !viewer.EveryProject
}

// acceptDeployCommit refuses a stored deploy whose commit Dispatch does not know. The row policy does so only where a
// hidden project names the repository, and a caller who could tell the two apart would find those repositories.
func acceptDeployCommit(ctx context.Context, tx pgx.Tx, viewer model.Viewer, id int64) error {
	if !mayMissProject(viewer) {
		return nil
	}
	var known bool
	if err := tx.QueryRow(ctx, `select words_unread is false from deploys where id = $1`, id).Scan(&known); err != nil {
		return fmt.Errorf("read whether the deploy's commit is known: %w", err)
	}
	if !known {
		return errorf(apicode.DeployNotNewest, hiddenDeployStands)
	}
	return nil
}

// admitDeployWriteOn refuses alike whatever the post names: an answer that depended on a comparison
// with a hidden deploy would let its caller find that deploy's commit, time or generation, and one
// that depended on the programs of a closed repository would let its caller find those.
func (s *server) admitDeployWriteOn(ctx context.Context, q store.Queryer, viewer model.Viewer, repo, program string) error {
	var closed bool
	if err := q.QueryRow(ctx, `select $1 = any(public.dispatch_viewer_closed_repositories())`, repo).Scan(&closed); err != nil {
		return fmt.Errorf("read whether the deploy's repository is closed to its caller: %w", err)
	}
	if closed {
		return errorf(apicode.DeployNotNewest, hiddenDeployStands)
	}
	var ids []int64
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsRepositoryReferences, func(metadata store.Queryer) error {
		rows, err := metadata.Query(ctx, `select id from deploys where repo = $1 and program = $2`, repo, program)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}); err != nil || len(ids) == 0 {
		return err
	}
	readable, err := s.readsEveryDeploy(ctx, q, viewer, ids)
	if err == nil && !readable {
		err = errorf(apicode.DeployNotNewest, hiddenDeployStands)
	}
	return err
}

func (s *server) readsEveryDeploy(ctx context.Context, q store.Queryer, viewer model.Viewer, ids []int64) (bool, error) {
	var readable int
	if err := q.QueryRow(ctx, `select count(*) from deploys where id = any($1::bigint[])`, ids).Scan(&readable); err != nil || readable != len(ids) {
		return false, err
	}
	admitted, err := s.admittedDeploys(ctx, q, viewer, ids)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if !admitted[id] {
			return false, nil
		}
	}
	return true, nil
}

func (s *server) listDeploys(w http.ResponseWriter, r *http.Request) {
	repo, deploys, err := s.currentDeploysIn(r.Context(), r.URL.Query().Get("repo"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, deploysResponse{Repo: repo, Deploys: deploys})
}

func (s *server) listDeploysV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[deploysV2Query](r)
	_, deploys, err := s.currentDeploysIn(r.Context(), query.Repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(deploys, query.pageQuery))
}

func (s *server) currentDeploysIn(ctx context.Context, value string) (string, []displaymodel.Deploy, error) {
	repo, err := deployRepository(value)
	if err != nil {
		return "", nil, err
	}
	ctx, tx, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback(ctx)
	deploys, err := s.currentDeploysOn(ctx, tx, viewer, repo)
	return repo, deploys, err
}

type deployItemReference struct {
	id       int64
	admitted bool
	repo     *string
	number   *int
}

func (s *server) currentDeploysOn(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string) ([]displaymodel.Deploy, error) {
	deploys, err := delivery.CurrentDeploys(ctx, q, repo)
	if err != nil || len(deploys) == 0 {
		return deploys, err
	}
	ids := make([]int64, len(deploys))
	for i, deploy := range deploys {
		ids[i] = deploy.ID
	}
	admitted, err := s.admittedDeploys(ctx, q, viewer, ids)
	if err != nil {
		return nil, err
	}
	visible := deploys[:0]
	for _, deploy := range deploys {
		if admitted[deploy.ID] {
			visible = append(visible, deploy)
		}
	}
	return visible, nil
}

func (s *server) admittedDeploys(ctx context.Context, q store.Queryer, viewer model.Viewer, ids []int64) (map[int64]bool, error) {
	references, err := s.readDeployItemReferences(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	admitted := make(map[int64]bool, len(ids))
	var pulls []delivery.PullRequestKey
	places := make(map[delivery.PullRequestKey]int)
	for _, reference := range references {
		admitted[reference.id] = reference.admitted
		if reference.number == nil || viewer.EveryProject {
			continue
		}
		pull := delivery.PullRequestKey{Repo: refs.RepoKey(*reference.repo), Number: *reference.number}
		if _, seen := places[pull]; !seen {
			places[pull] = len(pulls)
			pulls = append(pulls, pull)
		}
	}
	if len(pulls) > 0 {
		uses, err := s.readPullRequestItemUses(ctx, q, viewer, pulls)
		if err != nil {
			return nil, err
		}
		for _, reference := range references {
			if reference.number == nil {
				continue
			}
			pull := delivery.PullRequestKey{Repo: refs.RepoKey(*reference.repo), Number: *reference.number}
			use := uses[places[pull]]
			if use.Hidden || use.UnobservedKind {
				admitted[reference.id] = false
			}
		}
	}
	return admitted, nil
}

func (s *server) readDeployItemReferences(ctx context.Context, q store.Queryer, ids []int64) ([]deployItemReference, error) {
	viewer := store.RowSecurityViewer{
		Projects: "(select public.dispatch_viewer_projects())",
		Open:     "(select public.dispatch_viewer_open())",
		Parties:  "(select public.dispatch_viewer_parties())",
	}
	deploySeen, err := store.RowSecurityTargetPredicate(store.RowSecurityClasses, "deploys", "d", viewer)
	if err != nil {
		return nil, err
	}
	runSeen, err := store.RowSecurityTargetPredicate(store.RowSecurityClasses, "delivery_runs", "r", viewer)
	if err != nil {
		return nil, err
	}
	var references []deployItemReference
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsRepositoryReferences, func(metadata store.Queryer) error {
		rows, err := metadata.Query(ctx, `select d.id,
				coalesce((`+deploySeen+`)
					and not exists (select from delivery_runs r
						where d.source = 'delivery_run' and lower(r.repo) = lower(d.repo) and r.run_id = d.run_id
							and not coalesce((`+runSeen+`), false)), false),
				item.repo, item.pr_number
			from deploys d
			left join delivery_runs item on d.source = 'delivery_run' and lower(item.repo) = lower(d.repo)
				and item.run_id = d.run_id and item.pr_number is not null
			where d.id = any($1::bigint[])`, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var reference deployItemReference
			if err := rows.Scan(&reference.id, &reference.admitted, &reference.repo, &reference.number); err != nil {
				return err
			}
			references = append(references, reference)
		}
		return rows.Err()
	})
	return references, err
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
