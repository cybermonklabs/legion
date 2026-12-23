package api

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type DaemonProofCensusReport struct {
	Status       string
	Reason       string
	Snapshot     time.Time
	Examined     int
	Repositories []DaemonProofRepository
	Rows         []DaemonProofRow
}

type DaemonProofRepository struct {
	Repo      string    `json:"repo"`
	PassID    string    `json:"pass_id,omitempty"`
	PassAt    time.Time `json:"pass_at,omitzero"`
	Inventory int       `json:"inventory"`
	Stored    int       `json:"stored"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
}

type DaemonProofRow struct {
	Repo          string
	Number        int
	Head          string
	InventoryHead string
	Issue         string
	Unread        []string
	Losses        []DaemonProofLoss
}

type DaemonProofLoss struct {
	Selector string           `json:"selector"`
	Reason   string           `json:"reason"`
	Issue    string           `json:"issue"`
	Runs     []DaemonProofRun `json:"runs"`
}

type DaemonProofRun struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
	ID    string `json:"run"`
}

const (
	censusComplete   = "complete"
	censusIncomplete = "incomplete"
	censusUnknown    = "unknown"
	currentGate      = "current_gate"
	cutoverGate      = "cutover_gate"
	perPullRequest   = "per_pull_request"
)

type daemonProofCandidate struct {
	row  DaemonProofRow
	base string
	gate workflowstore.DaemonProofSelections
}

// DaemonProofCensus compares reader decisions over one snapshot of attributed open heads.
// It closes the read transaction before asking the conflict worker about any accepted commit.
func (g *GateReader) DaemonProofCensus(ctx context.Context, repos []string, inventory map[string]delivery.OpenPullInventory) DaemonProofCensusReport {
	report := DaemonProofCensusReport{Status: censusComplete}
	if len(repos) == 0 {
		report.Status, report.Reason = censusUnknown, "empty_scope"
		return report
	}
	for _, repo := range repos {
		report.Repositories = append(report.Repositories, DaemonProofRepository{Repo: repo, Status: censusIncomplete, Reason: "snapshot_unread"})
	}
	if g.s.deps.Store == nil {
		report.Status, report.Reason = censusIncomplete, "database_unavailable"
		return report
	}
	var candidates []daemonProofCandidate
	err := pgx.BeginTxFunc(ctx, g.s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select transaction_timestamp()`).Scan(&report.Snapshot); err != nil {
			return err
		}
		return report.readCandidates(ctx, tx, inventory, &candidates)
	})
	if err != nil {
		// An error can contain query data or credentials from a failed connection.
		report.Status, report.Reason = censusIncomplete, "database_read_failed"
		for i := range report.Repositories {
			repo := &report.Repositories[i]
			repo.Status, repo.Reason = censusIncomplete, "snapshot_unread"
		}
		return report
	}

	for i := range candidates {
		c := &candidates[i]
		if ctx.Err() != nil {
			c.row.Unread = append(c.row.Unread, "census_context_ended")
		} else if g.compareDaemonProof(ctx, c) {
			report.Examined++
		}
		if len(c.row.Unread) != 0 {
			for i := range report.Repositories {
				r := &report.Repositories[i]
				if r.Repo == c.row.Repo && r.Status == censusComplete {
					r.Status, r.Reason = censusIncomplete, "pull_request_unread"
					break
				}
			}
		}
		if len(c.row.Losses) != 0 || len(c.row.Unread) != 0 {
			report.Rows = append(report.Rows, c.row)
		}
	}
	for _, r := range report.Repositories {
		if r.Status != censusComplete {
			report.Status = censusIncomplete
			break
		}
	}
	if report.Examined == 0 && len(report.Rows) == 0 && !slices.ContainsFunc(report.Repositories, func(r DaemonProofRepository) bool { return r.Status != censusUnknown }) {
		report.Status, report.Reason = censusUnknown, "empty_open_inventory"
	}
	slices.SortFunc(report.Rows, compareCensusRows)
	return report
}

func compareCensusRows(a, b DaemonProofRow) int {
	if a.Repo < b.Repo {
		return -1
	}
	if a.Repo > b.Repo {
		return 1
	}
	return a.Number - b.Number
}

