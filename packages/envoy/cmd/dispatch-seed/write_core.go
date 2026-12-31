package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const seedActor = `{"kind":"user","id":"seed@dispatch.invalid","name":"Seed"}`

var seedAuthor = decodeSeedActor()

func decodeSeedActor() model.Actor {
	var actor model.Actor
	if err := json.Unmarshal([]byte(seedActor), &actor); err != nil {
		panic(fmt.Sprintf("dispatch-seed: seedActor is not an actor: %v", err))
	}
	return actor
}

func sessionActor(session, titled, mark string) string {
	origin := model.ActorOrigin{SessionTitle: titled}
	if mark != "" {
		origin = model.ActorOrigin{
			Host: mark, Machine: mark + "-box", Cwd: "/home/" + mark, Tmux: mark + ":0.0", Pane: "%" + mark,
			SessionTitle: cmp.Or(titled, mark+" rollout"),
		}
	}
	actor := model.Actor{Kind: "session", ID: session}
	if origin != (model.ActorOrigin{}) {
		actor.Origin = &origin
	}
	encoded, _ := json.Marshal(actor)
	return string(encoded)
}

const expertPressReader = "seed-reader@dispatch.invalid"

func (r *seedRun) writeProjects(ctx context.Context) error {
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into people (email, signed_in_at) values ($1, $2) on conflict (email) do nothing
		`, seedAuthor.ID, baseTime); err != nil {
			return fmt.Errorf("person %s: %w", seedAuthor.ID, err)
		}
		for index, project := range r.plan.projects {
			if _, err := tx.Exec(ctx, `
				insert into projects (key, name, default_assignee, default_repo, next_number, created_at, last_seq)
				values ($1, $2, $3, $4, 1, $5, 0)
			`, project.Key, project.Name, seedAuthor.ID, project.Repo, timeAt(index, len(r.plan.projects))); err != nil {
				return fmt.Errorf("project %s: %w", project.Key, err)
			}
		}
		if r.sizes.expertPress {
			private := r.plan.expertPressPrivateProjects()
			if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key in ($1, $2)`,
				private[0].Key, private[1].Key); err != nil {
				return fmt.Errorf("make the profile's two projects private: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				insert into people (email, signed_in_at, member_kind)
				values ($1, $2, 'restricted') on conflict (email) do nothing
			`, expertPressReader, baseTime); err != nil {
				return fmt.Errorf("write the profile's restricted reader: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				insert into project_access (project_key, principal_kind, principal, added_by, added_at)
				values ($1, 'person', $3, $4::jsonb, $5), ($2, 'person', $3, $4::jsonb, $5)
			`, r.plan.projects[0].Key, private[0].Key, expertPressReader, seedActor, baseTime); err != nil {
				return fmt.Errorf("list the restricted reader on the citing and first private projects: %w", err)
			}
		}
		return nil
	})
}

func (r *seedRun) drawComponentText() (title, prose string) {
	return r.plan.vocabulary.phrase(r.random, 3), r.plan.vocabulary.phrase(r.random, 12)
}

func (r *seedRun) writeArchitecture(ctx context.Context) error {
	hasKind, err := r.hasColumn(ctx, "component_depends", "kind")
	if err != nil {
		return err
	}
	return r.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for index, project := range r.plan.projects {
			snapshot := int64(index + 1)
			if _, err := tx.Exec(ctx, `
				insert into architecture_sources (project_key, repo, branch, installation_id, created_by, created_at, id)
				values ($1, $2, 'main', 1, $3::jsonb, $4, $5)
			`, project.Key, project.Repo, seedActor, baseTime, snapshot); err != nil {
				return fmt.Errorf("architecture source of %s: %w", project.Key, err)
			}
			if _, err := tx.Exec(ctx, `
				insert into architecture_snapshots (id, project_key, commit, imported_at, files)
				values ($1, $2, $3, $4, '[]'::jsonb)
			`, snapshot, project.Key, fmt.Sprintf("%040x", snapshot), baseTime); err != nil {
				return fmt.Errorf("architecture snapshot of %s: %w", project.Key, err)
			}
		}
		for _, component := range r.plan.components {
			project := r.plan.projects[component.Project]
			snapshot := int64(component.Project + 1)
			var parent *string
			if component.Parent != "" {
				parent = &component.Parent
			}
			title, prose := r.drawComponentText()
			if _, err := tx.Exec(ctx, `
				insert into components (project_key, id, title, prose, parent, paths, snapshot_id, source_id)
				values ($1, $2, $3, $4, $5, '{}', $6, $6)
			`, project.Key, component.ID, title, prose, parent, snapshot); err != nil {
				return fmt.Errorf("component %s/%s: %w", project.Key, component.ID, err)
			}
		}
		insert := `insert into component_depends (project_key, from_id, to_id) values ($1, $2, $3)`
		if hasKind {
			insert = `insert into component_depends (project_key, from_id, to_id, kind) values ($1, $2, $3, $4)`
		}
		for _, component := range r.plan.components {
			if component.Depends.ID == "" {
				continue
			}
			arguments := []any{r.plan.projects[component.Project].Key, component.ID, component.Depends.ID}
			if hasKind {
				arguments = append(arguments, string(component.Depends.Kind))
			}
			if _, err := tx.Exec(ctx, insert, arguments...); err != nil {
				return fmt.Errorf("component dependency %s: %w", component.ID, err)
			}
		}
		return nil
	})
}

