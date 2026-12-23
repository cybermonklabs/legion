package api

import (
	"context"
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
	SettledHead   *string
	Head, BaseRef *string
	Merged        bool
	Stored        string
	Standing      engineevent.EngineAcceptanceStanding
}

func (s *server) recordWorkAcceptance(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor, in engineevent.EngineAcceptanceRequest) (engineevent.EngineHTTPAnswer, error) {
	var zero engineevent.EngineHTTPAnswer
	pulls, err := matchingWorkPullRequests(ctx, tx, issue.Key, in.TaskID, in.AcceptedCommit)
	if err != nil {
		return zero, err
	}
	answer := engineevent.EngineRequestAcceptanceResult{Standing: "unread"}
	if len(pulls) == 0 {
		if _, err := tx.Exec(ctx, `insert into work_acceptance_receipts
			(issue_key,task_id,accepted_commit,work_round,run_epoch,mode_epoch,author,standing)
			values ($1,$2,lower($3),$4,$5,$6,$7,'unread')`,
			issue.Key, in.TaskID, in.AcceptedCommit, in.WorkRound, issue.RunEpoch, issue.ModeEpoch, actor.Recorded()); err != nil {
			return zero, err
		}
		return committedWorkFactAnswer(answer)
	}
	var settle bool
	for _, pull := range pulls {
		id, standing := uuid.NewString(), "holds"
		if !pull.Current {
			settle, standing = true, "unread"
		}
		if answer.EvidenceID == nil {
			answer.EvidenceID, answer.Standing = &id, standing
		}
		var receipt int64
		if err := tx.QueryRow(ctx, `insert into work_acceptance_receipts
			(evidence_id,issue_key,task_id,repo,number,accepted_commit,work_round,run_epoch,mode_epoch,author,standing,standing_head)
			values ($1,$2,$3,$4,$5,lower($6),$7,$8,$9,$10,$11,case when $11='holds' then lower($6) end)
			returning receipt_revision`, id, issue.Key, in.TaskID, pull.Repo, pull.Number, in.AcceptedCommit,
			in.WorkRound, issue.RunEpoch, issue.ModeEpoch, actor.Recorded(), standing).Scan(&receipt); err != nil {
			return zero, err
		}
		architect, engine := evidenceStandingEnvelopes(issue, "acceptance", id, standing, in.TaskID, in.WorkRound, pull.Repo, strings.ToLower(in.AcceptedCommit), receipt, nil)
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventEvidenceStandingChanged, architect, engine); err != nil {
			return zero, err
		}
	}
	if settle {
		if _, err := tx.Exec(ctx, `select check_states_owe($1)`, issue.Key); err != nil {
			return zero, err
		}
	}
	return committedWorkFactAnswer(answer)
}

type workHeadMatch struct {
	Repo    string
	Number  int64
	Current bool
}

func matchingWorkPullRequests(ctx context.Context, q queryer, issue, task, commit string) ([]workHeadMatch, error) {
	rows, err := q.Query(ctx, `select b.repo,b.number,coalesce(h.head_sha=lower($3),false) from work_pr_bindings b
		left join lateral (select head_sha from pull_request_heads h where lower(h.repo)=b.repo and h.number=b.number
			and h.read_via is null and h.state in ('open','merged') order by (h.repo=b.repo) desc,h.repo limit 1) h on true
		where b.issue_key=$1 and b.task_id=$2 and (h.head_sha=lower($3) or exists (
			select 1 from pull_request_former_heads f where lower(f.repo)=b.repo and f.number=b.number and f.head_sha=lower($3)))
		order by b.repo,b.number`, issue, task, commit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[workHeadMatch])
}

func evidenceStandingEnvelopes(issue engineIssue, kind, id, state, task string, round int64, repo, commit string, revision int64, independent *bool) (engineevent.EvidenceStandingChangedArchitect, engineevent.EvidenceStandingChangedEngine) {
	architect := engineevent.EvidenceStandingChangedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	payload := &architect.Payload
	payload.EvidenceKind, payload.EvidenceID, payload.Standing, payload.TaskID = kind, id, state, task
	payload.WorkRound, payload.ReceiptRevision, payload.Independent = round, revision, independent
	payload.Subject.Repo, payload.Subject.Commit = repo, commit
	engine := engineevent.EvidenceStandingChangedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
	engine.Payload.EvidenceID, engine.Payload.Standing = id, state
	return architect, engine
}

const workAcceptanceHead = `select head_sha,base_ref,state from pull_request_heads h
	where lower(h.repo)=b.repo and h.number=b.number and h.read_via is null and h.state in ('open','merged')
	order by (h.repo=b.repo) desc,h.repo limit 1`

const workAcceptanceReceipts = `a.issue_key=b.issue_key and a.task_id=b.task_id and a.repo=b.repo and a.number=b.number
	and a.evidence_id is not null and a.run_epoch=i.run_epoch and a.mode_epoch=i.mode_epoch`

const workAcceptanceEffective = `case when a.accepted_commit=h.head_sha then 'holds'
	when a.standing_head=h.head_sha then a.standing else 'unread' end`

const workAcceptanceRows = `select a.work_round,a.evidence_id,a.accepted_commit,a.receipt_revision,a.standing,a.standing_head,
	state.effective from work_acceptance_receipts a
	cross join lateral (select ` + workAcceptanceEffective + ` as effective) state
	where ` + workAcceptanceReceipts

