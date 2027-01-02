package lists

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func appendJSONStringPtr(out []byte, p *string) []byte {
	if p == nil {
		return append(out, "null"...)
	}
	return appendJSONString(out, *p)
}

func appendJSONIntPtr(out []byte, p *int) []byte {
	if p == nil {
		return append(out, "null"...)
	}
	return strconv.AppendInt(out, int64(*p), 10)
}

func appendJSONStringSlice(out []byte, items []string) []byte {
	if items == nil {
		return append(out, "null"...)
	}
	out = append(out, '[')
	for i, item := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = appendJSONString(out, item)
	}
	return append(out, ']')
}

func appendActorJSON(out []byte, actor *model.Actor) []byte {
	if actor == nil {
		return append(out, "null"...)
	}
	out = append(out, `{"kind":`...)
	out = appendJSONString(out, actor.Kind)
	out = append(out, `,"id":`...)
	out = appendJSONString(out, actor.ID)
	if actor.Origin != nil {
		out = append(out, `,"origin":{`...)
		o := actor.Origin
		first := true
		writeField := func(name, val string) {
			if val == "" {
				return
			}
			if !first {
				out = append(out, ',')
			}
			first = false
			out = append(out, name...)
			out = appendJSONString(out, val)
		}
		writeField(`"host":`, o.Host)
		writeField(`"machine":`, o.Machine)
		writeField(`"cwd":`, o.Cwd)
		writeField(`"tmux":`, o.Tmux)
		writeField(`"pane":`, o.Pane)
		writeField(`"session_title":`, o.SessionTitle)
		out = append(out, '}')
	}
	if actor.Owner != nil {
		out = append(out, `,"owner":`...)
		out = appendJSONString(out, *actor.Owner)
	}
	if actor.Service != nil {
		out = append(out, `,"service":`...)
		out = appendJSONString(out, *actor.Service)
	}
	if actor.Project != nil {
		out = append(out, `,"project":`...)
		out = appendJSONString(out, *actor.Project)
	}
	if actor.Act != nil {
		out = append(out, `,"act":{`...)
		a := actor.Act
		first := true
		comma := func() {
			if !first {
				out = append(out, ',')
			}
			first = false
		}
		if a.Session != "" {
			comma()
			out = append(out, `"session":`...)
			out = appendJSONString(out, a.Session)
		}
		if a.SessionProven {
			comma()
			out = append(out, `"session_proven":true`...)
		}
		if a.TokenID != "" {
			comma()
			out = append(out, `"token_id":`...)
			out = appendJSONString(out, a.TokenID)
		}
		if a.TokenName != "" {
			comma()
			out = append(out, `"token_name":`...)
			out = appendJSONString(out, a.TokenName)
		}
		if len(a.Scopes) > 0 {
			comma()
			out = append(out, `"scopes":`...)
			out = appendJSONStringSlice(out, a.Scopes)
		}
		if a.Agent != "" {
			comma()
			out = append(out, `"agent":`...)
			out = appendJSONString(out, a.Agent)
		}
		if a.Run != "" {
			comma()
			out = append(out, `"run":`...)
			out = appendJSONString(out, a.Run)
		}
		out = append(out, '}')
	}
	if actor.Proven {
		out = append(out, `,"proven":true`...)
	}
	return append(out, '}')
}

func appendProgressCountJSON(out []byte, p *model.ProgressCount) []byte {
	if p == nil {
		return append(out, "null"...)
	}
	out = append(out, `{"done":`...)
	out = strconv.AppendInt(out, int64(p.Done), 10)
	out = append(out, `,"total":`...)
	out = strconv.AppendInt(out, int64(p.Total), 10)
	return append(out, '}')
}

