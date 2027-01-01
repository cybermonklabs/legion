package groups_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	team     = "team@example.com"
	platform = "platform@example.com"
	ada      = "ada@example.com"
	bob      = "bob@example.com"
)

// lines is a log a Directory writes to, read while it writes.
type lines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// setClock is a Directory's Now, moved by the test.
type setClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *setClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *setClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

// storedDirectory is a Directory over st, loaded, on c, logging to the answered lines.
func storedDirectory(t *testing.T, st *store.Store, c *setClock) (*groups.Directory, *lines) {
	t.Helper()
	logged := &lines{}
	d := &groups.Directory{Pool: st.Pool, Now: c.Now, Log: slog.New(slog.NewTextHandler(logged, nil))}
	if err := d.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return d, logged
}

// head is the stored revision and as_of.
func head(t *testing.T, st *store.Store) (int64, *time.Time) {
	t.Helper()
	var revision int64
	var asOf *time.Time
	if err := st.Pool.QueryRow(t.Context(), `select revision, as_of from group_members_head`).Scan(&revision, &asOf); err != nil {
		t.Fatalf("read the head: %v", err)
	}
	return revision, asOf
}

func membership(d *groups.Directory, group, login string) [2]bool {
	listed, fresh := d.Membership(group, login)
	return [2]bool{listed, fresh}
}

// TestASetIsTheWholeSet: a write is every group's members; a group the next write leaves out is
// one the broker was not told, which lists nobody and is not fresh, while a group told with no
// member is fresh and lists nobody.
func TestASetIsTheWholeSet(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	c := &setClock{now: read.Add(time.Second)}
	d, _ := storedDirectory(t, st, c)
	if got := membership(d, team, ada); got != [2]bool{false, false} {
		t.Fatalf("before any write Membership(team, ada) = %v, want neither listed nor fresh", got)
	}
	replaced, err := d.Replace(t.Context(), read, map[string][]string{team: {ada, "Bob@Example.com"}, platform: {bob}}, "group-sync")
	if err != nil || replaced != (groups.Replaced{Revision: 1, Changed: true}) {
		t.Fatalf("Replace = %+v, %v; want revision 1, changed", replaced, err)
	}
	for _, row := range []struct {
		group, login string
		want         [2]bool
	}{{team, ada, [2]bool{true, true}}, {team, bob, [2]bool{true, true}}, {platform, ada, [2]bool{false, true}}, {platform, bob, [2]bool{true, true}}} {
		if got := membership(d, row.group, row.login); got != row.want {
			t.Errorf("after the first write Membership(%s, %s) = %v, want %v", row.group, row.login, got, row.want)
		}
	}
	if got := d.GroupsOf(bob); !slices.Equal(got, []string{platform, team}) {
		t.Errorf("GroupsOf(bob) = %v, want both groups", got)
	}

	replaced, err = d.Replace(t.Context(), read.Add(time.Second), map[string][]string{team: {}}, "group-sync")
	if err != nil || replaced != (groups.Replaced{Revision: 2, Changed: true}) {
		t.Fatalf("the second Replace = %+v, %v; want revision 2, changed", replaced, err)
	}
	if got := membership(d, team, ada); got != [2]bool{false, true} {
		t.Errorf("Membership(team, ada) with team told with no member = %v, want not listed, fresh", got)
	}
	if got := membership(d, platform, bob); got != [2]bool{false, false} {
		t.Errorf("Membership(platform, bob) with platform left out = %v, want neither listed nor fresh", got)
	}
	reread, _ := storedDirectory(t, st, c)
	if got := membership(reread, platform, bob); got != [2]bool{false, false} {
		t.Errorf("a Directory loaded after the second write answers Membership(platform, bob) = %v, want the group gone", got)
	}
}