func (r *seedRun) drawIssueTitle() string {
	return r.plan.vocabulary.phrase(r.random, 7)
}

func (r *seedRun) writeIssues(ctx context.Context) error {
	issues := r.plan.issues
	return r.inItemBatches(ctx, "issues", len(issues), batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		rows := make([][]any, 0, to-from)
		nodes := make([]graphstore.Node, 0, to-from)
		for index := from; index < to; index++ {
			issue := issues[index]
			project := r.plan.projects[issue.Project].Key
			var parent *string
			if issue.Parent >= 0 {
				parent = &issues[issue.Parent].Key
			}
			var repo *string
			if issue.OwnRepo {
				repo = &r.plan.projects[issue.Project].OwnRepo
			}
			var closedAt *time.Time
			if issue.closed() {
				closedAt = new(issue.CreatedAt.Add(seedSpan / 10))
			}
			rows = append(rows, []any{
				issue.Key, project, issue.Number,
				r.drawIssueTitle(), issue.Status, parent, seedActor,
				issue.CreatedAt, issue.CreatedAt, closedAt, issue.Rank, repo, int16(index % 4),
			})
			nodes = append(nodes, graphstore.IssueNode(issue.Key, project, seedAuthor, issue.CreatedAt))
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("the issues' nodes: %w", err)
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"issues"}, []string{
			"key", "project_key", "number", "title", "status", "parent_key", "created_by",
			"created_at", "updated_at", "closed_at", "rank", "repo", "priority",
		}, pgx.CopyFromRows(rows))
		return err
	})
}

func (r *seedRun) writeIssueLinks(ctx context.Context) error {
	links := r.plan.blockedByLinks()
	return r.inBatches(ctx, "issue links", len(links), batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		rows := make([][]any, 0, to-from)
		for _, link := range links[from:to] {
			rows = append(rows, []any{
				r.plan.issues[link[0]].Key, "blocked_by", r.plan.issues[link[1]].Key,
				r.plan.issues[link[0]].CreatedAt,
			})
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"issue_links"},
			[]string{"issue_key", "kind", "target_key", "created_at"}, pgx.CopyFromRows(rows))
		return err
	})
}

func (p *seedPlan) blockedByLinks() [][2]int {
	links := make([][2]int, 0, p.sizes.BlockedBy)
	seen := make(map[[2]int]struct{}, p.sizes.BlockedBy)
	add := func(issue, blocker int) bool {
		if issue == blocker || issue < 0 || blocker < 0 {
			return false
		}
		pair := [2]int{issue, blocker}
		if _, held := seen[pair]; held {
			return false
		}
		seen[pair] = struct{}{}
		links = append(links, pair)
		return true
	}
	for step := 1; step <= p.sizes.HubLinks && len(links) < p.sizes.BlockedBy; step++ {
		add(p.hub, p.hub+step)
	}
	for index := range p.issues {
		if len(links) >= p.sizes.BlockedBy {
			break
		}
		blockers := 1
		if index%4 == 3 {
			blockers = 4
		}
		project := p.projects[p.issues[index].Project]
		for step := 1; step <= blockers && len(links) < p.sizes.BlockedBy; step++ {
			if project.Issues < 2 {
				break
			}
			target := project.FirstIssue + (p.issues[index].Number-1+step*7)%project.Issues
			add(index, target)
		}
	}
	return links
}

func (r *seedRun) writeIssueComponents(ctx context.Context) error {
	var ancestors []int
	for index, issue := range r.plan.issues {
		if issue.Children > 0 {
			ancestors = append(ancestors, index)
		}
	}
	perProject := max(1, len(r.plan.components)/len(r.plan.projects))
	return r.inBatches(ctx, "issue components", len(ancestors), batchRows, func(ctx context.Context, tx pgx.Tx, from, to int) error {
		owners := make([][]any, 0, to-from)
		members := make([][]any, 0, 2*(to-from))
		for position, index := range ancestors[from:to] {
			issue := r.plan.issues[index]
			project := r.plan.projects[issue.Project]
			owners = append(owners, []any{issue.Key, "explicit", nil, issue.CreatedAt, issue.CreatedAt})
			for step := range min(2, perProject) {
				component := fmt.Sprintf("component-%d", (from+position+step)%perProject+1)
				members = append(members, []any{issue.Key, project.Key, component})
			}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"issue_components"},
			[]string{"issue_key", "mode", "reason", "created_at", "updated_at"},
			pgx.CopyFromRows(owners)); err != nil {
			return err
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"issue_component_members"},
			[]string{"issue_key", "project_key", "component_id"}, pgx.CopyFromRows(members))
		return err
	})
}
