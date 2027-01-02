package issues

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptMilestoneLinks struct {
	Issues        []string           `json:"issues"`
	IssueDetails  []MilestoneIssue   `json:"issue_details"`
	AskDetails    []MilestoneAsk     `json:"ask_details"`
	OmittedIssues int                `json:"omitted_issues"`
	WaitsFor      MilestoneWaitsRead `json:"waits_for"`
	DroppedIssues []string           `json:"dropped_issues"`
}

func projectKeptMilestoneRows(ctx context.Context, q store.Queryer, members map[string]json.RawMessage, hideRows bool) (bool, error) {
	var listed []json.RawMessage
	if err := json.Unmarshal(members["milestones"], &listed); err != nil {
		return false, err
	}
	var changedByID map[string]*json.RawMessage
	if err := json.Unmarshal(members["milestones_change"], &changedByID); err != nil {
		return false, err
	}
	records := make([]*json.RawMessage, 0, len(listed)+len(changedByID))
	for i := range listed {
		records = append(records, &listed[i])
	}
	for _, raw := range changedByID {
		if raw != nil {
			records = append(records, raw)
		}
	}
	var links []keptMilestoneLinks
	var summaries milestoneSummaries
	var err error
	if hideRows {
		links, summaries, err = readKeptMilestoneLinks(ctx, q, records)
		if err != nil {
			return false, err
		}
	}
	changed := false
	for i, raw := range records {
		if hideRows {
			projected, hidden, err := links[i].project(*raw, summaries.issues, summaries.asks)
			if err != nil {
				return false, err
			}
			*raw = projected
			changed = changed || hidden
		}
		projected, filled, err := fillKeptMilestoneStatus(*raw)
		if err != nil {
			return false, err
		}
		*raw = projected
		changed = changed || filled
	}
	if !changed {
		return false, nil
	}
	if members["milestones"], err = json.Marshal(listed); err != nil {
		return false, err
	}
	members["milestones_change"], err = json.Marshal(changedByID)
	return true, err
}

func fillKeptMilestoneStatus(raw json.RawMessage) (json.RawMessage, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, err
	}
	changed := false
	for _, name := range []string{"status", "status_note", "status_set_at", "status_set_by"} {
		if _, present := fields[name]; !present {
			fields[name] = json.RawMessage("null")
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	filled, err := contracts.EncodeInStoredOrder(raw, fields)
	return filled, true, err
}

func readKeptMilestoneLinks(ctx context.Context, q store.Queryer, records []*json.RawMessage) ([]keptMilestoneLinks, milestoneSummaries, error) {
	keys, askIDs := map[string]bool{}, map[string]bool{}
	decoded := make([]keptMilestoneLinks, len(records))
	for i, raw := range records {
		held := &decoded[i]
		if err := json.Unmarshal(*raw, held); err != nil {
			return nil, milestoneSummaries{}, err
		}
		for _, list := range [][]string{held.Issues, held.WaitsFor.Issues, held.DroppedIssues} {
			for _, key := range list {
				keys[key] = true
			}
		}
		for _, detail := range held.IssueDetails {
			keys[detail.Key] = true
		}
		for _, id := range held.WaitsFor.Asks {
			askIDs[id] = true
		}
	}
	issues, err := milestoneIssueSummaries(ctx, q, keys)
	if err != nil {
		return nil, milestoneSummaries{}, err
	}
	asks, err := milestoneAskSummaries(ctx, q, askIDs)
	return decoded, milestoneSummaries{issues: issues, asks: asks}, err
}

func (held keptMilestoneLinks) project(raw json.RawMessage, summaries map[string]MilestoneIssue, asks map[string]MilestoneAsk) (json.RawMessage, bool, error) {
	issues := visibleMilestoneIssues(held.Issues, summaries)
	waits := visibleMilestoneIssues(held.WaitsFor.Issues, summaries)
	dropped := visibleMilestoneIssues(held.DroppedIssues, summaries)
	details := slices.DeleteFunc(held.IssueDetails, func(detail MilestoneIssue) bool {
		_, visible := summaries[detail.Key]
		return !visible
	})
	visibleAsks, _ := visibleMilestoneAsks(held.WaitsFor.Asks, asks)
	askDetails := make([]MilestoneAsk, 0, len(held.AskDetails))
	recipientHidden := false
	for _, detail := range held.AskDetails {
		current, visible := asks[detail.ID]
		if !visible {
			continue
		}
		if detail.Recipient != nil && !core.StringPointersEqual(detail.Recipient, current.Recipient) {
			detail.Recipient = nil
			recipientHidden = true
		}
		askDetails = append(askDetails, detail)
	}
	omittedAsks := len(held.WaitsFor.Asks) - len(visibleAsks)
	omitted := len(held.Issues) - len(issues)
	omittedWaits := len(held.WaitsFor.Issues) - len(waits)
	if omitted == 0 && omittedWaits == 0 && omittedAsks == 0 && !recipientHidden &&
		len(dropped) == len(held.DroppedIssues) && len(details) == len(held.IssueDetails) && len(askDetails) == len(held.AskDetails) {
		return raw, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, err
	}
	held.WaitsFor.Issues = waits
	held.WaitsFor.OmittedIssues += omittedWaits
	held.WaitsFor.Asks = visibleAsks
	held.WaitsFor.OmittedAsks += omittedAsks
	changed := map[string]any{
		"issues": issues, "omitted_issues": held.OmittedIssues + omitted,
		"issue_details": details, "ask_details": askDetails, "waits_for": held.WaitsFor,
	}
	if len(dropped) == 0 {
		delete(fields, "dropped_issues")
	} else {
		changed["dropped_issues"] = dropped
	}
	for name, value := range changed {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, false, err
		}
		fields[name] = encoded
	}
	projected, err := contracts.EncodeInStoredOrder(raw, fields)
	return projected, true, err
}
