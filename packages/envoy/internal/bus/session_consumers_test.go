package bus

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

func TestSessionConsumerName(t *testing.T) {
	t.Parallel()
	if name, ok := SessionConsumerName("ses_abc-123"); !ok || name != "s-ses_abc-123" {
		t.Fatalf(`SessionConsumerName("ses_abc-123") = %q, %t, want "s-ses_abc-123", true`, name, ok)
	}
	for _, id := range []string{"", "a.b", "a*", "a>", "a b", "a\tb", "a\nb", "a/b", `a\b`} {
		if name, ok := SessionConsumerName(id); ok {
			t.Errorf("SessionConsumerName(%q) = %q, true; want no consumer", id, name)
		}
	}
}

func TestDeliverSubjectIsNotStored(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{DeliverSubject("ses_abc"), RelayReplyPrefix + "n1.t1"} {
		if StreamCaptures(subject) {
			t.Fatalf("the stream captures %s", subject)
		}
	}
}

func publishStored(t *testing.T, owner *Client, subject, body string) uint64 {
	t.Helper()
	ack, err := owner.JS().Publish(subject, []byte(body))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

// If this test fails because it is brittle, delete it.
func TestEachCheckOfAConsumerListReadRefusesAReadOnItsOwn(t *testing.T) {
	t.Parallel()
	page := func(total int, names ...string) consumerListPage {
		p := consumerListPage{Total: total}
		for _, name := range names {
			p.Consumers = append(p.Consumers, &jetstream.ConsumerInfo{Name: name})
		}
		return p
	}
	for _, tc := range []struct {
		name    string
		pages   map[int]consumerListPage
		offsets []int
		listed  []string
		change  string
	}{
		{name: "adds_up", pages: map[int]consumerListPage{0: page(5, "a", "b", "c"), 2: page(5, "c", "d", "e")},
			offsets: []int{0, 2}, listed: []string{"a", "b", "c", "d", "e"}},
		{name: "shares_none", pages: map[int]consumerListPage{0: page(7, "a", "b", "c"), 2: page(7, "e", "f", "g"), 4: page(7, "f", "g", "h")},
			offsets: []int{0, 2}, change: "the page at offset 2 shared 0 names with the page before it, not one"},
		{name: "shares_two", pages: map[int]consumerListPage{0: page(5, "a", "b", "c"), 2: page(5, "b", "c", "d")},
			offsets: []int{0, 2}, change: "the page at offset 2 shared 2 names with the page before it, not one"},
		{name: "names_again_a_page_two_back", pages: map[int]consumerListPage{0: page(7, "a", "b", "c"), 2: page(7, "c", "d", "e"), 4: page(7, "a", "e", "f")},
			offsets: []int{0, 2, 4}, change: "its pages named 6 distinct consumers, of a total of 7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked []int
			listed, change, err := readConsumerList(t.Context(), func(_ context.Context, offset int) (consumerListPage, error) {
				asked = append(asked, offset)
				p, ok := tc.pages[offset]
				if !ok {
					return consumerListPage{}, fmt.Errorf("no page at offset %d", offset)
				}
				return p, nil
			})
			if err != nil {
				t.Fatalf("read the list: %v; it asked for the pages at offsets %v", err, asked)
			}
			if !slices.Equal(asked, tc.offsets) {
				t.Errorf("the read asked for the pages at offsets %v, want %v", asked, tc.offsets)
			}
			if change != tc.change {
				t.Errorf("the read's reason to refuse it = %q, want %q", change, tc.change)
			}
			var names []string
			for _, info := range listed {
				names = append(names, info.Name)
			}
			if !slices.Equal(names, tc.listed) {
				t.Errorf("the read answered %v, want %v", names, tc.listed)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheResumeLaneIsTheListenersOwn(t *testing.T) {
	t.Parallel()
	if subject := SessionResumeSubject("ses_abc"); subject != "notifications.envoy.resume.ses_abc" {
		t.Fatalf("SessionResumeSubject = %q", subject)
	}
	for _, topic := range []string{
		SessionResumeSubject("ses_a"),
		SessionResumeSubject("ses_b"),
		SessionResumeSubjectPrefix + "*",
		SessionResumeSubjectPrefix + ">",
	} {
		if !ReachesPrivateStreamSubject("ses_a", topic, nil) {
			t.Errorf("ReachesPrivateStreamSubject(%q, %q) = false, want true", "ses_a", topic)
		}
	}
	lane := SessionResumeSubjectPrefix + ">"
	if slices.Contains(StreamSubjects(), lane) {
		t.Errorf("StreamSubjects() = %q, want no %s among them: no session consumer's filter takes the lane", StreamSubjects(), lane)
	}
	if !slices.Contains(StreamCarriedSubjects(), lane) {
		t.Errorf("StreamCarriedSubjects() = %q, want %s among them", StreamCarriedSubjects(), lane)
	}
	if got := consumerFilterSubjects(StreamCarriedSubjects()); slices.Contains(got, lane) {
		t.Errorf("a consumer's filters over the stream's own subjects = %q, want no %s among them", got, lane)
	}
	if !StreamCaptures(SessionResumeSubject("ses_abc")) {
		t.Errorf("the stream does not capture %s, so no resume floor would survive a delete", SessionResumeSubject("ses_abc"))
	}
}
