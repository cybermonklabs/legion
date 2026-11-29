package bus

import "testing"

// WithRequestFlushSettled sets the mark a client's Requests start once a flush they settled
// returned before their timeout fired (window.request, requestFlushSettled). The row reads the
// mark the constructor left on the client: a client built without the option, or with nil, holds
// none, as a zero-value client does, so a Request settles its flush and starts nothing, as at main;
// one built with a mark holds that mark, read here by calling it. What the mark does in a Request,
// and that it never fires, delays or replaces the Request's timeout, which stays on the
// acknowledgement clock, TestAnUnansweredRequestSaysWhetherItsPublishWasConfirmed reads.
func TestWithRequestFlushSettledSetsAClientsFlushMark(t *testing.T) {
	t.Parallel()
	var marked []string
	mark := func(subject string) { marked = append(marked, subject) }
	for _, row := range []struct {
		name    string
		options []ConnectOption
		set     bool
	}{
		{name: "without the option"},
		{name: "with nil", options: []ConnectOption{WithRequestFlushSettled(nil)}},
		{name: "with a mark", options: []ConnectOption{WithRequestFlushSettled(mark)}, set: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			client := sharedServerClient(t, row.options...)
			got := client.requestFlushSettled
			if !row.set {
				if got != nil {
					t.Fatal("the client holds a flush mark, want none")
				}
				return
			}
			if got == nil {
				t.Fatal("the client holds no flush mark, want the one it was built with")
			}
			got("notifications.role.request-mark")
			if len(marked) != 1 || marked[0] != "notifications.role.request-mark" {
				t.Fatalf("the client's flush mark recorded %q, want the one subject it was called with", marked)
			}
		})
	}
	if (&Client{}).requestFlushSettled != nil {
		t.Fatal("a zero-value client holds a flush mark, want none")
	}
}
