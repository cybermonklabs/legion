package intake

import (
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
