//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ReplaceFirstParagraph(from, to string) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		if len(tree.Children) == 0 || len(tree.Children[0].Children) != 1 || tree.Children[0].Children[0].Text != from {
			return fmt.Errorf("the first paragraph is not the one text run %q", from)
		}
		tree.Children[0].Children[0].Text = to
		return nil
	}
}

func DescribeApproval(read approvalRead) string {
	approval := read.Approval
	if approval == nil {
		return "no approval"
	}
	described := fmt.Sprintf("%s, latest version %d", approval.State, approval.LatestVersion)
	if approval.WaitingOn != "" {
		described += ", waiting on " + approval.WaitingOn
	}
	if approval.Version != nil {
		described += fmt.Sprintf(", reviewed version %d", *approval.Version)
	}
	if approval.By != nil {
		described += " by " + approval.By.ID
	}
	if approval.Reason != nil {
		described += fmt.Sprintf(", reason %q", *approval.Reason)
	}
	if approval.CarriesVersion != nil {
		described += fmt.Sprintf(", carrying version %d", *approval.CarriesVersion)
	}
	return described
}

type LoggedEvent struct {
	Kind     string
	Actor    model.Actor
	Notify   bool
	Id       string
	Quiet    bool
	EditedBy model.Actor
}

func IssueEventsAfter(t *testing.T, database *store.Store, issue string, seq int) []LoggedEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, actor, notify, coalesce(payload->>'id', ''), coalesce((payload->>'quiet')::boolean, false), payload->'edited_by'
		from events where issue_key = $1 and seq > $2 order by seq
	`, issue, seq)
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer rows.Close()
	var logged []LoggedEvent
	for rows.Next() {
		var event LoggedEvent
		var actor, editedBy []byte
		if err := rows.Scan(&event.Kind, &actor, &event.Notify, &event.Id, &event.Quiet, &editedBy); err != nil {
			t.Fatalf("read an event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode an event's actor: %v", err)
		}
		if editedBy != nil {
			if err := json.Unmarshal(editedBy, &event.EditedBy); err != nil {
				t.Fatalf("decode an ask.edited event's edited_by: %v", err)
			}
		}
		logged = append(logged, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	return logged
}

func EventKinds(logged []LoggedEvent) []string {
	kinds := make([]string, len(logged))
	for index, event := range logged {
		kinds[index] = event.Kind
	}
	return kinds
}
