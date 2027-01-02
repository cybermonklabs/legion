package issues

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/swaggest/jsonschema-go"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/inbox/inboxsql"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/attributiontext"
)

type timelineOutput struct {
	Kind string `json:"kind" enum:"pull_request,document"`
	*timelinePullRequest
	*timelineDocument
}

func (timelineOutput) PrepareJSONSchema(schema *jsonschema.Schema) error {
	variant := func(kind string, fields ...string) jsonschema.SchemaOrBool {
		properties := make(map[string]jsonschema.SchemaOrBool, len(fields)+1)
		properties["kind"] = (&jsonschema.Schema{}).WithConst(kind).ToSchemaOrBool()
		for _, field := range fields {
			properties[field] = schema.Properties[field]
		}
		variant := jsonschema.Schema{Properties: properties, Required: append([]string{"kind"}, fields...)}
		variant.AddType(jsonschema.Object)
		return variant.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: new(false)}).ToSchemaOrBool()
	}
	schema.WithOneOf(
		variant("pull_request", "repo", "number", "title", "url", "state", "draft", "opened_at", "first_review_at", "awaits_first_review", "merged_at", "closed_at"),
		variant("document", "name", "ref", "at"),
	)
	schema.RemoveType(jsonschema.Object)
	schema.Properties, schema.Required, schema.AdditionalProperties = nil, nil, nil
	return nil
}

type timelinePullRequest struct {
	Repo              string     `json:"repo"`
	Number            int        `json:"number"`
	Title             string     `json:"title"`
	URL               string     `json:"url"`
	State             string     `json:"state" enum:"open,closed,merged"`
	Draft             bool       `json:"draft"`
	OpenedAt          *time.Time `json:"opened_at"`
	FirstReviewAt     *time.Time `json:"first_review_at" description:"When Dispatch received the first approving or change-requesting review of the pull request. Null where it has received none, or where it knows of an earlier review without its time."`
	AwaitsFirstReview bool       `json:"awaits_first_review" description:"True when the merge window holds a record of an open, non-draft pull request in a configured repository and Dispatch has seen no approving or change-requesting review of it. A review that only comments does not count."`
	MergedAt          *time.Time `json:"merged_at"`
	ClosedAt          *time.Time `json:"closed_at"`
}

type timelineDocument struct {
	Name string    `json:"name"`
	Ref  string    `json:"ref"`
	At   time.Time `json:"at"`
}

func addTimelinePull(pulls map[delivery.PullRequestKey]map[int]bool, task int, repo string, number int, showAssociation bool) {
	if repo == "" || number <= 0 {
		return
	}
	key := delivery.PullRequestKey{Repo: strings.ToLower(repo), Number: number}
	if pulls[key] == nil {
		pulls[key] = make(map[int]bool)
	}
	pulls[key][task] = pulls[key][task] || showAssociation
}

const timelinePullDraft = `coalesce(h.state = 'open' and coalesce(
	case when cf.head_sha = h.head_sha then cf.draft end,
	case when f.head_sha = h.head_sha then f.draft end), false)`