func writeIssueSummaryJSON(w *entryJSON, issue *displaymodel.IssueSummary) {
	w.out = append(w.out, `{"key":`...)
	w.out = appendJSONString(w.out, issue.Key)
	w.out = append(w.out, `,"title":`...)
	w.out = appendJSONString(w.out, issue.Title)
	w.out = append(w.out, `,"status":`...)
	w.out = appendJSONString(w.out, issue.Status)
	w.out = append(w.out, `,"priority":`...)
	w.out = appendJSONIntPtr(w.out, issue.Priority)
	w.out = append(w.out, `,"resolved_priority":`...)
	w.out = appendJSONIntPtr(w.out, issue.ResolvedPriority)
	w.out = append(w.out, `,"priority_from":`...)
	w.out = appendJSONStringPtr(w.out, issue.PriorityFrom)
	w.out = append(w.out, `,"rank":`...)
	w.out = appendJSONString(w.out, issue.Rank)
	w.out = append(w.out, `,"labels":`...)
	w.out = appendJSONStringSlice(w.out, issue.Labels)
	w.out = append(w.out, `,"parent":`...)
	w.out = appendJSONStringPtr(w.out, issue.Parent)
	w.out = append(w.out, `,"blocked_by":`...)
	w.out = appendJSONStringSlice(w.out, issue.BlockedBy)
	w.out = append(w.out, `,"needs":`...)
	w.out = appendJSONStringSlice(w.out, issue.Needs)
	w.out = append(w.out, `,"advances":`...)
	if issue.Advances == nil {
		w.out = append(w.out, "null"...)
	} else {
		w.out = append(w.out, '[')
		for i, adv := range issue.Advances {
			if i > 0 {
				w.out = append(w.out, ',')
			}
			w.out = append(w.out, `{"id":`...)
			w.out = appendJSONString(w.out, adv.ID)
			if adv.Inherited {
				w.out = append(w.out, `,"inherited":true}`...)
			} else {
				w.out = append(w.out, `,"inherited":false}`...)
			}
		}
		w.out = append(w.out, ']')
	}
	w.out = append(w.out, `,"advances_revision":`...)
	w.out = strconv.AppendInt(w.out, issue.AdvancesRevision, 10)
	if issue.MovedAt != nil {
		w.out = append(w.out, `,"moved_at":`...)
		w.time(*issue.MovedAt)
	}
	if issue.MovedBy != nil {
		w.out = append(w.out, `,"moved_by":`...)
		w.out = appendActorJSON(w.out, issue.MovedBy)
	}
	w.out = append(w.out, `,"assignee":`...)
	w.out = appendJSONStringPtr(w.out, issue.Assignee)
	w.out = append(w.out, `,"claim":`...)
	if issue.Claim == nil {
		w.out = append(w.out, "null"...)
	} else {
		w.out = append(w.out, `{"actor":`...)
		w.out = appendActorJSON(w.out, &issue.Claim.Actor)
		w.out = append(w.out, `,"at":`...)
		w.time(issue.Claim.At)
		w.out = append(w.out, '}')
	}
	if claim := issue.ClaimLiveness; claim != nil {
		w.out = append(w.out, `,"claim_liveness":{"holder_state":`...)
		w.out = appendJSONStringPtr(w.out, claim.HolderState)
		w.out = append(w.out, `,"last_seen":`...)
		if claim.LastSeen != nil {
			w.time(*claim.LastSeen)
		} else {
			w.out = append(w.out, "null"...)
		}
		w.out = append(w.out, `,"takeable_at":`...)
		if claim.TakeableAt != nil {
			w.time(*claim.TakeableAt)
		} else {
			w.out = append(w.out, "null"...)
		}
		w.out = append(w.out, '}')
	}
	w.out = append(w.out, `,"components":{"mode":`...)
	w.out = appendJSONString(w.out, issue.Components.Mode)
	w.out = append(w.out, `,"ids":`...)
	w.out = appendJSONStringSlice(w.out, issue.Components.IDs)
	w.out = append(w.out, `,"unknown":`...)
	w.out = appendJSONStringSlice(w.out, issue.Components.Unknown)
	w.out = append(w.out, `,"reason":`...)
	w.out = appendJSONStringPtr(w.out, issue.Components.Reason)
	w.out = append(w.out, `,"inherited_from":`...)
	w.out = appendJSONStringPtr(w.out, issue.Components.InheritedFrom)
	w.out = append(w.out, `},"route":`...)
	w.out = appendJSONStringPtr(w.out, issue.Route)
	w.out = append(w.out, `,"repo":`...)
	w.out = appendJSONStringPtr(w.out, issue.Repo)
	w.out = append(w.out, `,"resolved_repo":`...)
	w.out = appendJSONStringPtr(w.out, issue.ResolvedRepo)
	w.out = append(w.out, `,"due_date":`...)
	w.out = appendJSONStringPtr(w.out, issue.DueDate)
	w.out = append(w.out, `,"route_status":`...)
	w.out = appendJSONStringPtr(w.out, issue.RouteStatus)
	w.out = append(w.out, `,"route_holder":`...)
	w.out = appendJSONStringPtr(w.out, issue.RouteHolder)
	w.out = append(w.out, `,"route_status_reason":`...)
	w.out = appendJSONStringPtr(w.out, issue.RouteStatusReason)
	w.out = append(w.out, `,"created_by":`...)
	w.out = appendActorJSON(w.out, issue.CreatedBy)
	w.out = append(w.out, `,"created_at":`...)
	w.time(issue.CreatedAt)
	w.out = append(w.out, `,"updated_at":`...)
	w.time(issue.UpdatedAt)
	w.out = append(w.out, `,"closed_at":`...)
	w.moment(issue.ClosedAt)
	if issue.CancelledCloseSeq > 0 {
		w.out = append(w.out, `,"cancelled_close_seq":`...)
		w.out = strconv.AppendInt(w.out, issue.CancelledCloseSeq, 10)
	}
	w.out = append(w.out, `,"last_seq":`...)
	w.out = strconv.AppendInt(w.out, int64(issue.LastSeq), 10)
	if issue.RankRevision != nil {
		w.out = append(w.out, `,"rank_revision":`...)
		w.out = strconv.AppendInt(w.out, *issue.RankRevision, 10)
	}
	w.out = append(w.out, `,"primary_artifact_id":`...)
	w.out = appendJSONString(w.out, issue.PrimaryArtifactID)
	w.out = append(w.out, `,"open_asks":`...)
	w.out = strconv.AppendInt(w.out, int64(issue.OpenAsks), 10)
	w.out = append(w.out, `,"progress":{"tasks":`...)
	w.out = appendProgressCountJSON(w.out, issue.Progress.Tasks)
	w.out = append(w.out, `,"children":`...)
	w.out = appendProgressCountJSON(w.out, issue.Progress.Children)
	w.out = append(w.out, '}')
	if issue.BillingOwnerEmail != nil {
		w.out = append(w.out, `,"billing_owner_email":`...)
		w.out = appendJSONStringPtr(w.out, *issue.BillingOwnerEmail)
	}
	if len(issue.ComponentsReasonTree) > 0 {
		tree, err := json.Marshal(issue.ComponentsReasonTree)
		if err != nil {
			w.err = err
			return
		}
		w.out = append(w.out, `,"components_reason_tree":`...)
		w.out = append(w.out, tree...)
	}
	w.out = append(w.out, '}')
}

