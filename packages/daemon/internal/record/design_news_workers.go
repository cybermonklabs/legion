package record

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// WorkerApproval is an open task binding and the design its session started with or received.
type WorkerApproval struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Claim    claim.Token
	Session  string
	Open     bool
	Items    []NewsItem
	Offer    *WorkerApprovalOffer
	versions map[string]int
}

// WorkerApprovalOffer keeps the same request bytes until Dispatch settles that notice key.
type WorkerApprovalOffer struct {
	Key              string
	Text             string
	Items            []NewsItem
	Failed           bool
	ExpiredMessageID string `json:",omitempty"`
}

// OwedWorkerApprovals also reads unfinished offers whose bindings have ended.
func OwedWorkerApprovals(ctx context.Context, tx pgx.Tx, tree string, facts NewsFacts) ([]WorkerApproval, error) {
	send := (TreeGate{Steps: facts.Steps, Rows: facts.Gates}).Open() && !slices.ContainsFunc(facts.Members, func(member Issue) bool {
		return member.Key == tree && member.Lingers()
	})
	members := make([]string, 0, len(facts.Members))
	var eligible []string
	for _, member := range facts.Members {
		members = append(members, member.Key)
		if send && InWorkflow(member) && member.Phase != phase.Done && !facts.Merged[member.Key] {
			eligible = append(eligible, member.Key)
		}
	}
	if len(members) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select l.issue, l.task_key, l.attempt::text, l.launch, l.team_run::text,
		l.binding_id::text, l.claim_token, l.session, l.design_versions, l.design_notice,
		(l.ended_at is null and l.execution_ended_at is null and l.scope_end is null) as open
		from task_agent_launches l left join claims c on c.token = l.claim_token
		where l.issue = any($1) and l.session <> '' and l.design_versions is not null
		  and (((l.ended_at is null and l.execution_ended_at is null and l.scope_end is null)
		        and l.issue = any($3) and c.token is not null and (l.issue <> $2 or c.role <> 'architect')
		        and ((l.design_notice is not null and not coalesce((l.design_notice->>'Failed')::boolean, false))
		             or not exists (select from task_agent_launches prior
		                 where prior.issue = any($1) and prior.session = l.session and prior.binding_id <> l.binding_id
		                   and prior.design_notice is not null and not coalesce((prior.design_notice->>'Failed')::boolean, false))))
		       or (l.design_notice is not null and not coalesce((l.design_notice->>'Failed')::boolean, false)
		           and (l.ended_at is not null or l.execution_ended_at is not null or l.scope_end is not null)))
		order by l.issue, l.task_key, l.launch`, members, tree, eligible)
	if err != nil {
		return nil, err
	}
	steps := TreeSteps(facts.Steps, facts.Gates)
	workers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkerApproval, error) {
		var worker WorkerApproval
		err := row.Scan(&worker.Issue, &worker.Task, &worker.Attempt, &worker.Launch, &worker.TeamRun,
			&worker.BindingID, &worker.Claim, &worker.Session, &worker.versions, &worker.Offer, &worker.Open)
		if err != nil {
			return WorkerApproval{}, err
		}
		if !worker.Open {
			return worker, nil
		}
		for _, step := range steps {
			gate := facts.Gates[step]
			if gate.ApprovedVersion == nil || !stepConcerns(step, worker.Issue, tree) {
				continue
			}
			from := worker.versions[workerVersionKey(step, gate.ArtifactID)]
			if from < *gate.ApprovedVersion {
				item := NewsItem{Step: step, ArtifactID: gate.ArtifactID, To: *gate.ApprovedVersion}
				if from > 0 {
					item.From = new(from)
				}
				worker.Items = append(worker.Items, item)
			}
		}
		return worker, nil
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(workers, func(worker WorkerApproval) bool {
		return len(worker.Items) == 0 && worker.Offer == nil
	}), nil
}

// PrepareWorkerApproval saves one exact request if the binding still holds its previously read offer.
func PrepareWorkerApproval(ctx context.Context, tx pgx.Tx, tree string, worker WorkerApproval, offer WorkerApprovalOffer) (bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, err
	}
	previous := ""
	if worker.Offer != nil {
		previous = worker.Offer.Key
	}
	tag, err := tx.Exec(ctx, `update task_agent_launches l set design_notice = $3::jsonb
		from issues member
		where l.issue = member.key and member.tree = $6 and l.binding_id = $1::uuid and l.session = $2
		  and l.ended_at is null and l.execution_ended_at is null and l.scope_end is null
		  and coalesce(l.design_notice->>'Key', '') = $4 and l.design_versions = $5::jsonb
		  and not exists (select from task_agent_launches prior join issues sibling on sibling.key = prior.issue
		    where sibling.tree = $6 and prior.session = l.session and prior.binding_id <> l.binding_id
		      and prior.design_notice is not null and not coalesce((prior.design_notice->>'Failed')::boolean, false))`,
		worker.BindingID, worker.Session, offer, previous, worker.versions, tree)
	return tag.RowsAffected() == 1, err
}

// SettleWorkerApproval credits the proven recipient even if its session took another task before the receipt arrived.
func SettleWorkerApproval(ctx context.Context, tx pgx.Tx, tree string, worker WorkerApproval, offer WorkerApprovalOffer, delivered bool, expiredMessageID string) (open, continues bool, err error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, false, err
	}
	var versions []byte
	if delivered {
		told := make(map[string]int, len(offer.Items))
		for _, item := range offer.Items {
			told[workerVersionKey(item.Step, item.ArtifactID)] = item.To
		}
		var err error
		if versions, err = json.Marshal(told); err != nil {
			return false, false, err
		}
	}
	err = tx.QueryRow(ctx, `update task_agent_launches
		set design_versions = case when $4 then design_versions || $5::jsonb else design_versions end,
		    design_versions_at = case when $4 then clock_timestamp() else design_versions_at end,
		    design_notice = case when $4 then null else design_notice ||
		      jsonb_strip_nulls(jsonb_build_object('Failed', true, 'ExpiredMessageID', nullif($6::text, ''))) end
		where binding_id = $1::uuid and session = $2 and design_notice->>'Key' = $3
		returning ended_at is null and execution_ended_at is null and scope_end is null`,
		worker.BindingID, worker.Session, offer.Key, delivered, versions, expiredMessageID).Scan(&open)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil || open {
		return open, false, err
	}
	const continuing = `from task_agent_launches next join issues member on member.key = next.issue
		join issues original on original.key = $4 and original.tree = member.tree
		where member.tree = $1 and next.session = $2 and next.binding_id <> $3::uuid and next.design_versions is not null
		  and next.ended_at is null and next.execution_ended_at is null and next.scope_end is null`
	if delivered {
		tag, err := tx.Exec(ctx, `update task_agent_launches set design_versions = design_versions || $5::jsonb,
			design_versions_at = clock_timestamp() where binding_id in (select next.binding_id `+continuing+`)`,
			tree, worker.Session, worker.BindingID, worker.Issue, versions)
		return false, tag.RowsAffected() != 0, err
	}
	err = tx.QueryRow(ctx, `select exists(select `+continuing+`)`, tree, worker.Session, worker.BindingID, worker.Issue).Scan(&continues)
	return false, continues, err
}

func workerVersionKey(step DesignStep, artifactID string) string {
	return string(step) + ":" + artifactID
}