const timelinePulls = `
	with pull_keys as (
		select repo, number, false as credited from unnest($2::text[], $3::int[]) as refs(repo, number)
		union all select lower(h.repo), h.number, true from pull_request_heads h where h.issue_key = $1 and ` + delivery.HeadWinsItsSpellings + `
		union all select lower(d.repo), d.number, true from delivery_pull_requests d where d.issue_key = $1
	), wanted as (
		select repo, number, bool_or(credited) as credited from pull_keys group by repo, number
	)
	select coalesce(h.repo, d.repo), w.number, coalesce(nullif(h.title, ''), d.title, ''),
		coalesce(nullif(h.url, ''), nullif(d.url, ''), 'https://github.com/' || coalesce(h.repo, d.repo) || '/pull/' || w.number),
		coalesce(h.state, 'merged'), ` + timelinePullDraft + `,
		coalesce(d.created_at, h.opened_at),
		least(f.first_review_at, cf.first_review_at),
		coalesce(h.state = 'open' and config.repo is not null
			and not ` + timelinePullDraft + `
			and least(f.first_review_at, cf.first_review_at) is null
			and (f.repo is not null or cf.repo is not null)
			and f.review_seen is not true and cf.review_seen is not true
			and not exists (
				select 1 from pull_request_reviews r where r.repo = any(array[w.repo, config.repo]) and r.number = w.number
			), false),
		coalesce(h.merged_at, d.merged_at), h.closed_at, w.credited, archive.ties, archive.titles
	from wanted w
	left join lateral (
		select repo, title, url, state, opened_at, merged_at, closed_at, head_sha from pull_request_heads h
		where lower(h.repo) = w.repo and h.number = w.number order by h.repo limit 1
	) h on true
	left join lateral (
		select repo, title, url, created_at, merged_at from delivery_pull_requests d
		where lower(d.repo) = w.repo and d.number = w.number order by d.repo limit 1
	) d on true
	left join lateral (
		select coalesce(array_agg(distinct tie.key) filter (where tie.key <> ''), '{}') as ties,
			coalesce(array_agg(distinct a.title) filter (where a.title <> ''), '{}') as titles
		from delivery_pull_requests a
		cross join lateral (select a.issue_key union all select unnest(a.attribution_branch_keys)) as tie(key)
		where lower(a.repo) = w.repo and a.number = w.number
	) archive on true
	left join lateral (
		select repo from unnest($4::text[]) with ordinality as configured(repo, position)
		where lower(repo) = w.repo order by position limit 1
	) config on true
	left join pull_request_window_facts f on f.repo = w.repo and f.number = w.number
	left join pull_request_window_facts cf on cf.repo = config.repo and cf.number = w.number and config.repo <> w.repo
	where h.repo is not null or d.repo is not null
	order by w.repo, w.number`

func (answer *issueTimeline) readPulls(ctx context.Context, q store.Queryer, viewer model.Viewer, tasks map[delivery.PullRequestKey]map[int]bool, reviewRepos []string) (map[int]timelineTaskPulls, error) {
	completion := make(map[int]timelineTaskPulls)
	repos, numbers := make([]string, 0, len(tasks)), make([]int, 0, len(tasks))
	for pull, owners := range tasks {
		repos, numbers = append(repos, pull.Repo), append(numbers, pull.Number)
		for i := range owners {
			facts := completion[i]
			facts.associated++
			completion[i] = facts
		}
	}
	rows, err := q.Query(ctx, timelinePulls, answer.IssueKey, repos, numbers, reviewRepos)
	if err != nil {
		return nil, err
	}
	type heldPull struct {
		timelinePullRequest
		credited bool
		archive  []string
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldPull, error) {
		var pull heldPull
		var titles []string
		err := row.Scan(&pull.Repo, &pull.Number, &pull.Title, &pull.URL, &pull.State, &pull.Draft,
			&pull.OpenedAt, &pull.FirstReviewAt, &pull.AwaitsFirstReview, &pull.MergedAt, &pull.ClosedAt, &pull.credited,
			&pull.archive, &titles)
		for _, title := range titles {
			pull.archive = append(pull.archive, attributiontext.Keys(title)...)
		}
		return pull, err
	})
	if err != nil {
		return nil, err
	}
	keys := make([]delivery.PullRequestKey, len(pulls))
	var archived []string
	for i, pull := range pulls {
		keys[i] = delivery.PullRequestKey{Repo: pull.Repo, Number: pull.Number}
		archived = append(archived, pull.archive...)
	}
	sights, err := core.PullRequestSights(ctx, q, viewer, keys)
	if err != nil {
		return nil, err
	}
	// PullRequestSights reads only stored heads and links. The timeline also shows pull requests that
	// only the delivery record holds, so the issue that a record of any spelling ties and the issues
	// its title or branch names hide it too.
	seen, err := core.SeenIssues(ctx, q, archived)
	if err != nil {
		return nil, err
	}
	for i, pull := range pulls {
		owners := tasks[delivery.PullRequestKey{Repo: strings.ToLower(pull.Repo), Number: pull.Number}]
		visible := !sights[keys[i]].Hidden && !slices.ContainsFunc(pull.archive, func(key string) bool { return !seen[key] })
		output := timelineOutput{Kind: "pull_request", timelinePullRequest: &pull.timelinePullRequest}
		credited := pull.credited
		for i, showAssociation := range owners {
			show := visible && showAssociation
			facts := completion[i]
			facts.record(pull.timelinePullRequest, show)
			completion[i] = facts
			if show {
				answer.Tasks[i].Outputs = append(answer.Tasks[i].Outputs, output)
				credited = false
			}
		}
		if visible && credited {
			answer.Outputs = append(answer.Outputs, output)
		}
	}
	return completion, nil
}

