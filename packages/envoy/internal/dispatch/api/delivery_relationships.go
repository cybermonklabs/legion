package api

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deliveryInputs is what decides, beside its reader's own rights, what a scoped body may name, where a view can miss the
// change: nothing logs it, or the log gives it a time outside the view's window. The log leaves out the protection keys of
// a pull request and of a run, so they are here for each one of the view's window, as are the repositories closed to the
// reader.
type deliveryInputs struct {
	projects     string
	members      string
	unfetchable  string
	sessions     map[string]string
	pulls        map[string]string
	runs         map[string]string
	repositories map[string]string
}

const ownerComparesDeliveryInputs store.OwnerRule = "compare what decides who may see a kept delivery view's rows, and answer none of it"

// A group is left out for one hidden member, so each member counts, also of a group that the body does not show. The
// columns are those that decide who sees a session or its title: the others, such as the projects that the session has
// used, change with its ordinary work. The policies take a row that its reader may not see out of the body's own reads,
// so the pull requests are read from the window here, in the snapshot of those reads.
var deliveryInputsSQL = `
	with named_pulls as (` + delivery.WindowPullRequestsSQL("$4::timestamptz", "$5::timestamptz", "$6::text") + `
	)
	select coalesce((select string_agg(key, ' ' order by key) from projects), ''),
		coalesce((select string_agg(group_id::text || ' ' || session_id, ' ' order by group_id, session_id) from delivery_session_group_members), ''),
		coalesce((select string_agg(concat_ws(' ', repo || '#' || number, issue_key, target_project_keys::text, target_owner_required, words_unread), ' ' order by repo, number)
			from delivery_pull_requests where unfetchable_at is not null), ''),
		coalesce((
			select jsonb_object_agg(named.id, jsonb_build_array(
				held.project_key, held.person, held.owner, held.parties, titled.project_key, titled.owner, titled.parties)::text)
			from (select unnest($1::text[]) as id union select session_id from delivery_session_group_members
				union select unnest(named_pulls.sessions) from named_pulls) named
			left join agent_sessions held on held.id = named.id
			left join session_titles titled on titled.session_id = named.id), '{}'),
		coalesce((
			select jsonb_object_agg(pull.id, concat_ws(' ',
				(select string_agg(concat_ws(' ', head.issue_key, head.target_project_keys::text, head.target_owner_required, head.words_unread), ' ' order by head.issue_key)
					from pull_request_heads head
					where head.number = split_part(pull.id, '#', 2)::int and lower(head.repo) = split_part(pull.id, '#', 1)),
				(select concat_ws(' ', item.item_claim_issue_keys::text, item.item_claims_unread, item.item_words_unread)
					from pull_request_items item
					where item.number = split_part(pull.id, '#', 2)::int and item.repo = split_part(pull.id, '#', 1)),
				(select concat_ws(' ', row.target_project_keys::text, row.target_owner_required, row.words_unread, ` + storedKeysSQL("deploy") + `)
					from delivery_pull_requests row left join deploys deploy on deploy.id = row.deploy_id
					where row.number = split_part(pull.id, '#', 2)::int and lower(row.repo) = split_part(pull.id, '#', 1))))
			from (select unnest($2::text[]) as id
				union select lower(repo) || '#' || number from named_pulls
				union select lower(checked.repo) || '#' || checked.number from (` + delivery.CheckedPullRequestsSQL("$7::text", "$4::timestamptz", "$5::timestamptz") + `) checked
			) pull), '{}'),
		coalesce((
			select jsonb_object_agg(run.id, (select ` + storedKeysSQL("row") + ` from delivery_runs row
				where row.repo = split_part(run.id, '#', 1) and row.run_id = split_part(run.id, '#', 2)::bigint))
			from (select unnest($8::text[]) as id
				union select read.repo || '#' || read.run_id from (` + delivery.WindowRunsSQL("$9::text", "$4::timestamptz", "$5::timestamptz") + `) read
			) run), '{}'),
		coalesce((
			select jsonb_object_agg(reader.sees, jsonb_build_array(` + sortedNamesSQL(store.ClosedRepositoriesSQL(readerProjectsSQL, "true")) + `,
				` + sortedNamesSQL(store.HiddenNamedRepositoriesSQL(readerProjectsSQL, "true")) + `)::text)
			from unnest($3::text[]) as reader(sees)), '{}')`

const readerProjectsSQL = "array(select jsonb_array_elements_text(reader.sees::jsonb))"

func storedKeysSQL(row string) string {
	return "concat_ws(' ', " + row + ".target_project_keys::text, " + row + ".target_owner_required, " + row + ".source_rule_required, " + row + ".words_unread)"
}

func sortedNamesSQL(names string) string {
	return "(select string_agg(given.name, ' ' order by given.name) from unnest(" + names + ") as given(name))"
}

// deliveryInputNames says whose inputs to read. from and to give the window of a body that is read now, waitingIn the
// repository whose waiting pull requests it shows, checkedIn the one whose check runs of pull requests it shows, and runsIn
// the one whose other runs it shows.
type deliveryInputNames struct {
	sessions, pulls, runs, readers []string
	from, to                       *time.Time
	waitingIn, checkedIn, runsIn   *string
}

func readDeliveryInputs(ctx context.Context, q store.Queryer, named deliveryInputNames) (deliveryInputs, error) {
	var inputs deliveryInputs
	err := store.AsOwnerIn(ctx, q, ownerComparesDeliveryInputs, func(q store.Queryer) error {
		return q.QueryRow(ctx, deliveryInputsSQL, named.sessions, named.pulls, named.readers, named.from, named.to, named.waitingIn, named.checkedIn, named.runs, named.runsIn).
			Scan(&inputs.projects, &inputs.members, &inputs.unfetchable, &inputs.sessions, &inputs.pulls, &inputs.runs, &inputs.repositories)
	})
	return inputs, err
}

