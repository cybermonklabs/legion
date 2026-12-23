package api

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type workAcceptance struct {
	Repo          string
	Number        int64
	Head, BaseRef *string
	Stored        string
	Standing      engineevent.EngineAcceptanceStanding
}

func (s *server) recordWorkAcceptance(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, in engineevent.EngineAcceptanceRequest) (engineevent.EngineHTTPAnswer, error) {
	var zero engineevent.EngineHTTPAnswer
	rows, err := tx.Query(ctx, `select distinct b.repo,b.number from work_pr_bindings b
		join pull_request_heads h on lower(h.repo)=b.repo and h.number=b.number and h.read_via is null
		where b.issue_key=$1 and b.task_id=$2 and lower(h.head_sha)=lower($3) and h.state='open'
		order by b.repo,b.number`, issue.Key, in.TaskID, in.AcceptedCommit)
	if err != nil {
		return zero, err
	}
	pulls, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Repo   string
		Number int64
	}])
	if err != nil {
		return zero, err
	}
	if len(pulls) == 0 {
		return engineAnswerRefused("revision_moved"), nil
	}
	var first string
	for _, pull := range pulls {
		id := uuid.NewString()
		if first == "" {
			first = id
		}
		var receipt int64
		if err := tx.QueryRow(ctx, `insert into work_acceptance_receipts
			(evidence_id,issue_key,task_id,repo,number,accepted_commit,work_round,run_epoch,mode_epoch,author)
			values ($1,$2,$3,$4,$5,lower($6),$7,$8,$9,$10) returning receipt_revision`, id, issue.Key, in.TaskID, pull.Repo, pull.Number, in.AcceptedCommit,
			in.WorkRound, issue.RunEpoch, issue.ModeEpoch, actor.Recorded()).Scan(&receipt); err != nil {
			return zero, err
		}
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged,
			evidenceStandingPayload("acceptance", id, "holds", in.TaskID, in.WorkRound, pull.Repo, strings.ToLower(in.AcceptedCommit), receipt, nil)); err != nil {
			return zero, err
		}
	}
	return committedWorkFactAnswer(engineevent.EngineRequestAcceptanceResult{EvidenceID: first, Standing: "holds"})
}

func evidenceStandingPayload(kind, id, state, task string, round int64, repo, commit string, revision int64, independent *bool) any {
	payload := engineevent.EvidenceStandingChangedArchitect{}.Payload
	payload.EvidenceKind, payload.EvidenceID, payload.Standing, payload.TaskID = kind, id, state, task
	payload.WorkRound, payload.ReceiptRevision, payload.Independent = round, revision, independent
	payload.Subject.Repo, payload.Subject.Commit = repo, commit
	return payload
}

func readWorkAcceptances(ctx context.Context, q queryer, issue string) ([]workAcceptance, error) {
	rows, err := q.Query(ctx, `select b.repo,b.number,h.head_sha,h.base_ref,b.task_id,
		coalesce(a.work_round,1),a.evidence_id::text,a.accepted_commit,a.receipt_revision,coalesce(a.standing,'')
		from work_pr_bindings b join issues i on i.key=b.issue_key
		left join lateral (select head_sha,base_ref from pull_request_heads h
			where lower(h.repo)=b.repo and h.number=b.number and h.read_via is null and h.state in ('open','merged')
			order by (h.repo=b.repo) desc,h.repo limit 1) h on true
		left join lateral (select work_round,evidence_id,accepted_commit,receipt_revision,standing from work_acceptance_receipts a
			where a.issue_key=i.key and a.task_id=b.task_id and a.repo=b.repo and a.number=b.number
			and a.run_epoch=i.run_epoch and a.mode_epoch=i.mode_epoch order by a.receipt_revision desc limit 1) a on true
		where i.key=$1 order by b.task_id,b.repo,b.number`, issue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (workAcceptance, error) {
		var item workAcceptance
		a := &item.Standing
		err := r.Scan(&item.Repo, &item.Number, &item.Head, &item.BaseRef, &a.TaskID, &a.WorkRound, &a.EvidenceID, &a.AcceptedCommit, &a.ReceiptRevision, &item.Stored)
		return item, err
	})
}

func (g *GateReader) acceptanceStandingOf(ctx context.Context, issue, repo string, head, base, accepted *string) string {
	if head == nil || !commitid.Valid(*head) {
		return "unread"
	}
	if accepted == nil {
		return "unread"
	}
	if strings.EqualFold(*head, *accepted) {
		return "holds"
	}
	if g.worker == nil || base == nil || *base == "" {
		return "unread"
	}
	baseCommit := *base
	if !commitid.Valid(baseCommit) {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || g.s.deps.GitHub == nil {
			return "unread"
		}
		token, err := g.contentsToken(ctx, owner, name, repo)
		if err != nil {
			return "unread"
		}
		baseCommit, err = g.s.deps.GitHub.Branch(ctx, token, owner, name, *base)
		if err != nil {
			return "unread"
		}
	}
	carries, err := g.acceptanceCarries(ctx, issue, repo, baseCommit, []conflicts.ForwardMergePair{{From: *accepted, To: *head}})
	if err != nil {
		return "unread"
	}
	if carries {
		return "holds"
	}
	return "stale"
}

func (g *GateReader) engineAcceptanceAt(ctx context.Context, issue, head, repo, base string, number int) (state string, engine bool, err error) {
	q := g.s.deps.Store.Pool
	if err = q.QueryRow(ctx, `select exists (select 1 from work_session_requests where issue_key=$1 and runtime_handle is not null)
		or exists (select 1 from work_delivery_sets where issue_key=$1)`, issue).Scan(&engine); err != nil || !engine {
		return "", engine, err
	}
	var accepted *string
	err = q.QueryRow(ctx, `select a.accepted_commit from work_pr_bindings b join issues i on i.key=b.issue_key
		join work_acceptance_receipts a on a.issue_key=i.key and a.repo=b.repo and a.number=b.number and a.task_id=b.task_id
		and a.run_epoch=i.run_epoch and a.mode_epoch=i.mode_epoch
		where b.issue_key=$1 and b.repo=lower($2) and b.number=$3 order by a.receipt_revision desc limit 1`, issue, repo, number).Scan(&accepted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "pending", true, nil
	}
	if err != nil {
		return "", true, err
	}
	return g.acceptanceStandingOf(ctx, issue, repo, &head, &base, accepted), true, nil
}