const projectedWorkAcceptance = workAcceptanceRows + `
	order by (a.accepted_commit=h.head_sha) desc nulls last,
		case state.effective when 'holds' then 0 when 'unread' then 1 else 2 end,
		case when state.effective='unread' then a.receipt_revision end,
		a.receipt_revision desc limit 1`

func readWorkAcceptances(ctx context.Context, q queryer, issue string) ([]workAcceptance, error) {
	return readWorkAcceptanceRows(ctx, q, issue, "", 0, projectedWorkAcceptance)
}

func readWorkAcceptanceRows(ctx context.Context, q queryer, issue, repo string, number int, receipts string) ([]workAcceptance, error) {
	rows, err := q.Query(ctx, `select b.repo,b.number,h.head_sha,h.base_ref,coalesce(h.state='merged',false),b.task_id,
		coalesce(a.work_round,1),a.evidence_id::text,a.accepted_commit,a.receipt_revision,coalesce(a.standing,''),a.standing_head,
		coalesce(a.effective,'unread')
		from work_pr_bindings b join issues i on i.key=b.issue_key
		left join lateral (`+workAcceptanceHead+`) h on true
		left join lateral (`+receipts+`) a on true
		where i.key=$1 and ($2='' or (b.repo=lower($2) and b.number=$3))
		order by b.task_id,b.repo,b.number`, issue, repo, number)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (workAcceptance, error) {
		var item workAcceptance
		a := &item.Standing
		err := r.Scan(&item.Repo, &item.Number, &item.Head, &item.BaseRef, &item.Merged, &a.TaskID, &a.WorkRound, &a.EvidenceID, &a.AcceptedCommit, &a.ReceiptRevision,
			&item.Stored, &item.SettledHead, &a.Standing)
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
	baseCommit := g.acceptanceBaseCommit(ctx, repo, base)
	if baseCommit == "" {
		return "unread"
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

func (g *GateReader) acceptanceBaseCommit(ctx context.Context, repo string, base *string) string {
	if g.worker == nil || base == nil || *base == "" {
		return ""
	}
	baseCommit := *base
	if !commitid.Valid(baseCommit) {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || g.s.deps.GitHub == nil {
			return ""
		}
		token, err := g.contentsToken(ctx, owner, name, repo)
		if err != nil {
			return ""
		}
		baseCommit, err = g.s.deps.GitHub.Branch(ctx, token, owner, name, *base)
		if err != nil {
			return ""
		}
	}
	if !commitid.Valid(baseCommit) {
		return ""
	}
	return baseCommit
}

func (g *GateReader) classifyWorkAcceptances(ctx context.Context, issue, repo string, head, base *string, rows []workAcceptance) {
	if g.worker == nil || head == nil || !commitid.Valid(*head) {
		return
	}
	var pairs []conflicts.ForwardMergePair
	var byCommit map[string]int
	for _, row := range rows {
		source := row.Standing.AcceptedCommit
		if source == nil || row.Standing.Standing != "unread" {
			continue
		}
		if byCommit == nil {
			byCommit = make(map[string]int)
		}
		if _, seen := byCommit[*source]; !seen {
			byCommit[*source] = len(pairs)
			pairs = append(pairs, conflicts.ForwardMergePair{From: *source, To: *head})
		}
	}
	if len(pairs) == 0 {
		return
	}
	baseCommit := g.acceptanceBaseCommit(ctx, repo, base)
	if baseCommit == "" {
		return
	}
	response, _ := g.readAcceptanceCarries(ctx, issue, repo, baseCommit, pairs)
	for i := range rows {
		item := &rows[i].Standing
		if item.AcceptedCommit == nil || item.Standing != "unread" {
			continue
		}
		pair := byCommit[*item.AcceptedCommit]
		if pair < len(response.Answers) {
			item.Standing = acceptanceCarryStanding(pairs[pair], response.Answers[pair])
		}
	}
}

func (g *GateReader) engineAcceptanceAt(ctx context.Context, issue, head, repo, base string, number int) (state string, engine bool, err error) {
	q := g.s.deps.Store.Pool
	if err = q.QueryRow(ctx, `select exists (select 1 from work_session_requests where issue_key=$1 and runtime_handle is not null)
		or exists (select 1 from work_delivery_sets where issue_key=$1)`, issue).Scan(&engine); err != nil || !engine {
		return "", engine, err
	}
	rows, err := readWorkAcceptanceRows(ctx, q, issue, repo, number, workAcceptanceRows)
	if err != nil {
		return "", true, err
	}
	if len(rows) == 0 || rows[0].Standing.EvidenceID == nil {
		return "pending", true, nil
	}
	if rows[0].Head == nil || !strings.EqualFold(*rows[0].Head, head) {
		return "unread", true, nil
	}
	merged := rows[0].Merged
	for i := range rows {
		item := &rows[i].Standing
		if merged {
			if item.Standing == "holds" {
				return "holds", true, nil
			}
			continue
		}
		if item.AcceptedCommit != nil && strings.EqualFold(*item.AcceptedCommit, head) {
			return "holds", true, nil
		}
		item.Standing = "unread"
	}
	g.classifyWorkAcceptances(ctx, issue, repo, rows[0].Head, &base, rows)
	state = "stale"
	for _, row := range rows {
		switch row.Standing.Standing {
		case "holds":
			return "holds", true, nil
		case "unread":
			state = "unread"
		}
	}
	return state, true, nil
}