// readKeptDeliveryInputs reads the inputs of the body that ctx reads for, and none where the body leaves out nothing that
// its reader may not see or is not kept.
func readKeptDeliveryInputs(ctx context.Context, q store.Queryer, viewer model.Viewer, named deliveryInputNames) (deliveryInputs, error) {
	if _, socket := model.SocketReader(ctx); !socket || !viewerHidesRows(ctx) {
		return deliveryInputs{}, nil
	}
	sees, err := json.Marshal(append([]string{}, viewer.Sees...))
	if err != nil {
		return deliveryInputs{}, err
	}
	named.readers = []string{string(sees)}
	return readDeliveryInputs(ctx, q, named)
}

func (kept deliveryInputs) sameIn(now deliveryInputs) bool {
	return kept.projects == now.projects && kept.members == now.members && kept.unfetchable == now.unfetchable &&
		sameKeysIn(kept.sessions, now.sessions) && sameKeysIn(kept.pulls, now.pulls) &&
		sameKeysIn(kept.runs, now.runs) && sameKeysIn(kept.repositories, now.repositories)
}

func sameKeysIn(kept, now map[string]string) bool {
	for id, keys := range kept {
		if now[id] != keys {
			return false
		}
	}
	return true
}

func (s *server) projectDeliveryRowsOn(ctx context.Context, q store.Queryer, pop *deliveryPopulation, earlier *[]delivery.DeliveryPullRequest) error {
	viewer, err := s.requestViewer(ctx)
	if err != nil || viewer.All {
		return err
	}
	populations := [][]delivery.DeliveryPullRequest{pop.prs, pop.waiting}
	if earlier != nil {
		populations = append(populations, *earlier)
	}
	var issues, sessions []string
	var pulls []delivery.PullRequestKey
	seen := map[delivery.PullRequestKey]bool{}
	for _, rows := range populations {
		for _, row := range rows {
			pull := delivery.PullRequestKey{Repo: refs.RepoKey(row.Repo), Number: row.Number}
			if !seen[pull] {
				seen[pull] = true
				pulls = append(pulls, pull)
			}
			if row.IssueKey != nil {
				issues = append(issues, *row.IssueKey)
			}
			sessions = append(sessions, row.Sessions...)
		}
	}
	var denied map[delivery.PullRequestKey]bool
	if !viewer.EveryProject {
		uses, err := s.readPullRequestItemUses(ctx, q, viewer, pulls)
		if err != nil {
			return err
		}
		denied = make(map[delivery.PullRequestKey]bool, len(pulls))
		for i, pull := range pulls {
			denied[pull] = uses[i].Hidden || uses[i].UnobservedKind
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, issues)
	if err != nil {
		return err
	}
	named := make([]contracts.DispatchWorkflowActor, len(sessions))
	for i, id := range sessions {
		named[i] = contracts.DispatchWorkflowActor{Kind: "session", ID: id}
	}
	hides, err := hiddenAgents(ctx, q, viewer, named)
	if err != nil {
		return err
	}
	hidesSession := func(id string) bool {
		return hides(contracts.DispatchWorkflowActor{Kind: "session", ID: id})
	}
	project := func(rows []delivery.DeliveryPullRequest) []delivery.DeliveryPullRequest {
		rows = slices.DeleteFunc(slices.Clone(rows), func(row delivery.DeliveryPullRequest) bool {
			return denied[delivery.PullRequestKey{Repo: refs.RepoKey(row.Repo), Number: row.Number}] || row.IssueKey != nil && hidden[*row.IssueKey]
		})
		for i := range rows {
			if slices.ContainsFunc(rows[i].Sessions, hidesSession) {
				rows[i].Sessions = slices.DeleteFunc(slices.Clone(rows[i].Sessions), hidesSession)
			}
		}
		return rows
	}
	pop.prs, pop.waiting = project(pop.prs), project(pop.waiting)
	if earlier != nil {
		*earlier = project(*earlier)
	}
	return nil
}

func (s *server) projectDeliveryCheckRunsOn(ctx context.Context, q store.Queryer, viewer model.Viewer, repo string, checks delivery.RunsWithJobs) (delivery.RunsWithJobs, error) {
	if viewer.All || viewer.EveryProject {
		return checks, nil
	}
	var pulls []delivery.PullRequestKey
	seen := map[int]bool{}
	for _, run := range checks.Runs {
		if run.PRNumber != nil && !seen[*run.PRNumber] {
			seen[*run.PRNumber] = true
			pulls = append(pulls, delivery.PullRequestKey{Repo: repo, Number: *run.PRNumber})
		}
	}
	if len(pulls) == 0 {
		return checks, nil
	}
	uses, err := s.readPullRequestItemUses(ctx, q, viewer, pulls)
	if err != nil {
		return delivery.RunsWithJobs{}, err
	}
	denied := make(map[int]bool, len(pulls))
	for i, pull := range pulls {
		denied[pull.Number] = uses[i].Hidden || uses[i].UnobservedKind
	}
	checks.Runs, checks.Jobs = runsWhere(checks.Runs, checks.Jobs, func(run delivery.DeliveryRun) bool {
		return run.PRNumber == nil || !denied[*run.PRNumber]
	})
	return checks, nil
}
