package subjects

import (
	"strings"
	"testing"
)

func TestADeliverySubjectNamesItsRepositoryAndEvent(t *testing.T) {
	t.Parallel()
	if got, want := Delivery("cybermonklabs", "legion", "pull_request"), "github.delivery.cybermonklabs.legion.pull_request"; got != want {
		t.Fatalf("Delivery = %q, want %q", got, want)
	}
	if got, want := Delivery("", "", "installation"), "github.delivery._._.installation"; got != want {
		t.Fatalf("Delivery with no repository = %q, want %q", got, want)
	}
	if got, want := Change("pullrequest", "acme", "my.repo"), "github.change.pullrequest.acme.my_repo"; got != want {
		t.Fatalf("Change = %q, want %q", got, want)
	}
}

func TestSegmentKeepsSubjectsOneTokenEach(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"a.b", "a*b", "a>b", "a b", "a\tb", "a\nb", "", "...", "*", ">"} {
		segment := Segment(value)
		if segment == "" || strings.ContainsAny(segment, ". \t\r\n*>") {
			t.Errorf("Segment(%q) = %q, which is not one subject token", value, segment)
		}
		for _, subject := range []string{Delivery(value, value, value), Change(value, value, value)} {
			if tokens := strings.Split(subject, "."); len(tokens) != 5 {
				t.Errorf("%q has %d tokens, want 5", subject, len(tokens))
			}
		}
	}
	if got := Segment("Acme-Widgets/x"); got != "Acme-Widgets/x" {
		t.Errorf("Segment changed a value that is already one token: %q", got)
	}
}
