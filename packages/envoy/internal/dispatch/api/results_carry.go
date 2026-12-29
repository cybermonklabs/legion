package api

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const resultCarryDescription = "Record a pass carried from an earlier commit. Send check, commit, carried_from, reason (one nonblank line of at most 300 characters), and optionally actor and screenshots. Other members and malformed carries are 400 RESULT_INPUT. " +
	"Both distinct commits must be heads or former heads of the same open or merged pull request of the issue (409 CARRY_SOURCE_NOT_IN_PULL_REQUEST). " +
	"The earlier commit must have a standing pass at the current check revision (409 CARRY_SOURCE_HAS_NO_PASS). " +
	"A CI job check is 409 CHECK_PROVED_BY_CI, and a live check is 409 CHECK_CANNOT_BE_CARRIED. " +
	"While a project is private or a person restricted, Dispatch must have read the whole pull request and stored who may read the pass: until then a carry is 409 CHECK_CONTENDED with Retry-After. " +
	"It is 409 CHECK_CANNOT_BE_CARRIED where GitHub does not give the pull request, or where the earlier pass was itself carried before that read. " +
	"Unlike a fresh result, a carry uses only Dispatch's stored pull request and result records, not GitHub, and copies the earlier pass's run, surface and negative control. " +
	"The copied negative_control must be nonblank (400 NEGATIVE_CONTROL_REQUIRED). " +
	"Dispatch records an ordinary pass at commit, with carried_from and the observed text carried from <earlier commit>: <reason>."

type carryCheckResultInput struct {
	Actor       *model.Actor `json:"actor"`
	Check       string       `json:"check" required:"true"`
	Commit      string       `json:"commit" required:"true"`
	CarriedFrom string       `json:"carried_from" required:"true" description:"An earlier head of the same pull request where the pass still stands."`
	Reason      string       `json:"reason" required:"true" description:"One nonblank line explaining why the pass still holds."`
	Screenshots []string     `json:"screenshots"`
}

func (s *server) recordResultCarry(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if write, ok := s.readResultCarry(w, r); ok {
		s.recordCheckResultFrom(w, r, write)
	}
}

func (s *server) dryRunResultCarry(w http.ResponseWriter, r *http.Request) {
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	if write, ok := s.readResultCarry(w, r); ok {
		s.dryRunCheckResultFrom(w, r, write)
	}
}

func (s *server) readResultCarry(w http.ResponseWriter, r *http.Request) (resultWrite, bool) {
	input := v2Body[carryCheckResultInput](r)
	write, err := input.resultWrite(v2BodyBytes(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return resultWrite{}, false
	}
	return write, true
}

func (input carryCheckResultInput) resultWrite(raw []byte) (resultWrite, error) {
	if unknown := undeclaredMembers(&input, raw); len(unknown) > 0 {
		return resultWrite{}, errorf(apicode.ResultInput, "the carry does not take: %s", strings.Join(unknown, ", "))
	}
	if !commitid.Valid(input.CarriedFrom) || input.CarriedFrom == input.Commit {
		return resultWrite{}, errorf(apicode.ResultInput, "carried_from must differ from commit and must be a full commit: "+commitid.Words)
	}
	if strings.TrimSpace(input.Reason) == "" || strings.ContainsAny(input.Reason, "\r\n\u0085\u2028\u2029") || utf8.RuneCountInString(input.Reason) > contracts.ResultCarryReasonMax {
		return resultWrite{}, errorf(apicode.ResultInput, "reason must be one nonblank line of at most %d characters", contracts.ResultCarryReasonMax)
	}
	return resultWrite{
		checkResultInput: checkResultInput{Actor: input.Actor, Check: input.Check, Commit: input.Commit, Verdict: "pass", Screenshots: input.Screenshots},
		CarriedFrom:      &input.CarriedFrom,
		Reason:           input.Reason,
	}, nil
}

func carryResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(documentRefusals([]apicode.Refusal{
		undeclaredKeyRefusal, issueMissingRefusal, resultInputInvalidRefusal,
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
		{Condition: apicode.CarrySourceWithoutStandingPass, Code: apicode.CarrySourceHasNoPass},
		{Condition: apicode.CarryCommitsNotOnSamePullRequest, Code: apicode.CarrySourceNotInPullRequest},
		{Condition: apicode.CarryOfLiveCheck, Code: apicode.CheckCannotBeCarried},
		{Condition: apicode.CarryOfUnreadablePullRequest, Code: apicode.CheckCannotBeCarried},
		{Condition: apicode.CarryBeforePullRequestRead, Code: apicode.CheckContended},
		{Condition: apicode.CarryOfPassWithoutKeys, Code: apicode.CheckContended},
	}...), more...)
}