func (s *Server) QueryListingAtCut(ctx context.Context, listQuery string, arguments []any, scan func(pgx.Rows) error) error {
	return s.StoreOf(ctx).Pool.SendBatch(ctx, listingAtCut(listQuery, arguments, scan)).Close()
}

func listingAtCut(listQuery string, arguments []any, scan func(pgx.Rows) error) *pgx.Batch {
	batch := &pgx.Batch{}
	store.QueueLocalSetting(batch, "plan_cache_mode", "force_custom_plan")
	store.QueueLocalSetting(batch, "enable_material", "off")
	batch.Queue(listQuery, arguments...).Query(scan)
	return batch
}

func (s *Server) readListingAtCut(ctx context.Context, listing func(ctx context.Context) (query string, arguments []any), scan func(pgx.Rows) error) (context.Context, error) {
	seen := ctx
	err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
		if seen, _, err = core.SnapshotViewerOf(ctx, tx); err != nil {
			return err
		}
		query, arguments := listing(seen)
		return tx.SendBatch(seen, listingAtCut(query, arguments, scan)).Close()
	})
	return seen, err
}

// ScanIssueSummaries reads a listing at a past time. Its context carries the viewer that the listing's own snapshot holds, for
// whom listing names the statement, and by whom the caller shapes the answer.
func (s *Server) ScanIssueSummaries(ctx context.Context, listing func(ctx context.Context) (query string, arguments []any)) (context.Context, []displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	ctx, err := s.readListingAtCut(ctx, listing, func(rows pgx.Rows) error {
		actors := make(issuekit.ActorDecodeCache)
		var row IssueSummaryRow
		targets := row.Targets()
		for rows.Next() {
			row = IssueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			issue, err := row.ResolveWith(actors)
			if err != nil {
				return err
			}
			issues = append(issues, issue)
		}
		return nil
	})
	if err != nil {
		return ctx, nil, err
	}
	return ctx, issues, nil
}

