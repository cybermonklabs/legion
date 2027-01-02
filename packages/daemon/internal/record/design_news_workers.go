package record

import (
	"context"
	"encoding/json"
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
	Claim     claim.Token
	Session   string
	PhaseRole claim.Role
	Open      bool
	Items     []NewsItem
	Uncertain []NewsItem
	Offer     *WorkerApprovalOffer
	versions  map[string]int
}

// WorkerApprovalOffer keeps the same request bytes until Dispatch settles that notice key.
type WorkerApprovalOffer struct {
	Key                       string
	Text                      string
	Items                     []NewsItem
	Failed                    bool
	ExpiredMessageID          string               `json:",omitempty"`
	PhaseNews                 *DeliveryNews        `json:",omitempty"`
	PreviousDeliveryUncertain bool                 `json:",omitempty"`
	Predecessor               *WorkerApprovalOffer `json:",omitempty"`
}

const relatedWorkerApproval = `(prior.session = l.session
	or (prior.issue = l.issue and prior.task_key = l.task_key and prior.team_run = l.team_run)
	or prior.binding_id = any(l.design_receipt_sources))`

const unsettledWorkerApproval = `design_notice is not null and (
	not coalesce((design_notice->>'Failed')::boolean, false) or coalesce(design_notice->>'ExpiredMessageID', '') <> '')`

const openWorkerApproval = `l.ended_at is null and l.execution_ended_at is null and l.scope_end is null`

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
		case when c.session = l.session then c.role else '' end,
		(`+openWorkerApproval+`) as open,
		(select jsonb_agg(uncertain.item) from task_agent_launches prior
		 cross join lateral jsonb_array_elements(prior.design_notice->'Items') uncertain(item)
		 where prior.issue = any($1) and prior.binding_id <> l.binding_id and `+relatedWorkerApproval+`
		   and (prior.design_notice->>'PreviousDeliveryUncertain')::boolean)
		from task_agent_launches l left join claims c on c.token = l.claim_token
		where l.issue = any($1) and l.session <> '' and l.design_versions is not null
		  and (((`+openWorkerApproval+`)
		        and l.issue = any($3) and c.token is not null and (l.issue <> $2 or c.role <> 'architect')
		        and ((l.`+unsettledWorkerApproval+`)
		             or not exists (select from task_agent_launches prior
		                 where prior.issue = any($1) and prior.binding_id <> l.binding_id and `+relatedWorkerApproval+`
		                   and prior.`+unsettledWorkerApproval+`)))
		       or (l.`+unsettledWorkerApproval+` and not (`+openWorkerApproval+`)))
		order by l.issue, l.task_key, l.launch`, members, tree, eligible)
	if err != nil {
		return nil, err
	}
	steps := TreeSteps(facts.Steps, facts.Gates)
	workers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkerApproval, error) {
		var worker WorkerApproval
		err := row.Scan(&worker.Issue, &worker.Task, &worker.Attempt, &worker.Launch, &worker.TeamRun,
			&worker.BindingID, &worker.Claim, &worker.Session, &worker.versions, &worker.Offer, &worker.PhaseRole, &worker.Open, &worker.Uncertain)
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
		    where sibling.tree = $6 and prior.binding_id <> l.binding_id and `+relatedWorkerApproval+`
		      and prior.`+unsettledWorkerApproval+`)`,
		worker.BindingID, worker.Session, offer, previous, worker.versions, tree)
	return tag.RowsAffected() == 1, err
}

const raiseWorkerDesignVersions = `l.design_versions || coalesce((
	select jsonb_object_agg(told.key, told.value::int) from jsonb_each_text($3::jsonb) told
	where told.value::int > coalesce((l.design_versions->>told.key)::int, 0)
), '{}'::jsonb)`