func (s *server) prepareResultCarry(ctx context.Context, q queryer, check resolvedCheck, input *resultWrite) (*string, error) {
	if docs.CarriesCICheck(check.Attributes) {
		return nil, errorf(apicode.CheckProvedByCI, "check %s names CI job %q, so its pass does not carry; obtain a new result at %s", check.BlockID, check.Attributes.CICheck, input.Commit)
	}
	if check.Attributes.Subject == "production" || check.Attributes.Subject == "graph" {
		return nil, errorf(apicode.CheckCannotBeCarried, "check %s reads a live system; run it again and record a new result", check.BlockID)
	}
	if pool, pooled := q.(*store.Pool); pooled && pool.IsRequest() {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback(ctx)
		if ctx, _, err = snapshotViewerOf(ctx, tx); err != nil {
			return nil, err
		}
		q = tx
	}
	from := *input.CarriedFrom
	head, itemTargets, err := s.resultCarryHead(ctx, q, check.IssueKey, from, input.Commit)
	if err != nil {
		return nil, err
	}
	repo := head.Repo
	if repo == "" {
		return nil, errorf(apicode.CarrySourceNotInPullRequest,
			"%s and %s are not known heads of the same open or merged pull request of %s; run the check and record a new result", from, input.Commit, check.IssueKey)
	}

	atSource := displaymodel.CheckBlock{
		ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256,
		When: docs.CheckWhenBeforeMerge,
	}
	rows, err := q.Query(ctx, `
		select `+checkResultColumns+`
		from check_results
		where check_artifact_id = $1 and check_block_id = $2 and commit_sha = $3
		  and not exists (select from check_result_retractions where result_id = check_results.id)
		order by created_at desc, id desc`, check.ArtifactID, check.BlockID, from)
	if err != nil {
		return nil, err
	}
	basis := model.ResultCommitStands{Answer: model.CommitAtBasis}
	for rows.Next() {
		result, err := scanCheckResult(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		result.CommitStands = &basis
		atSource.Results = append(atSource.Results, result)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var words checkWordsMemo
	if err := words.annotate(ctx, q, &atSource); err != nil {
		return nil, err
	}
	state := subjectState(atSource, model.CheckBasis{Commit: from}, repo, false, passAndFailCommits(atSource), nil)
	if state.Answer != model.PassStandsYes {
		return nil, errorf(apicode.CarrySourceHasNoPass,
			"check %s has no standing pass at %s for its current revision (state %s: %s)", check.BlockID, from, state.Answer, state.Reason)
	}
	var source *displaymodel.CheckResult
	if len(state.Results) > 0 {
		for i := range atSource.Results {
			if atSource.Results[i].ID == state.Results[0] {
				source = &atSource.Results[i]
				break
			}
		}
	}
	if source == nil {
		return nil, fmt.Errorf("standing pass of %s at %s was not found in its source rows", check.BlockID, from)
	}
	var protection displaymodel.SearchProtection
	if err := q.QueryRow(ctx, `
		select s.run, s.surface, s.negative_control, coalesce(s.project_key, i.project_key),
		       s.target_project_keys, coalesce(s.target_owner_required, false), s.target_parties
		from check_results s
		left join issues i on i.key = s.issue_key
		where s.id = $1::uuid
	`, source.ID).Scan(
		&input.Run, &input.Surface, &input.NegativeControl, &protection.Project,
		&protection.TargetProjectKeys, &protection.TargetOwnerRequired, &protection.TargetParties,
	); err != nil {
		return nil, err
	}
	if err := refuseCarryOfUnreadWords(ctx, q, check.BlockID, input, head, protection.TargetProjectKeys, itemTargets); err != nil {
		return nil, err
	}
	input.carryProtection = goingCopyProtection{}
	input.carryProtection.add(protection)
	input.carryProtection.projects = append(input.carryProtection.projects, itemTargets...)
	input.Observed = "carried from " + from + ": " + input.Reason
	ownRepo, err := refs.IssueRepository(ctx, q, check.IssueKey)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(repo, deref(ownRepo)) {
		return &repo, nil
	}
	return nil, nil
}

func (s *server) resultCarryHead(ctx context.Context, q queryer, issue, from, to string) (delivery.AttributedHead, []string, error) {
	if !s.deps.Store.Pool.IsRequest() {
		repo, err := s.deps.Attributor.SharedPullRequestHeadRepo(ctx, q, issue, from, to)
		return delivery.AttributedHead{Repo: repo}, nil, err
	}
	var head delivery.AttributedHead
	var targets []string
	err := s.withRawItemViewer(ctx, q, func(readCtx context.Context) error {
		var err error
		head, targets, _, err = s.deps.Attributor.SharedPullRequestItem(readCtx, q, issue, from, to)
		return err
	})
	return head, targets, err
}

// hidesUnreadWords reports whether targets hold the key of a pull request whose words Dispatch has not read, while
// something is hidden from somebody. Such words can name any project, and a copy keeps that key after they are read, so
// nothing of the pull request is copied then.
func hidesUnreadWords(ctx context.Context, q store.Queryer, targets []string) (bool, error) {
	if !slices.Contains(targets, store.EveryProjectTarget) {
		return false, nil
	}
	return access.RecipientAccessRequired(ctx, q)
}

// The delivery reconcile reads the words that are still owed.
const unreadWordsRetryAfter = int(delivery.ReconcileInterval / time.Second)

// refuseCarryOfUnreadWords refuses a carry through head where hidesUnreadWords says so of source, the targets of the pass,
// or of item, those of the pull request. Another try helps only while the words can still come: a pass that was itself
// carried without them keeps their key for good. No refusal names the pull request, since the caller sent the commits.
func refuseCarryOfUnreadWords(ctx context.Context, q store.Queryer, check string, input *resultWrite, head delivery.AttributedHead, source, item []string) error {
	hides, err := hidesUnreadWords(ctx, q, slices.Concat(source, item))
	if err != nil || !hides {
		return err
	}
	from, to := *input.CarriedFrom, input.Commit
	if slices.Contains(source, store.EveryProjectTarget) {
		return errorf(apicode.CheckCannotBeCarried,
			"the pass of check %s at %s was itself carried before Dispatch had read all of its pull request from GitHub, so it cannot be carried to %s; run the check at %s and record a new result",
			check, from, to, to)
	}
	var gone bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsRepositoryReferences, func(q store.Queryer) error {
		var err error
		gone, err = delivery.PullRequestWordsGone(ctx, q, delivery.PullRequestKey{Repo: cmp.Or(head.PullRepo, head.Repo), Number: head.Number})
		return err
	}); err != nil {
		return err
	}
	if gone {
		return errorf(apicode.CheckCannotBeCarried,
			"the pass of check %s at %s cannot be carried to %s, because Dispatch could not read all of their pull request from GitHub; run the check at %s and record a new result",
			check, from, to, to)
	}
	refusal := errorf(apicode.CheckContended,
		"the pass of check %s at %s cannot be carried to %s yet, because Dispatch has not read all of their pull request from GitHub, so nothing was recorded: retry",
		check, from, to)
	refusal.retryAfter = unreadWordsRetryAfter
	return refusal
}

// unfilledPasses are the passes of check at commit that have no keys yet. The stamp of a carry takes its keys from each
// pass there, not only from the one whose words it copies.
func unfilledPasses(ctx context.Context, q store.Queryer, check checkBlockRef, commit string) ([]displaymodel.SearchProtection, error) {
	var unfilled []displaymodel.SearchProtection
	err := store.AsOwnerIn(ctx, q, store.OwnerFillsCopiedSources, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select id::text, project_key, target_project_keys from check_results
			where check_artifact_id = $1 and check_block_id = $2 and commit_sha = $3 and verdict = 'pass'`, check.ArtifactID, check.BlockID, commit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var read displaymodel.SearchProtection
			if err := rows.Scan(&id, &read.Project, &read.TargetProjectKeys); err != nil {
				return err
			}
			if pass := store.SourceOf("check_results", id, read); pass.Unfilled {
				unfilled = append(unfilled, pass)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read which passes of a check have no keys: %w", err)
	}
	return unfilled, nil
}

// fillCarriedPasses gives the passes that a carry copies their keys, in transactions that end before the carry's begins.
// For a pass that could not get them, the carry decides by what can be hidden (refuseHideableWithoutKeys). An error without
// an answer ends the save: the route does not declare the rule, or the passes cannot be read, so each carry could stay without
// keys unnoticed.
func (s *server) fillCarriedPasses(ctx context.Context, check checkBlockRef, commit string) error {
	unfilled, err := unfilledPasses(ctx, s.deps.Store.Pool, check, commit)
	if err != nil {
		return err
	}
	stand, err := s.deps.Store.FillSources(asof.WithoutCut(ctx), unfilled)
	if err != nil && stand == nil {
		return err
	}
	if err != nil {
		slog.Warn("dispatch: the passes that a carry copies could not be given their keys", "error", err)
	}
	return nil
}

// refuseHideableWithoutKeys refuses a carry of a pass without keys once anything can be hidden from somebody, since every
// full member reads a row without keys. Before that the copy is stored without them too, and the key fill gives it those
// of its pass.
func refuseHideableWithoutKeys(ctx context.Context, q store.Queryer, check checkBlockRef, from, to string) error {
	unfilled, err := unfilledPasses(ctx, q, check, from)
	if err != nil || len(unfilled) == 0 {
		return err
	}
	hides, err := access.RecipientAccessRequired(ctx, q)
	if err != nil || !hides {
		return err
	}
	return refusedWithoutKeys(check, from, to)
}

func refusedWithoutKeys(check checkBlockRef, from, to string) error {
	refusal := errorf(apicode.CheckContended,
		"the pass of check %s at %s cannot be carried to %s yet, because Dispatch has not stored yet who may read it, so nothing was recorded: retry",
		check.BlockID, from, to)
	refusal.retryAfter = checkContendedRetryAfter
	return refusal
}

// lacksResultKeys reports whether err is the database's refusal of a result without keys.
func lacksResultKeys(err error) bool {
	name, _, _ := store.RowSecurityKeyCheck(store.RowSecurityClasses, "check_results")
	state := store.ReadSQLState(err)
	return state.Is(pgerrcode.CheckViolation) && state.PgError().ConstraintName == name
}
