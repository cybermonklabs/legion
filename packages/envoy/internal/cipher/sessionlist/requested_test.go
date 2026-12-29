package sessionlist

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRequestedListSurvivesEffectiveLossAndReturn(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	full := List{Access: "person", Projects: []string{"P", "Q"}, Identity: held.Identity, Member: rights.MemberFull}
	narrowed := List{Access: full.Access, Projects: []string{"Q"}, Identity: full.Identity, Omitted: []string{"P"}, Member: rights.MemberLimited}
	var ids []string
	var reservation time.Time
	for _, row := range []struct {
		name  string
		list  List
		lasts time.Duration
	}{
		{"initial", full, 10 * time.Minute},
		{"loss", narrowed, 3 * time.Minute},
		{"return", full, time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := stored(t, s)
			if differs, err := s.Differs(t.Context(), session, row.list); err != nil || differs != nil {
				t.Fatalf("the same requested P+Q differs in %q: %v", differs, err)
			}
			if after := stored(t, s); after != before {
				t.Fatal("a token request changed held authority")
			}
			id := hold(t, s, row.list, row.lasts)
			if slices.Contains(ids, id) {
				t.Fatalf("effective %s reused the earlier list id %q", row.name, id)
			}
			ids = append(ids, id)
			var oldRows int
			if err := s.Pool.QueryRow(t.Context(), `select count(*) from session_lists where session = $1 and id = any($2)`, session, ids[:len(ids)-1]).Scan(&oldRows); err != nil {
				t.Fatal(err)
			}
			if oldRows != 0 {
				t.Fatalf("older ids still resolve to %d current rows", oldRows)
			}
			var ends time.Time
			var retained []string
			if err := s.Pool.QueryRow(t.Context(), `select projects, ends_at from session_lists where session = $1`, session).Scan(&retained, &ends); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(retained, row.list.Projects) {
				t.Fatalf("retained projects %q, want %q; omissions grant nothing", retained, row.list.Projects)
			}
			if !reservation.IsZero() && ends.Before(reservation) {
				t.Fatalf("effective %s shortened the reservation from %s to %s", row.name, reservation, ends)
			}
			reservation = ends
			if again := hold(t, s, row.list, time.Nanosecond); again != id {
				t.Fatalf("unchanged effective authority got id %q, want %q", again, id)
			}
		})
	}
	if len(ids) != 3 {
		t.Fatalf("the loss and return produced %d ids, want three", len(ids))
	}
	pass(t, s, 6*time.Minute)
	other := List{Access: full.Access, Projects: []string{"Q"}, Identity: full.Identity, Member: rights.MemberFull}
	refused(t, s, other, DiffersInProjects)
	pass(t, s, 7*time.Minute)
	if id := hold(t, s, other, time.Minute); slices.Contains(ids, id) {
		t.Fatalf("a different request after expiry reused the earlier id %q", id)
	}
}

func TestTwoFirstRequestedListsSelectOnlyOne(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	table := lock(t, s, `lock table session_lists in share mode`)
	one := List{Access: "person", Projects: []string{"Q"}, Omitted: []string{"P"}, Identity: held.Identity}
	other := List{Access: one.Access, Projects: one.Projects, Omitted: []string{"R"}, Identity: one.Identity}
	logins := []<-chan answer{start(t, s, one), start(t, s, other)}
	storetest.AwaitLockWaiters(t, s.Pool, table, 2)
	if err := table.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var admitted, refused int
	for _, login := range logins {
		got := testwait.Receive(t, "a first requested list", login)
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.id != "" {
			admitted++
		} else if slices.Equal(got.differs, []string{DiffersInProjects}) {
			refused++
		}
	}
	if admitted != 1 || refused != 1 {
		t.Fatalf("two different requests with the same retained Q admitted %d and refused %d, want one each", admitted, refused)
	}
}
