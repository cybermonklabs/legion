package sessionlist

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestOldWriterCannotLeaveAnEffectiveRequestedList(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		name := "shorter-renewal-keeps-id-and-greatest-end"
		if expired {
			name = "same-effective-authority-after-expiry"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			narrowed := List{Access: "person", Projects: []string{"Q"}, Identity: held.Identity, Omitted: []string{"P"}, Member: rights.MemberLimited}
			id := hold(t, s, narrowed, 10*time.Minute)
			if expired {
				pass(t, s, time.Hour)
			}
			var before, after time.Time
			if err := s.Pool.QueryRow(t.Context(), `select ends_at from session_lists where session = $1`, session).Scan(&before); err != nil {
				t.Fatal(err)
			}
			var renewed string
			if err := s.Pool.QueryRow(t.Context(), holdBeforeTheStamp, session, logindb.NewID(), narrowed.Access, narrowed.projects(), narrowed.Identity, time.Minute+reserve).Scan(&renewed); err != nil {
				t.Fatal(err)
			}
			if renewed != id {
				t.Fatalf("the older writer replaced id %q with %q for unchanged effective authority", id, renewed)
			}
			if err := s.Pool.QueryRow(t.Context(), `select ends_at from session_lists where session = $1`, session).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if !expired && !after.Equal(before) {
				t.Fatalf("the shorter older renewal changed the greatest end from %s to %s", before, after)
			}
			beforeComparison := stored(t, s)
			if differs, err := s.Differs(t.Context(), session, narrowed); err != nil || !slices.Equal(differs, []string{DiffersInProjects}) {
				t.Fatalf("after the older writer, requested P+Q differs in %q: %v; want projects from actual Q authority", differs, err)
			}
			if stored(t, s) != beforeComparison {
				t.Fatal("reading stale metadata rewrote authority")
			}
			current := List{Access: narrowed.Access, Projects: narrowed.Projects, Identity: narrowed.Identity}
			if differs, err := s.Differs(t.Context(), session, current); err != nil || differs != nil {
				t.Fatalf("actual requested Q differs in %q: %v", differs, err)
			}
			if currentID := hold(t, s, current, time.Nanosecond); currentID != id {
				t.Fatalf("unknown membership from the older writer was retained as known: id %q became %q", id, currentID)
			}
			current.Member = rights.MemberLimited
			if knownID := hold(t, s, current, time.Nanosecond); knownID == id {
				t.Fatalf("unknown to known membership reused list id %q", knownID)
			}
		})
	}
}