// TestAnOlderOrEqualSetChangesNothing: a set read no later than the held one is refused, writes
// nothing and moves no revision, and its refusal is logged with its age.
func TestAnOlderOrEqualSetChangesNothing(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	c := &setClock{now: read.Add(time.Minute)}
	d, logged := storedDirectory(t, st, c)
	if _, err := d.Replace(t.Context(), read, map[string][]string{team: {ada}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	for _, asOf := range []time.Time{read, read.Add(-time.Second)} {
		_, err := d.Replace(t.Context(), asOf, map[string][]string{team: {bob}}, "group-sync")
		var outdated groups.OutdatedError
		if !errors.Is(err, groups.ErrOutdated) || !errors.As(err, &outdated) || !outdated.Held.Equal(read) {
			t.Fatalf("Replace(read at %s, the held set read at %s) = %v; want ErrOutdated naming the held as_of", asOf, read, err)
		}
	}
	if revision, asOf := head(t, st); revision != 1 || asOf == nil || !asOf.Equal(read) {
		t.Fatalf("after two refused writes the head is revision %d as of %v; want revision 1 as of %s", revision, asOf, read)
	}
	if got := membership(d, team, bob); got[0] {
		t.Fatal("a refused write listed bob")
	}
	if log := logged.String(); strings.Count(log, groups.RefusedMessage) != 2 || !strings.Contains(log, "age=1m1s") {
		t.Fatalf("the refusals logged:\n%s\nwant two %q lines, the second naming its age 1m1s", log, groups.RefusedMessage)
	}
}

// TestTheSameSetReadLaterMovesOnlyItsAsOf: a set equal to the held one, read later, keeps the
// revision and makes the set fresh from its new as_of, so a fresh set's version does not move.
func TestTheSameSetReadLaterMovesOnlyItsAsOf(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	c := &setClock{now: read.Add(groups.SetStaleAfter + time.Second)}
	d, _ := storedDirectory(t, st, c)
	if _, err := d.Replace(t.Context(), read, map[string][]string{team: {ada}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	stale := "groups.1.stale." + strconv.FormatInt(read.UnixMicro(), 10)
	if got, version := membership(d, team, ada), d.Version(); got != [2]bool{true, false} || version != stale {
		t.Fatalf("a set read %s ago answers Membership(team, ada) = %v at version %q; want listed, not fresh, at %s", groups.SetStaleAfter+time.Second, got, version, stale)
	}
	if got := d.GroupsOf(ada); got != nil {
		t.Fatalf("GroupsOf(ada) of a stale set = %v, want none", got)
	}
	later := read.Add(groups.SetStaleAfter)
	replaced, err := d.Replace(t.Context(), later, map[string][]string{team: {ada}}, "group-sync")
	if err != nil || replaced != (groups.Replaced{Revision: 1, Changed: false}) {
		t.Fatalf("Replace(the same set, read later) = %+v, %v; want revision 1, unchanged", replaced, err)
	}
	if got, version := membership(d, team, ada), d.Version(); got != [2]bool{true, true} || version != "groups.1" {
		t.Fatalf("after the same set read later Membership(team, ada) = %v at version %q; want listed and fresh at groups.1", got, version)
	}
	c.set(later.Add(groups.SetStaleAfter))
	if _, fresh := d.Membership(team, ada); !fresh {
		t.Fatalf("the set is not fresh %s after its as_of, want fresh until past it", groups.SetStaleAfter)
	}
}

// TestAWriteThatFailsWritesNothing: a write is one transaction, so one that fails part way,
// here at a group the store refuses, leaves the held set, its revision and its as_of as they were.
func TestAWriteThatFailsWritesNothing(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	d, _ := storedDirectory(t, st, &setClock{now: read})
	if _, err := d.Replace(t.Context(), read, map[string][]string{team: {ada}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if _, err := d.Replace(t.Context(), read.Add(time.Second), map[string][]string{platform: {bob}, "": {bob}}, "group-sync"); err == nil {
		t.Fatal("Replace of a set naming a group with no address = nil; want the store's refusal")
	}
	if revision, asOf := head(t, st); revision != 1 || asOf == nil || !asOf.Equal(read) {
		t.Fatalf("after the failed write the head is revision %d as of %v; want revision 1 as of %s", revision, asOf, read)
	}
	reread, _ := storedDirectory(t, st, &setClock{now: read})
	if got := membership(reread, platform, bob); got[0] || got[1] {
		t.Fatalf("after the failed write Membership(platform, bob) = %v; want the group never told", got)
	}
	if got := membership(reread, team, ada); got != [2]bool{true, true} {
		t.Fatalf("after the failed write Membership(team, ada) = %v; want the held set", got)
	}
}

// TestAnotherProcessFollowsAWrite: a write on one process holds on another from its next CatchUp,
// with no notification; a process listening follows it on the notification; and one that was
// not listening when the write was made reads it when its listen connection is made.
func TestAnotherProcessFollowsAWrite(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	c := &setClock{now: read.Add(time.Second)}
	a, _ := storedDirectory(t, st, c)
	b, bLog := storedDirectory(t, st, c)
	if _, err := a.Replace(t.Context(), read, map[string][]string{team: {ada}}, "group-sync"); err != nil {
		t.Fatalf("Replace on A: %v", err)
	}
	if listed, _ := b.Membership(team, ada); listed {
		t.Fatal("B lists ada before it read the store: the control of this test cannot fail")
	}
	if err := b.CatchUp(t.Context()); err != nil {
		t.Fatalf("CatchUp on B: %v", err)
	}
	if got := membership(b, team, ada); got != [2]bool{true, true} || b.Version() != a.Version() {
		t.Fatalf("after its CatchUp B answers Membership(team, ada) = %v at %q; want listed and fresh at A's %q", got, b.Version(), a.Version())
	}

	listening, stop := context.WithCancel(t.Context())
	listened := make(chan struct{})
	go func() {
		defer close(listened)
		b.Listen(listening, st.Listener)
	}()
	defer func() { stop(); <-listened }()
	// B logs its listening line once its catch-up has read the store, so A's write after it can
	// reach B only by its notification.
	testwait.Until(t, "B's listening line", func() (string, bool) {
		logged := bLog.String()
		return logged, strings.Contains(logged, groups.ListeningMessage)
	})
	if _, err := a.Replace(t.Context(), read.Add(time.Second), map[string][]string{team: {bob}}, "group-sync"); err != nil {
		t.Fatalf("the second Replace on A: %v", err)
	}
	testwait.Until(t, "B following A's write on its notification", func() (bool, bool) {
		listed, _ := b.Membership(team, bob)
		return listed, listed
	})
	stop()
	<-listened

	late, _ := storedDirectory(t, st, c)
	if _, err := a.Replace(t.Context(), read.Add(2*time.Second), map[string][]string{team: {ada, bob}}, "group-sync"); err != nil {
		t.Fatalf("the third Replace on A: %v", err)
	}
	if listed, _ := late.Membership(team, ada); listed {
		t.Fatal("a process loaded before the third write lists ada already: the control cannot fail")
	}
	again, stopAgain := context.WithCancel(t.Context())
	listenedAgain := make(chan struct{})
	go func() {
		defer close(listenedAgain)
		late.Listen(again, st.Listener)
	}()
	defer func() { stopAgain(); <-listenedAgain }()
	testwait.Until(t, "a process that missed the write reading it at its listen connection", func() (bool, bool) {
		listed, _ := late.Membership(team, ada)
		return listed, listed
	})
}

func ageSample(t *testing.T, r *metrics.Registry) float64 {
	t.Helper()
	text := string(r.Text(groups.AgeMetric))
	_, sample, found := strings.Cut(text, "\n"+groups.AgeMetric+" ")
	if !found {
		t.Fatalf("the scrape holds no %s sample:\n%s", groups.AgeMetric, text)
	}
	sample, _, _ = strings.Cut(sample, "\n")
	age, err := strconv.ParseFloat(sample, 64)
	if err != nil {
		t.Fatalf("the %s sample %q is no number: %v", groups.AgeMetric, sample, err)
	}
	return age
}

func TestTheAgeGaugeIsTheHeldSetsAgeAtEachScrape(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	c := &setClock{now: read}
	d, _ := storedDirectory(t, st, c)
	r := metrics.New()
	d.NewAgeGauge(r)
	if age := ageSample(t, r); !math.IsNaN(age) {
		t.Fatalf("before any set the gauge is %v, want NaN", age)
	}
	if _, err := d.Replace(t.Context(), read, map[string][]string{team: {ada}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	for _, after := range []time.Duration{0, 10 * time.Minute, groups.SetStaleAfter + time.Second, 3 * time.Hour} {
		c.set(read.Add(after))
		if age := ageSample(t, r); age != after.Seconds() {
			t.Errorf("%s after the set's as_of the gauge is %v, want %v", after, age, after.Seconds())
		}
	}
}

// TestARestoredSetAdmitsNobodyUntilTheNextSync: a database restored from a backup holds the set a
// sync told before the backup, which may list a person a group dropped since. The restore rule
// (store.TakeRestoredRights) forgets it: a Directory loaded after it lists nobody, holds no group
// as fresh, reads the set's age as NaN and holds a revision past the restored one, and the sync's
// next set is taken. Its control is the restored set read before the rule: listed and fresh.
func TestARestoredSetAdmitsNobodyUntilTheNextSync(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	read := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	c := &setClock{now: read.Add(time.Second)}
	backedUp, _ := storedDirectory(t, st, c)
	if _, err := backedUp.Replace(t.Context(), read, map[string][]string{team: {ada}}, "group-sync"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := membership(backedUp, team, ada); got != [2]bool{true, true} {
		t.Fatalf("before the restore rule Membership(team, ada) = %v, want listed and fresh: the checks below would prove nothing", got)
	}

	taken, err := st.TakeRestoredRights(t.Context())
	if err != nil {
		t.Fatalf("TakeRestoredRights: %v", err)
	}
	restored, _ := storedDirectory(t, st, c)
	if got := membership(restored, team, ada); got != [2]bool{false, false} {
		t.Errorf("after the restore rule Membership(team, ada) = %v, want neither listed nor fresh", got)
	}
	if got := restored.GroupsListing(ada); got != nil {
		t.Errorf("after the restore rule GroupsListing(ada) = %v, want none", got)
	}
	r := metrics.New()
	restored.NewAgeGauge(r)
	if age := ageSample(t, r); !math.IsNaN(age) {
		t.Errorf("after the restore rule the age gauge is %v, want NaN: no sync has told this database a set", age)
	}
	if revision, asOf := head(t, st); revision != 2 || asOf != nil {
		t.Errorf("after the restore rule the head is revision %d as of %v; want revision 2 and no as_of", revision, asOf)
	}
	counted := map[string]int64{}
	for _, right := range taken {
		counted[right.What] = right.Rows
	}
	if counted["group member lists deleted"] != 1 || counted["group members' set forgotten"] != 1 {
		t.Errorf("TakeRestoredRights answered %+v; want one group list deleted and the set forgotten once", taken)
	}

	replaced, err := restored.Replace(t.Context(), read.Add(time.Second), map[string][]string{team: {bob}}, "group-sync")
	if err != nil || replaced != (groups.Replaced{Revision: 3, Changed: true}) {
		t.Fatalf("the sync's next Replace = %+v, %v; want revision 3, changed", replaced, err)
	}
	if got := membership(restored, team, bob); got != [2]bool{true, true} {
		t.Errorf("after the sync's next set Membership(team, bob) = %v, want listed and fresh", got)
	}
}
