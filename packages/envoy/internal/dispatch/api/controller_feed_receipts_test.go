package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWriteAudienceHidesControllerFeedFromAnAllRowsViewer(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "An issue with a controller feed copy", nil)
	ordinary := model.Event{IssueKey: &issue, Project: brokerTestProject, Type: "issue.created"}
	if err := rig.database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = 'issue.created'`, issue).Scan(&ordinary.ID); err != nil {
		t.Fatalf("read the issue creation: %v", err)
	}
	feed := appendFeedEvents(t, rig.database, model.Event{ProjectKey: new(brokerTestProject), Project: brokerTestProject}, model.ControllerFeedEventType)[0]
	viewer := *model.ServerViewer
	if !access.SeesEveryRow(viewer) {
		t.Fatal("the test viewer must be able to read every row")
	}
	const ordinaryRecipient = "ses_issue_subscriber"
	for _, row := range []struct {
		name    string
		partial bool
	}{
		{name: "resolved selection"},
		{name: "feed omitted from partial selection", partial: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.served.deps.ResolveWriteDestinations = func(context.Context, []int64) ([]model.WriteEventDestinations, error) {
				selected := []model.WriteEventDestinations{
					{Event: ordinary, Items: []model.WriteRecipient{writeAudienceSession(ordinaryRecipient)}},
				}
				if row.partial {
					return selected, errors.New("recipient resolution incomplete")
				}
				return append(selected, model.WriteEventDestinations{
					Event: feed,
					Items: []model.WriteRecipient{{Kind: "role", ID: "project-controller", State: "routed"}},
				}), nil
			}
			answer := rig.served.writeRecipientAudience(t.Context(), []int64{ordinary.ID, feed.ID}, func() (model.Viewer, error) {
				return viewer, nil
			})
			if !slices.Equal(answer.EventIDs, []int64{ordinary.ID}) {
				t.Errorf("event IDs %v, want issue event %d present and controller feed %d absent", answer.EventIDs, ordinary.ID, feed.ID)
			}
			if len(answer.Items) != 1 || !audienceNamesRecipient(answer, "session", ordinaryRecipient) {
				t.Errorf("recipients %v, want only %s", answer.Items, ordinaryRecipient)
			}
			if want := !row.partial; answer.Known != want {
				t.Errorf("write audience known = %v, want %v", answer.Known, want)
			}
		})
	}
}