func (r *DaemonProofCensusReport) readCandidates(ctx context.Context, tx pgx.Tx, inventory map[string]delivery.OpenPullInventory, candidates *[]daemonProofCandidate) error {
	type issueEvidence struct {
		plan *workflowstore.Plan
		runs []workflowstore.StepRead
	}
	issues := make(map[string]issueEvidence)
	load := func(key string) (issueEvidence, error) {
		if entry, held := issues[key]; held {
			return entry, nil
		}
		plan, err := workflowstore.NewestPlan(ctx, tx, key)
		if err != nil {
			return issueEvidence{}, err
		}
		runs, err := workflowstore.IssueSteps(ctx, tx, key)
		if err != nil {
			return issueEvidence{}, err
		}
		entry := issueEvidence{plan: plan, runs: runs}
		issues[key] = entry
		return entry, nil
	}
	for i := range r.Repositories {
		coverage := &r.Repositories[i]
		repo := coverage.Repo
		pass := inventory[repo]
		heads, err := delivery.ReadOpenCensusHeads(ctx, tx, repo, pass.ClaimsOnly)
		if err != nil {
			return err
		}
		for _, head := range r.coveredHeads(coverage, pass, heads) {
			row := DaemonProofRow{Repo: repo, Number: head.Number, Head: head.Head, Issue: head.GateIssue}
			if head.AttributionUnread {
				row.Unread = append(row.Unread, "attribution_unread")
				*candidates = append(*candidates, daemonProofCandidate{row: row})
				continue
			}
			c := daemonProofCandidate{row: row, base: head.Base}
			if pass.DirectBase != nil {
				c.base = *pass.DirectBase
			}
			if head.GateIssue != "" {
				evidence, err := load(head.GateIssue)
				if err != nil {
					c.row.Unread = append(c.row.Unread, "gate_workflow_unread")
					r.Rows = append(r.Rows, c.row)
					return err
				}
				c.gate = workflowstore.SelectDaemonProofCensus(evidence.plan, evidence.runs,
					head.GateIssue, legionDaemonSessionOf(head.GateIssue), repo, head.Number, head.Branch)
			}
			historical := c.gate.HistoricalNames
			if head.PullRequestIssue != head.GateIssue {
				c.row.addClassificationLoss(cutoverGate, head.GateIssue, historical)
				historical = nil
				if head.PullRequestIssue != "" {
					evidence, err := load(head.PullRequestIssue)
					if err != nil {
						c.row.Unread = append(c.row.Unread, "per_pull_request_workflow_unread")
						r.Rows = append(r.Rows, c.row)
						return err
					}
					historical = workflowstore.SelectDaemonProofCensus(nil, evidence.runs,
						head.PullRequestIssue, "", repo, head.Number, head.Branch).HistoricalNames
				}
			}
			c.row.addClassificationLoss(perPullRequest, head.PullRequestIssue, historical)
			c.gate.HistoricalNames = nil
			*candidates = append(*candidates, c)
		}
	}
	return nil
}

func (r *DaemonProofCensusReport) coveredHeads(coverage *DaemonProofRepository, pass delivery.OpenPullInventory, heads []delivery.CensusOpenHead) []delivery.CensusOpenHead {
	coverage.Stored = len(heads)
	if pass.Repo != coverage.Repo || pass.PassAt.IsZero() || pass.Heads == nil {
		coverage.Reason = "every_pull_request_pass_missing"
		return nil
	}
	coverage.PassAt, coverage.Inventory = pass.PassAt, len(pass.Heads)
	coverage.PassID = pass.Repo + "/" + pass.PassAt.UTC().Format(time.RFC3339Nano)
	coverage.Status, coverage.Reason = censusComplete, ""
	if len(heads) == 0 && len(pass.Heads) == 0 {
		coverage.Status, coverage.Reason = censusUnknown, "empty_open_inventory"
		return nil
	}
	seen := make(map[int]bool, len(heads))
	matched := heads[:0]
	for i, head := range heads {
		want, listed := pass.Heads[head.Number]
		var reason string
		switch {
		case seen[head.Number]:
			continue
		case i+1 < len(heads) && heads[i+1].Number == head.Number:
			reason = "duplicate_stored_head"
		case !listed:
			reason = "not_in_open_inventory"
		case want != head.Head || !commitid.Valid(want):
			reason = "head_mismatch"
		}
		seen[head.Number] = true
		if reason != "" {
			r.Rows = append(r.Rows, DaemonProofRow{Repo: coverage.Repo, Number: head.Number, Head: head.Head,
				InventoryHead: want, Issue: head.GateIssue, Unread: []string{reason}})
			coverage.Status, coverage.Reason = censusIncomplete, "inventory_mismatch"
		} else {
			matched = append(matched, head)
		}
	}
	for number, head := range pass.Heads {
		if !seen[number] {
			r.Rows = append(r.Rows, DaemonProofRow{Repo: coverage.Repo, Number: number, Head: head, Unread: []string{"stored_head_missing"}})
			coverage.Status, coverage.Reason = censusIncomplete, "inventory_mismatch"
		}
	}
	return matched
}

