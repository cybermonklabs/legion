package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const independentPassPrefix = "independent_pass:"

const independentPassCheckDescription = "For work with a selected plan or a session request, each open or merged pull request of the issue also has one required before_merge check, independent_pass:<repo>#<number>, unless the issue is assigned to the solo experiment arm. It compares with that pull request's current head and has no recorded results. It reads no/no_result when independent evidence is missing. With at, it appears only if that is the current head. The check does not require a Verification document. "
const engineRunWorkRecord = `select record_revision from work_records w where w.issue_key=$1 and (
	exists (select 1 from work_session_requests s where s.issue_key=w.issue_key)
	or exists (select 1 from work_actions a where a.issue_key=w.issue_key and a.kind='plan_select')
)`

type independentPass struct {
	Repo        string `json:"repo"`
	Number      int    `json:"number"`
	Head        string `json:"head"`
	TaskID      string `json:"task_id"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	Merged      bool   `json:"-"`
	Revision    int64  `json:"-"`
	SelfRequest string `json:"-"`
	SelfSession string `json:"-"`
}

func (p independentPass) subject() string { return p.Repo + "#" + strconv.Itoa(p.Number) }

func readIndependentPasses(ctx context.Context, q queryer, issue, repo string, number int, at string) ([]independentPass, error) {
	rows, err := q.Query(ctx, `with engine_record as (`+engineRunWorkRecord+`), pull_keys as (
		select lower(h.repo) as repo,h.number from pull_request_heads h,engine_record
		where h.issue_key=$1 and h.read_via is null and h.state in ('open','merged')
		union select b.repo,b.number from work_pr_bindings b,engine_record where b.issue_key=$1
	)
	select b.repo,b.number,h.head_sha,case when t.source_issue=$1 then t.task_id
		else coalesce(t.source_issue||':'||t.task_id,'') end,
		case when proof.independent then 'holds' when proof.unread then 'unknown'
			when proof.self_pass then 'failed' else 'unknown' end,
		case when proof.independent then '' when proof.unread then 'standing_unread'
			when proof.self_pass then 'attester_missing' when t.task_id is null then 'pull_request_unbound' else 'no_evidence' end,
		h.state='merged',w.record_revision,coalesce(proof.rejected[1]->>0,''),coalesce(proof.rejected[1]->>1,'')
	from pull_keys b cross join engine_record w
	join lateral (`+workAcceptanceHead+`) h on true
	left join work_pr_implementation_tasks t on t.issue_key=$1 and t.repo=b.repo and t.number=b.number
	left join lateral (
		select bool_or(standing='holds' and not made_work) as independent,
			bool_or(standing='holds' and made_work) as self_pass,
			bool_or(standing='unread' and not made_work) as unread,
			array_agg(jsonb_build_array(request_id,session_id) order by recorded_at desc nulls last,report_id desc)
				filter (where standing='holds' and made_work and session_id is not null) as rejected
		from (
			select exists (select 1 from work_reports implementation
				join work_session_requests request on request.request_id=implementation.session_request_id
				where request.owning_issue=t.source_issue and implementation.task_id=t.task_id
				and coalesce(implementation.task_issue_key,implementation.issue_key)=t.source_issue
				and implementation.state='credited' and request.role='implementer'
				and coalesce(nullif(implementation.payload->'author'->>'agent_key',''),implementation.session_request_id::text)=proof.author
			) as made_work, proof.standing, proof.request_id, proof.session_id, proof.recorded_at, proof.report_id
			from (
				select coalesce(nullif(r.payload->'author'->>'agent_key',''),r.session_request_id::text) as author,
					case when e.commit_sha=h.head_sha then 'holds'
					when e.standing_head=h.head_sha then e.standing else 'unread' end as standing,
					r.session_request_id::text as request_id,
					case when r.issue_key=$1 then r.payload->'author'->>'session' end as session_id,
					(r.payload->>'recorded_at')::timestamptz as recorded_at,r.report_id
				from work_report_evidence e join work_reports r on r.issue_key=e.issue_key and r.report_id=e.report_id
				join issues reporting on reporting.key=e.issue_key
				where (r.issue_key=t.source_issue or r.task_issue_key=t.source_issue)
				and coalesce(case when e.task_id=r.task_id then r.task_issue_key end,r.issue_key)=t.source_issue
				and e.task_id=t.task_id and e.repo=b.repo and e.number=b.number and not e.revoked
				and e.run_epoch=reporting.run_epoch and e.mode_epoch=reporting.mode_epoch and r.state='credited'
				and ((r.payload->'attests') ? e.task_id
					or (r.review_round_id is null and e.gate_only and r.task_id=e.task_id)
					or exists (select 1 from work_review_rounds v
					where v.round_id=r.review_round_id and v.verdict='approve' and v.state<>'superseded' and v.standing<>'stale'))
				union all
				select coalesce(nullif(r.payload->'author'->>'agent_key',''),r.session_request_id::text), 'holds',
					r.session_request_id::text,case when r.issue_key=$1 then r.payload->'author'->>'session' end,
					(r.payload->>'recorded_at')::timestamptz,r.report_id
				from work_review_rounds v join work_reports r on r.issue_key=v.issue_key and r.report_id=v.report_id
				join issues reporting on reporting.key=v.issue_key
				where coalesce(r.task_issue_key,r.issue_key)=t.source_issue and v.task_id=t.task_id and v.verdict='approve'
				and v.state<>'superseded' and v.standing<>'stale' and r.state='credited'
				and v.run_epoch=reporting.run_epoch and v.mode_epoch=reporting.mode_epoch
				and exists (select 1 from jsonb_to_recordset(v.pull_requests) as pr(repo text,number bigint,head text)
					where pr.repo=b.repo and pr.number=b.number and pr.head=h.head_sha)
			) proof
		) classified
	) proof on true
	where ($2='' or (b.repo=lower($2) and b.number=$3)) and ($4='' or h.head_sha=lower($4))
	order by b.repo,b.number,4`, issue, repo, number, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[independentPass])
}

func requiredIndependentPasses(ctx context.Context, q queryer, issue string, rows []independentPass) ([]independentPass, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	assignment, err := readIssueAdmissionExperiment(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	if assignment != nil && assignment.Group == 3 {
		return nil, nil
	}
	return rows, nil
}

func independentPassChecks(issue string, rows []independentPass) []displaymodel.CheckBlock {
	var checks []displaymodel.CheckBlock
	for start := 0; start < len(rows); {
		pr := rows[start]
		end := start + 1
		for end < len(rows) && pr.Repo == rows[end].Repo && pr.Number == rows[end].Number {
			end++
		}
		basis := model.CheckBasis{Kind: "pull_request", Repo: pr.Repo, PullRequest: &pr.Number, Commit: pr.Head, Merged: pr.Merged}
		var missing []string
		text := "Each contributing implementation task needs a pass from an agent who did not implement it."
		pass := displaymodel.CheckPassStands{Answer: model.PassStandsYes}
		for _, row := range rows[start:end] {
			if row.State != "holds" {
				missing = append(missing, row.TaskID)
			}
		}
		if len(missing) != 0 || !commitid.Valid(pr.Head) {
			pass.Answer, pass.Reason = model.PassStandsNo, model.PassStandsReasonNoResult
			if pr.TaskID == "" {
				text = "No task is bound to this pull request."
			} else {
				text = "No independent pass stands for: " + strings.Join(missing, ", ") + "."
			}
		}
		pass.Subjects = []model.PassStandsSubject{{Basis: basis, Answer: pass.Answer, Reason: pass.Reason}}
		id := independentPassPrefix + pr.subject()
		checks = append(checks, displaymodel.CheckBlock{BlockID: id, Ref: "dispatch://" + issue,
			IssueKey: issue, When: docs.CheckWhenBeforeMerge, Text: text, ComparedWith: []model.CheckBasis{basis}, PassStands: pass,
			Results: []displaymodel.CheckResult{}})
		start = end
	}
	return checks
}

func (s *server) recomputeIndependentPass(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) error {
	rows, err := readIndependentPasses(ctx, tx, issue.Key, "", 0, "")
	if err != nil {
		return err
	}
	if err := s.reconcileUnboundPullRequests(ctx, tx, issue, actor, rows); err != nil {
		return err
	}
	rows, err = requiredIndependentPasses(ctx, tx, issue.Key, rows)
	if err != nil {
		return err
	}
	changes, err := tx.Query(ctx, `with now as (select * from jsonb_to_recordset($2::jsonb)
		as pr(repo text,number bigint,head text,task_id text,state text,reason text)),
	removed as (delete from independent_pass p where p.issue_key=$1 and not exists (
		select 1 from now n where (n.repo,n.number,n.head,n.task_id)=(p.repo,p.number,p.head,p.task_id)))
	insert into independent_pass(issue_key,repo,number,head,task_id,state,reason,revision)
	select $1,n.repo,n.number,n.head,n.task_id,n.state,n.reason,$3 from now n
	on conflict (issue_key,repo,number,task_id,head) do update
	set state=excluded.state,reason=excluded.reason,revision=excluded.revision
	where (independent_pass.state,independent_pass.reason) is distinct from (excluded.state,excluded.reason)
	returning repo,number,head,task_id,state,reason,
		(select b.task_id from work_pr_bindings b where b.issue_key=independent_pass.issue_key
			and b.repo=independent_pass.repo and b.number=independent_pass.number)`, issue.Key, workList(rows), issue.Revision)
	if err != nil {
		return err
	}
	type changedPass struct {
		independentPass
		primary *string
	}
	changed, err := pgx.CollectRows(changes, func(row pgx.CollectableRow) (changedPass, error) {
		var p changedPass
		err := row.Scan(&p.Repo, &p.Number, &p.Head, &p.TaskID, &p.State, &p.Reason, &p.primary)
		return p, err
	})
	if err != nil {
		return err
	}
	for _, p := range changed {
		if p.State == "failed" {
			if _, _, err := s.openWorkObligation(ctx, tx, actor, engineevent.EngineWorkObligation{
				AddressedIssue: issue.Key, Kind: "attester_missing", SourceKind: "pull_request", SourceID: fmt.Sprintf("%s:%s:%s", issue.Key, p.TaskID, p.Head),
				RecordRevision: rows[0].Revision,
			}); err != nil {
				return err
			}
		}
		architect := engineevent.PullRequestIndependentPassChangedArchitect{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		architect.Payload.Repo, architect.Payload.Number, architect.Payload.Head = p.Repo, int64(p.Number), p.Head
		architect.Payload.TaskID, architect.Payload.State = p.primary, p.State
		architect.Payload.Reason = independentPassCause(p.Reason)
		engine := engineevent.PullRequestIndependentPassChangedEngine{RunEpoch: issue.RunEpoch, Mode: issue.Mode, ModeEpoch: issue.ModeEpoch}
		if err := s.appendEngineWorkEvent(ctx, tx, issue, actor, engineevent.EngineEventPullRequestIndependentPassChanged, architect, engine); err != nil {
			return err
		}
	}
	return nil
}

func independentPassCause(reason string) string {
	switch reason {
	case "attester_missing":
		return "The task passed only in sessions of its implementers."
	case "pull_request_unbound":
		return "No task is bound to this pull request."
	case "standing_unread":
		return "Dispatch has not established whether the pass stands at this head."
	case "no_evidence":
		return "No pass stands at this head."
	default:
		return "A pass from an agent who did not implement the task stands at this head."
	}
}

func oweIndependentDeliveryOwners(ctx context.Context, tx pgx.Tx, applyingIssue, sourceIssue, sourceTask string) error {
	_, err := tx.Exec(ctx, `select check_states_owe(owners.issue_key) from (
		select distinct issue_key from work_pr_implementation_tasks where source_issue=$1 and task_id=$2 and issue_key<>$3
	) owners`, sourceIssue, sourceTask, applyingIssue)
	return err
}

func readWorkIndependentPasses(ctx context.Context, q queryer, issue string) ([]engineevent.EngineIndependentPass, error) {
	rows, err := readIndependentPasses(ctx, q, issue, "", 0, "")
	if err != nil {
		return nil, err
	}
	out := make([]engineevent.EngineIndependentPass, 0, len(rows))
	for _, row := range rows {
		item := engineevent.EngineIndependentPass{Repo: row.Repo, Number: int64(row.Number), Head: row.Head, State: row.State, Reason: row.Reason}
		if row.TaskID != "" {
			source, task := issue, row.TaskID
			if named, rest, qualified := strings.Cut(task, ":"); qualified {
				source, task = named, rest
			}
			item.Contributor = &engineevent.EnginePlanNeed{IssueKey: &source, TaskID: task}
		}
		out = append(out, item)
	}
	return out, nil
}
