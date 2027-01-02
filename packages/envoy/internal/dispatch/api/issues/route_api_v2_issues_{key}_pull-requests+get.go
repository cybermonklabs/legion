package issues

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/pull-requests", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true,
		Read: core.ReadNoHistory,
		Description: "List the pull requests Dispatch credits to this issue, including closed ones, by repository and number. " +
			"An external link alone does not credit a pull request. Each item says whether it is a draft (null where the records do not say) " +
			"and names the checks that fail at its head in Dispatch's CI record, each with when it failed. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset, revision}. Revision is an opaque string for the ordered list of repositories, numbers and states, " +
			"and not for draft or failed_checks; discard pages whose revisions differ. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  (&Server{Server: s}).listIssuePullRequestsV2,
		Resource: "pull-requests", Kind: routing.KindCollection,
		Query:    core.PageQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: pageOfIssuePullRequestV2{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})

type issuePullRequestV2 struct {
	Repo         string                   `json:"repo"`
	Number       int                      `json:"number"`
	State        string                   `json:"state"`
	Draft        *bool                    `json:"draft" description:"Whether the pull request is a draft: the merge window's facts where they were read at its current head, else its newest draft or ready record, else null."`
	FailedChecks []issuePullFailedCheckV2 `json:"failed_checks" nullable:"false" description:"The checks that fail at the pull request's current head in Dispatch's CI record, as the merge window judges a name (the newest run of each App, and the newest status of a context), by name. A name a gap of the record touches is left out, and so are the checks the merge window writes itself (merge-window, Legion merge order, merge-bot) and legion-verdict; a tester or architect verdict counts only from Dispatch's verdict App. Empty where none fails or the record holds nothing of the head."`
}

type issuePullFailedCheckV2 struct {
	Name string     `json:"name"`
	At   *time.Time `json:"at" description:"When the newest failing run that decides the name completed, else when the failing status was set; null where the record gives no time."`
}

type issuePullRow struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	State   string `json:"state"`
	Draft   *bool  `json:"draft"`
	HeadSHA string `json:"head_sha"`
}

type pageOfIssuePullRequestV2 struct {
	core.Page[issuePullRequestV2] `dispatch:"private"`
	Revision                      string `json:"revision"`
}

const issuePullRequestsPage = `
	with credited as materialized (
		select h.repo, h.number, h.state, coalesce(h.head_sha, '') as head_sha from pull_request_heads h
		where h.issue_key = $1 and ` + delivery.HeadWinsItsSpellings + `
	), selected as (
		select c.repo, c.number, c.state, c.head_sha,
			case
				when facts.draft is not null and facts.head_sha = c.head_sha and not ('state' = any(facts.unread)) then facts.draft
				when drafted.kind = 'convert_to_draft' then true
				when drafted.kind = 'ready_for_review' then false
			end as draft
		from credited c
		left join lateral (
			select f.draft, f.head_sha, f.unread from pull_request_window_facts f
			where lower(f.repo) = lower(c.repo) and f.number = c.number
			order by (f.repo = c.repo) desc, f.repo collate "C" limit 1
		) facts on true
		left join lateral (
			select e.kind from merge_window_events e
			where lower(e.repo) = lower(c.repo) and e.number = c.number and e.kind in ('convert_to_draft', 'ready_for_review')
			order by e.event_at desc, e.id desc limit 1
		) drafted on true
		order by lower(c.repo), c.number limit $2 offset $3
	)
	select exists (select 1 from issues where key = $1), count(*),
		encode(sha256(convert_to(coalesce(jsonb_agg(jsonb_build_object('repo', repo, 'number', number, 'state', state)
			order by lower(repo), number), '[]'::jsonb)::text, 'UTF8')), 'hex'),
		(select coalesce(jsonb_agg(to_jsonb(selected) order by lower(repo), number), '[]'::jsonb) from selected)
	from credited`

func (s *Server) listIssuePullRequestsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	query := core.V2Query[core.PageQuery](r)
	var rows []issuePullRow
	var total int
	var held bool
	var revision string
	if !access.HidesIssue(r.Context(), key) {
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), issuePullRequestsPage, key, query.Limit, query.Offset).Scan(&held, &total, &revision, &rows); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if !held {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	pulls, err := s.withFailedChecks(r, rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, pageOfIssuePullRequestV2{Page: core.NewPage(pulls, total, query), Revision: revision})
}

func (s *Server) withFailedChecks(r *http.Request, rows []issuePullRow) ([]issuePullRequestV2, error) {
	pulls := make([]issuePullRequestV2, len(rows))
	var refs []cievents.HeadRef
	var asked []int
	for i, row := range rows {
		pulls[i] = issuePullRequestV2{Repo: row.Repo, Number: row.Number, State: row.State, Draft: row.Draft,
			FailedChecks: []issuePullFailedCheckV2{}}
		if row.HeadSHA != "" {
			refs = append(refs, cievents.HeadRef{Repo: row.Repo, SHA: row.HeadSHA})
			asked = append(asked, i)
		}
	}
	heads, err := s.Deps.CiEvidence().ReadHeads(r.Context(), refs)
	if err != nil {
		return nil, err
	}
	for n, head := range heads {
		pulls[asked[n]].FailedChecks = failedChecks(head, s.Deps.DispatchChecks.VerdictAppID)
	}
	return pulls, nil
}

func failedChecks(head cievents.Head, verdictAppID string) []issuePullFailedCheckV2 {
	failed := []issuePullFailedCheckV2{}
	if !head.Known {
		return failed
	}
	view := delivery.WindowView(head, verdictAppID)
	for _, name := range slices.Sorted(maps.Keys(view.Failed)) {
		failed = append(failed, issuePullFailedCheckV2{Name: name, At: failedAt(head, view, name)})
	}
	return failed
}

func failedAt(head cievents.Head, view cievents.WindowChecks, name string) *time.Time {
	deciding := map[int64]bool{}
	for _, run := range view.AppRuns {
		switch cievidence.Conclusion(run.Conclusion).Class() {
		case cievidence.ClassFail, cievidence.ClassCancelled:
			deciding[run.ID] = run.Name == name && run.Status == string(cievidence.RunCompleted)
		}
	}
	var at *time.Time
	for _, run := range head.Runs {
		if deciding[run.ID] && !run.CompletedAt.IsZero() && (at == nil || run.CompletedAt.After(*at)) {
			completed := run.CompletedAt.UTC()
			at = &completed
		}
	}
	if at != nil {
		return at
	}
	for _, status := range view.Statuses {
		if status.Context == name && (status.State == string(cievidence.StateFailure) || status.State == string(cievidence.StateError)) && !status.CreatedAt.IsZero() {
			created := status.CreatedAt.UTC()
			return &created
		}
	}
	return nil
}