func censusRunIdentity(run workflowstore.Step) DaemonProofRun {
	return DaemonProofRun{Task: run.Task, Place: run.Place, ID: run.ID}
}

func (r *DaemonProofRow) addClassificationLoss(selector, issue string, historical []workflowstore.StepRead) {
	if len(historical) == 0 {
		return
	}
	loss := DaemonProofLoss{Selector: selector, Reason: "legion_classification", Issue: issue, Runs: make([]DaemonProofRun, 0, len(historical))}
	for _, run := range historical {
		loss.Runs = append(loss.Runs, censusRunIdentity(run.Step))
	}
	r.Losses = append(r.Losses, loss)
}

func (g *GateReader) compareDaemonProof(ctx context.Context, c *daemonProofCandidate) bool {
	var answered []struct {
		pairs  []conflicts.ForwardMergePair
		stands bool
		err    error
	}
	carry := func(pairs []conflicts.ForwardMergePair) (bool, error) {
		if len(pairs) == 0 {
			return true, nil
		}
		for _, got := range answered {
			if slices.Equal(got.pairs, pairs) {
				return got.stands, got.err
			}
		}
		stands, err := g.acceptanceCarries(ctx, c.row.Issue, c.row.Repo, c.base, pairs)
		answered = append(answered, struct {
			pairs  []conflicts.ForwardMergePair
			stands bool
			err    error
		}{pairs, stands, err})
		return stands, err
	}
	for _, selection := range []struct {
		name string
		runs []workflowstore.StepRead
	}{{currentGate, c.gate.Current}, {cutoverGate, c.gate.Cutover}} {
		if len(selection.runs) == 0 {
			continue
		}
		pairs, accepted := acceptancePairs(nil, selection.runs, c.row.Head)
		standing, err := false, error(nil)
		if accepted {
			standing, err = carry(pairs)
		}
		if err != nil {
			c.row.Unread = append(c.row.Unread, selection.name+"_carry_unread")
			continue
		}
		if !standing {
			continue
		}
		var missingProof []DaemonProofRun
		for _, run := range selection.runs {
			if !run.MadeByDaemon() {
				missingProof = append(missingProof, censusRunIdentity(run.Step))
			}
		}
		loses := len(missingProof) != 0
		if loses && selection.name == cutoverGate {
			fallback, err := assigneeAcceptanceStands(c, carry)
			if err != nil {
				c.row.Unread = append(c.row.Unread, selection.name+"_assignee_carry_unread")
				continue
			}
			loses = !fallback
		}
		if loses {
			c.row.Losses = append(c.row.Losses, DaemonProofLoss{Selector: selection.name, Reason: "standing_daemon_acceptance", Issue: c.row.Issue, Runs: missingProof})
		}
	}
	return len(c.row.Unread) == 0
}

// assigneeAcceptanceStands reports whether the assignee's acceptance off Legion stands at the
// candidate's head, the cutover gate's fallback when its daemon runs do not stand.
func assigneeAcceptanceStands(c *daemonProofCandidate, carry func([]conflicts.ForwardMergePair) (bool, error)) (bool, error) {
	commit, ok := workflowstore.AcceptedCommit(c.gate.Assignee)
	if !ok {
		return false, nil
	}
	if commit == c.row.Head {
		return true, nil
	}
	return carry([]conflicts.ForwardMergePair{{From: commit, To: c.row.Head}})
}
