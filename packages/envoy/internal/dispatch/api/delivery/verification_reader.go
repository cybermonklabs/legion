package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// VerificationReader reads the records verification.Decide decides from. It reads the checks with
// the merge gate's own rules at the head, with no carry of a manual check's pass, reads the task
// workflow as the merge gate reads it, and makes no conflict worker read and no write.
type VerificationReader struct {
	gate       *GateReader
	credential []byte
}

// NewVerificationReader reads through deps.
func NewVerificationReader(deps core.Deps) *VerificationReader {
	return &VerificationReader{gate: NewGateReader(deps, nil)}
}

// NewVerificationReaderForCaller limits recording provenance to results the caller can read.
func NewVerificationReaderForCaller(deps core.Deps, credential []byte) *VerificationReader {
	reader := NewVerificationReader(deps)
	reader.credential = credential
	return reader
}

// DesignGateOpen applies the merge bot's design gate rule (mergebot.DesignGateOpen) to the stored
// publication.
func (v *VerificationReader) DesignGateOpen(ctx context.Context, issueKey string) (bool, error) {
	open, published, openPresent, err := mergebotstore.New(v.gate.S.Deps.Store.Pool).DesignGate(ctx, issueKey)
	if err != nil {
		return false, err
	}
	return mergebot.DesignGateOpen(open, published, openPresent), nil
}

// Checks answers the issue's before-merge checks that apply to pr, each passing where the merge
// gate's rules read a standing pass at pr.Head. The stored head row, open or merged, places pr,
// with no merge bot claim filter: the issue that the row or a link names owns pr here. CI is read
// at pr.Head alone, so no order of the issue's merges holds it. A failed read of a check's
// evidence, which leaves the gate's results unread, answers an error.
func (v *VerificationReader) Checks(ctx context.Context, issueKey string, pr verification.PR) ([]verification.Check, error) {
	body, gate, err := v.gate.verificationChecksAt(ctx, issueKey, pr.Head, pr.Repo, pr.Number)
	if err != nil {
		return nil, err
	}
	row, err := v.gate.storedGateHead(ctx, issueKey, pr.Repo, pr.Number, nil)
	if err != nil {
		return nil, err
	}
	head := headChecksAt(row, pr.Head, true, body.Checks)
	results, unread := gateResultsOf(body.Checks, head.applicable, head.known, gate.CiOKAbsent, pr.Repo)
	if len(unread) > 0 {
		return nil, fmt.Errorf("read check %s of %s at %s: %s", unread[0].Check, issueKey, pr.Head, unread[0].Cause())
	}
	checks := []verification.Check{}
	for _, block := range body.Checks {
		if block.When != docs.CheckWhenBeforeMerge || !slices.Contains(head.applicable, block.BlockID) {
			continue
		}
		check := verification.Check{ID: block.BlockID, Pass: !slices.Contains(results.Failing, block.BlockID),
			State: string(block.PassStands.Answer), Reason: string(block.PassStands.Reason)}
		if !head.known {
			check.Reason = "the stored head is " + orNoHead(head.row.HeadSHA)
		}
		if check.Pass {
			check.Results = standingResults(block)
		}
		checks = append(checks, check)
	}
	if v.credential != nil {
		if err := v.hideResultSources(ctx, checks); err != nil {
			return nil, err
		}
	}
	return checks, nil
}

var visibleVerificationResults = `
	with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$1") + ` as arg)
	select array(
		select result.id::text
		from check_results result cross join current_viewer
		where result.id = any(array(select id::uuid from unnest($2::text[]) as source(id) where pg_input_is_valid(id, 'uuid')))
			and ` + access.ResultClause("result", "current_viewer.arg") + `
	)`

func (v *VerificationReader) hideResultSources(ctx context.Context, checks []verification.Check) error {
	var ids []string
	for _, check := range checks {
		for _, result := range check.Results {
			if !strings.HasPrefix(result.ID, core.CiResultIDPrefix) {
				ids = append(ids, result.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var seen []string
	if err := v.gate.S.Deps.Store.Pool.QueryRow(ctx, visibleVerificationResults, v.credential, ids).Scan(&seen); err != nil {
		return fmt.Errorf("read check result visibility: %w", err)
	}
	visible := make(map[string]bool, len(seen))
	for _, id := range seen {
		visible[id] = true
	}
	for _, check := range checks {
		for index, result := range check.Results {
			if !visible[result.ID] && !strings.HasPrefix(result.ID, core.CiResultIDPrefix) {
				check.Results[index].Source = ""
				check.Results[index].ID = ""
			}
		}
	}
	return nil
}

func orNoHead(sha string) string {
	if sha == "" {
		return "not known"
	}
	return sha
}

func standingResults(block displaymodel.CheckBlock) []verification.CheckResult {
	var standing []verification.CheckResult
	for _, id := range block.PassStands.Results {
		index := slices.IndexFunc(block.Results, func(result displaymodel.CheckResult) bool { return result.ID == id })
		if index < 0 {
			continue
		}
		result := block.Results[index]
		item := verification.CheckResult{ID: result.ID, Commit: result.CommitSHA, Detail: string(result.Verdict)}
		switch {
		case strings.HasPrefix(result.ID, core.CiResultIDPrefix):
			item.Source = ciResultSource(block, result)
			if block.CI != nil && block.CI.Result == result.ID && block.CI.URL != "" {
				item.Detail += " " + block.CI.URL
			}
		case result.Session != "":
			item.Source = "session " + result.Session + " (" + result.Role + ")"
		default:
			item.Source = result.Actor.Kind + " " + result.Actor.ID
		}
		if result.CarriedFrom != nil {
			item.CarriedFrom = *result.CarriedFrom
		}
		standing = append(standing, item)
	}
	return standing
}

func ciResultSource(block displaymodel.CheckBlock, result displaymodel.CheckResult) string {
	source := "ci job " + block.CICheck + ": run " + result.Run + " (" + result.ID + ")"
	if result.CommitRepo != nil {
		source += " in " + *result.CommitRepo
	}
	if !strings.Contains(result.ID, "+") && result.Actor.ID != "" {
		source += ", App " + result.Actor.ID
	}
	return source
}

// LegionPR reports whether pr is a Legion pull request, given steps, the issue's step records
// (workflowstore.LegionPRAmong).
func (v *VerificationReader) LegionPR(ctx context.Context, issueKey string, pr verification.PR, steps []workflowstore.StepRead) (bool, error) {
	return workflowstore.LegionPRAmong(ctx, v.gate.S.Deps.Store.Pool, steps, issueKey, pr.Repo, pr.Number, pr.HeadRef)
}

// Steps answers the issue's step records.
func (v *VerificationReader) Steps(ctx context.Context, issueKey string) ([]workflowstore.StepRead, error) {
	return workflowstore.IssueSteps(ctx, v.gate.S.Deps.Store.Pool, issueKey)
}

// Attestations answers the issue's attestation records.
func (v *VerificationReader) Attestations(ctx context.Context, issueKey string) ([]workflowstore.Attestation, error) {
	return workflowstore.IssueAttestations(ctx, v.gate.S.Deps.Store.Pool, issueKey)
}

// TaskWorkflow answers the issue's task workflow from the snapshot the merge gate reads
// (readIssueWorkflow).
func (v *VerificationReader) TaskWorkflow(ctx context.Context, issueKey string) (*workflowstore.TaskWorkflow, error) {
	snapshot, err := (&Server{Server: v.gate.S}).ReadIssueWorkflow(ctx, issueKey)
	return snapshot.TaskWorkflow, err
}
