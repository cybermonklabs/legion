package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestOnlyANotStoredEventThatIsTheSoleFailureDropsItsNotification(t *testing.T) {
	t.Parallel()
	hint := IssueHint{Issue: "LEGION-7", Event: 7001, Revision: 50}
	own := eventNotStored(hint)
	for _, tc := range []struct {
		name string
		err  error
		drop bool
	}{
		{"no error", nil, false},
		{"the event alone", own, true},
		{"the event wrapped", fmt.Errorf("apply the review fact: %w", own), true},
		{"the event joined with no other failure", errors.Join(own, nil), true},
		{"the event joined with a failed close", errors.Join(own, errors.New("apply the committed close")), false},
		{"a failed close joined with the event", errors.Join(errors.New("apply the committed close"), fmt.Errorf("read: %w", own)), false},
		{"another event of the issue", eventNotStored(IssueHint{Issue: hint.Issue, Event: 7002, Revision: 50}), false},
		{"the event's id under another issue", eventNotStored(IssueHint{Issue: "LEGION-8", Event: hint.Event, Revision: 50}), false},
		{"another failure", errors.New("Dispatch answered 503"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, drop := eventNotStoredAlone(tc.err, hint)
			if drop != tc.drop || drop && got != own {
				t.Fatalf("eventNotStoredAlone(%v) = %v, %t; want the drop %t", tc.err, got, drop, tc.drop)
			}
		})
	}
}

func TestAnIDDispatchStoresAtAnotherRevisionOrOfAnotherTypeIsNotStoredForItsNotification(t *testing.T) {
	t.Parallel()
	hint := IssueHint{Issue: "LEGION-7", Event: 7001, Revision: 50, Kind: "artifact.approved"}
	answering := func(issue string, id, seq int64, kind string) taskIssueEventReader {
		return func(_ context.Context, key string, event int64) (json.RawMessage, bool, error) {
			if key != hint.Issue || event != hint.Event {
				t.Errorf("the reader was asked for event %d of %s, want %d of %s", event, key, hint.Event, hint.Issue)
			}
			return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":%q,"payload":{}}`, id, issue, seq, kind)), true, nil
		}
	}
	for _, tc := range []struct {
		name   string
		read   taskIssueEventReader
		answer string
		stored bool
	}{
		{name: "the event as notified", read: answering(hint.Issue, hint.Event, 50, hint.Kind), stored: true},
		{name: "the id at an earlier revision", read: answering(hint.Issue, hint.Event, 49, hint.Kind), answer: "artifact.approved at revision 49"},
		{name: "the id at a later revision", read: answering(hint.Issue, hint.Event, 51, hint.Kind), answer: "artifact.approved at revision 51"},
		{name: "the id of another type", read: answering(hint.Issue, hint.Event, 50, "issue.updated"), answer: "issue.updated at revision 50"},
		{name: "an answer naming another issue", read: answering("LEGION-8", hint.Event, 50, hint.Kind)},
		{name: "an answer naming another id", read: answering(hint.Issue, 7002, 50, hint.Kind)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ReadTaskNotifiedEvent(t.Context(), tc.read, hint)
			notStored, drop := eventNotStoredAlone(err, hint)
			switch {
			case tc.stored:
				if err != nil {
					t.Fatalf("the read of the stored event = %v, want nil", err)
				}
			case tc.answer == "":
				if err == nil || drop {
					t.Fatalf("the read = %v (a drop %t), want an error that keeps the notification: Dispatch answered for another event", err, drop)
				}
			case !drop || notStored.Answer != tc.answer:
				t.Fatalf("the read = %v (a drop %t), want the event not stored, Dispatch answering %q", err, drop, tc.answer)
			default:
				var fact *EventNotStoredError
				if _, err := ReadTaskIssueFact(t.Context(), tc.read, hint); !errors.As(err, &fact) || *fact != *notStored {
					t.Fatalf("the review fact read = %v, want %v", err, notStored)
				}
			}
		})
	}
}

func TestARemovalRequestDispatchPublishedAsRemovedIsStoredForItsNotification(t *testing.T) {
	t.Parallel()
	hint := IssueHint{Issue: "LEGION-7", Event: 7001, Revision: 50, Kind: "subscription.removed"}
	for _, tc := range []struct {
		name    string
		pending bool
		stored  bool
	}{
		{name: "a request that no longer waits, which the outbox publishes as subscription.removed", stored: true},
		{name: "a request that still waits, which the outbox publishes as itself", pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, _ string, _ int64) (json.RawMessage, bool, error) {
				return json.RawMessage(fmt.Sprintf(`{"id":7001,"issue_key":"LEGION-7","seq":50,"type":"subscription.remove_requested","payload":{"pending":%t}}`, tc.pending)), true, nil
			}
			err := ReadTaskNotifiedEvent(t.Context(), read, hint)
			if _, drop := eventNotStoredAlone(err, hint); tc.stored && err != nil || !tc.stored && !drop {
				t.Fatalf("the read of a subscription.removed notification = %v (a drop %t), want stored %t", err, drop, tc.stored)
			}
		})
	}
}