var timelineIssueDocument = `coalesce(artifacts.is_primary or artifacts.id = nullif($6, '')::uuid or ` +
	inboxsql.DocumentRolePredicate("", model.ArtifactRolePlan) + ` or ` +
	inboxsql.DocumentRolePredicate("", model.ArtifactRoleVerification) + `, false)`

var timelineDocuments = `
	with runs as (
		select * from unnest($2::int[], $3::text[], $4::timestamptz[], $5::timestamptz[]) as r(task, session, started, ended)
	), documents as materialized (
		select artifacts.id, artifacts.name, artifacts.slug, artifacts.is_primary, ` + timelineIssueDocument + ` as issue_document
		` + documentkit.LiveIssueArtifactsWhere + ` and artifacts.kind = 'doc'
	), assigned as materialized (
		select distinct on (d.id, r.task) d.id, r.task, v.created_at as at
		from documents d join artifact_versions v on v.artifact_id = d.id
		join lateral (
			select distinct on (r.session) r.task from runs r
			where v.created_at between r.started and r.ended
				and (v.authors @> jsonb_build_array(jsonb_build_object('kind', 'session', 'id', r.session))
					or v.authors @> jsonb_build_array(jsonb_build_object('act', jsonb_build_object('session', r.session))))
			order by r.session, r.started desc, r.task
		) r on true
		where not d.issue_document
		order by d.id, r.task, v.number desc
	)
	select d.name, d.slug, d.is_primary, v.task, v.at
	from documents d join assigned v on v.id = d.id
	union all
	select d.name, d.slug, d.is_primary, null, v.created_at
	from documents d join lateral (
		select created_at from artifact_versions where artifact_id = d.id order by number desc limit 1
	) v on true
	where not exists (select 1 from assigned a where a.id = d.id)
	order by 5, 2, 4`

func (answer *issueTimeline) readDocuments(ctx context.Context, q store.Queryer, planDocument string) error {
	var indexes []int
	var sessions []string
	var starts, ends []time.Time
	for i, task := range answer.Tasks {
		for _, run := range task.Runs {
			if run.StartedAt == nil || run.SessionID == "" {
				continue
			}
			end := answer.AsOf
			if run.EndedAt != nil {
				end = *run.EndedAt
			}
			indexes, sessions = append(indexes, i), append(sessions, run.SessionID)
			starts, ends = append(starts, *run.StartedAt), append(ends, end)
		}
	}
	rows, err := q.Query(ctx, timelineDocuments, answer.IssueKey, indexes, sessions, starts, ends, planDocument)
	if err != nil {
		return fmt.Errorf("read timeline documents: %w", err)
	}
	var slug string
	var primary bool
	var index *int
	var doc timelineDocument
	_, err = pgx.ForEachRow(rows, []any{&doc.Name, &slug, &primary, &index, &doc.At}, func() error {
		doc.Ref = refs.ArtifactRef(&answer.IssueKey, "", nil, slug, "doc", primary)
		output := timelineOutput{Kind: "document", timelineDocument: new(doc)}
		if index == nil {
			answer.Outputs = append(answer.Outputs, output)
		} else {
			answer.Tasks[*index].Outputs = append(answer.Tasks[*index].Outputs, output)
		}
		return nil
	})
	return err
}