// ScanIssuePage is ScanIssueSummaries for one page, with the count of the whole listing.
func (s *Server) ScanIssuePage(ctx context.Context, listing func(ctx context.Context) (query string, arguments []any)) (context.Context, []displaymodel.IssueSummary, int, error) {
	issues := []displaymodel.IssueSummary{}
	total := 0
	ctx, err := s.readListingAtCut(ctx, listing, func(rows pgx.Rows) error {
		actors := make(issuekit.ActorDecodeCache)
		var row IssueSummaryRow
		var inPage bool
		targets := row.Targets(&total, &inPage)
		for rows.Next() {
			row = IssueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			if !inPage {
				continue
			}
			issue, err := row.ResolveWith(actors)
			if err != nil {
				return err
			}
			issues = append(issues, issue)
		}
		return nil
	})
	if err != nil {
		return ctx, nil, 0, err
	}
	return ctx, issues, total, nil
}

func ComponentsReasonOf(reader *texttrees.Reader, issue *displaymodel.IssueSummary) {
	if issue.Components.Mode == "none" {
		reader.TextOf(&issue.ComponentsReasonTree, issue.Components.Reason)
	}
}

type IssueSummaryRow struct {
	Issue      displaymodel.IssueSummary `json:"-" dispatch:"private"`
	CreatedBy  []byte                    `json:"-" dispatch:"private"`
	MovedBy    []byte                    `json:"-" dispatch:"private"`
	Advances   issuekit.AdvancesScan     `json:"-" dispatch:"private"`
	Claim      issuekit.ClaimScan        `json:"-" dispatch:"private"`
	Progress   issuekit.ProgressScan     `json:"-" dispatch:"private"`
	Components issuekit.ComponentsScan   `json:"-" dispatch:"private"`
	Repo       core.RepoScan             `json:"-" dispatch:"private"`
}

func (r *IssueSummaryRow) Targets(leading ...any) []any {
	targets := append(leading, &r.Issue.Key, &r.Issue.Title, &r.Issue.Status, &r.Issue.Priority, &r.Issue.Rank, &r.Issue.Labels, &r.Issue.Parent, &r.Issue.BlockedBy)
	targets = append(targets, r.Advances.Targets()...)
	targets = append(targets, &r.Issue.MovedAt, &r.MovedBy, &r.Issue.ResolvedPriority, &r.Issue.PriorityFrom)
	targets = append(targets, &r.Issue.Assignee, &r.Issue.Route, &r.Issue.UpdatedAt, &r.Issue.LastSeq, &r.Issue.RankRevision, &r.CreatedBy, &r.Issue.CreatedAt, &r.Issue.PrimaryArtifactID)
	targets = append(targets, r.Claim.Targets()...)
	targets = append(targets, &r.Issue.OpenAsks)
	targets = append(targets, r.Progress.Targets()...)
	targets = append(targets, r.Components.Targets()...)
	targets = append(targets, r.Repo.Targets()...)
	return append(targets, &r.Issue.DueDate, &r.Issue.ClosedAt, &r.Issue.CancelledCloseSeq)
}

// summaryEligibility answers whether any blocker holds the issue, and the unmet blockers its
// reader sees: a null among them is an unmet blocker the reader does not see
// (issueKeyedSummaryJoins), which holds the issue and is named to nobody.
func summaryEligibility(unmet []*string) model.IssueEligibility {
	seen := make([]string, 0, len(unmet))
	for _, key := range unmet {
		if key != nil {
			seen = append(seen, *key)
		}
	}
	eligibility := model.NewIssueEligibility(seen)
	eligible := len(unmet) == 0
	eligibility.Eligible = &eligible
	return eligibility
}

func (r *IssueSummaryRow) ResolveWith(actors issuekit.ActorDecodeCache) (displaymodel.IssueSummary, error) {
	issue := r.Issue
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	var err error
	if issue.CreatedBy, err = actors.Decode(r.CreatedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s created_by actor: %w", issue.Key, err)
	}
	if issue.MovedBy, err = actors.Decode(r.MovedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s moved_by actor: %w", issue.Key, err)
	}
	if issue.Repo, issue.ResolvedRepo, err = r.Repo.Resolve(issue.Key); err != nil {
		return displaymodel.IssueSummary{}, err
	}
	claim, err := r.Claim.ResolveWith(issue.Key, actors)
	if err != nil {
		return displaymodel.IssueSummary{}, err
	}
	issue.Claim = claim
	issue.Advances = r.Advances.Resolve()
	issue.AdvancesRevision = r.Advances.Revision
	issue.Progress = r.Progress.Resolve()
	issue.Components = r.Components.Resolve(issue.Key)
	return issue, nil
}