// SettleWorkerApproval credits the receipt and any live binding that continues the session or task.
func SettleWorkerApproval(ctx context.Context, tx pgx.Tx, tree string, worker WorkerApproval, offer WorkerApprovalOffer,
	delivered bool, expiredMessageID string, uncertain bool) (open, continues bool, err error) {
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
	err = tx.QueryRow(ctx, `update task_agent_launches l
		set design_versions = case when $4 then `+raiseWorkerDesignVersions+` else design_versions end,
		    design_received_versions = case when $4 then coalesce(l.design_received_versions, '{}'::jsonb) || coalesce((
		      select jsonb_object_agg(told.key, told.value::int) from jsonb_each_text($3::jsonb) told
		      where told.value::int > coalesce((l.design_received_versions->>told.key)::int, 0)
		    ), '{}'::jsonb) else design_received_versions end,
		    design_versions_at = case when $4 then clock_timestamp() else design_versions_at end,
		    design_notice = case when $4 then null else (design_notice - 'ExpiredMessageID') ||
		      jsonb_strip_nulls(jsonb_build_object('Failed', true,
		        'ExpiredMessageID', case when `+openWorkerApproval+` then nullif($6::text, '') end,
		        'PreviousDeliveryUncertain', case when $7 then true end)) end
		where binding_id = $1::uuid and session = $2 and design_notice->>'Key' = $5
		returning ended_at is null and execution_ended_at is null and scope_end is null`,
		worker.BindingID, worker.Session, versions, delivered, worker.Offer.Key, expiredMessageID, uncertain).Scan(&open)
	if err == nil && delivered && offer.PhaseNews != nil {
		err = settleWorkerPhaseNews(ctx, tx, tree, worker, *offer.PhaseNews)
	}
	if err != nil {
		return open, false, err
	}
	const continuing = `from task_agent_launches l join issues member on member.key = l.issue
		join task_agent_launches prior on prior.binding_id = $2::uuid
		join issues original on original.key = prior.issue and original.tree = member.tree
		where member.tree = $1 and l.binding_id <> prior.binding_id and ` + relatedWorkerApproval + ` and l.design_versions is not null`
	var credited bool
	if delivered {
		tag, err := tx.Exec(ctx, `update task_agent_launches l set design_versions = `+raiseWorkerDesignVersions+`,
			design_versions_at = clock_timestamp() where design_versions <> (`+raiseWorkerDesignVersions+`)
			  and binding_id in (select l.binding_id `+continuing+` and ((`+openWorkerApproval+`)
			    or prior.binding_id = any(l.design_receipt_sources)))`,
			tree, worker.BindingID, versions)
		if err != nil {
			return open, false, err
		}
		credited = tag.RowsAffected() != 0
	}
	err = tx.QueryRow(ctx, `select exists(select `+continuing+` and (`+openWorkerApproval+`) and exists (
		select from design_gates g where g.issue = member.tree and (g.step <> 'criteria' or l.issue = member.tree)
		  and g.approved_version > coalesce((l.design_versions->>(g.step || ':' || g.artifact_id))::int, 0)))`,
		tree, worker.BindingID).Scan(&continues)
	return open, credited || continues, err
}

func settleWorkerPhaseNews(ctx context.Context, tx pgx.Tx, tree string, worker WorkerApproval, news DeliveryNews) error {
	const holder = `told.issue = $1 and told.audience = 'holder' and told.agent = $2
		and (told.session = $3 or (told.session = '' and exists (
			select from claims where token = $4 and session = $3)))`
	for _, item := range news.Items {
		if _, err := tx.Exec(ctx, `select design_news_folded(told.issue, told.audience, told.agent, $3,
				jsonb_build_array(jsonb_build_object('step', $6::text, 'from', $8::int, 'to', $9::int)), clock_timestamp())
			from design_news_told told join issues member on member.key = told.issue and member.tree = $5
			join design_gates gate on gate.issue = member.tree and gate.step = $6 and gate.artifact_id = $7
			where `+holder, worker.Issue, item.Agent, worker.Session, worker.Claim, tree, item.Step, item.Artifact, item.From, item.To); err != nil {
			return err
		}
	}
	for _, opening := range news.Openings {
		if _, err := tx.Exec(ctx, `update design_news_told told
			set opening_owed = false, opening_mark = nextval('design_news_opening_marks')
			from issues member where member.key = told.issue and member.tree = $5
			  and told.opening_owed and told.opening_seq = $6 and `+holder,
			worker.Issue, opening.Agent, worker.Session, worker.Claim, tree, opening.Seq); err != nil {
			return err
		}
	}
	return nil
}

func workerVersionKey(step DesignStep, artifactID string) string {
	return string(step) + ":" + artifactID
}
