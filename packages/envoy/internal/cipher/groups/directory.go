// Package groups holds the broker's two records of who is a member of each group. Reader reads
// them from Google Workspace's Directory API, and every admission check reads Reader. Directory
// is the whole set a sync last told the broker (PUT /v1/groups, Directory.Replace), kept in the
// store and followed on every process; no admission check reads it.
package groups

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

// SetStaleAfter is how long after its as_of a set still says who is a member: 15 minutes, three
// sends of a sync that tells the set every five minutes. Past it every group reads as one the
// broker was not told (Membership's fresh false), so a sync that stopped, or lost a removal it
// never sends again, fails closed within that bound. Reader's StaleAfter bounds Reader alone.
const SetStaleAfter = 15 * time.Minute

// Channel is the Postgres channel a write notifies, so every process's snapshot follows it
// (Directory.Listen).
const Channel = "broker_group_members"

// ReplaceMessage is the line each accepted write logs, RefusedMessage each refused one, and
// ListeningMessage each listen connection Listen makes, once its catch-up has read the store.
const (
	ReplaceMessage   = "group members set"
	RefusedMessage   = "group members refused"
	ListeningMessage = "group members: listening for every process's writes"
)

// ErrOutdated is Replace's refusal of a set whose as_of is not newer than the stored one: a
// delayed or repeated write, which changes nothing.
var ErrOutdated = errors.New("the set is not newer than the one the broker holds")

// OutdatedError is ErrOutdated with the as_of the broker holds.
type OutdatedError struct{ Held time.Time }

func (e OutdatedError) Error() string {
	return fmt.Sprintf("%v (held as of %s)", ErrOutdated, e.Held.UTC().Format(time.RFC3339Nano))
}

func (OutdatedError) Is(target error) bool { return target == ErrOutdated }

// View is one revision of the set, as one read of the store found it: never changed once made.
// AsOf is when the sync read it, zero before the first write.
type View struct {
	Revision int64
	AsOf     time.Time
	groups   map[string]map[string]struct{}
}

// Directory is this process's copy of the set: Membership, GroupsOf and GroupsListing answer from
// one View, which Load, CatchUp and Replace move forward and never back. No admission check calls
// them yet; the broker loads the set at start, follows every process's write (Listen) and exports
// the set's age (NewAgeGauge). Now is the clock its freshness reads (time.Now when nil); Log where
// its lines go (slog.Default when nil).
type Directory struct {
	Pool *pgxpool.Pool
	Now  func() time.Time
	Log  *slog.Logger

	view atomic.Pointer[View]
	load sync.Mutex
}

// Replaced is what one accepted write did: the revision it left, and whether it moved it.
type Replaced struct {
	Revision int64
	Changed  bool
}

func (d *Directory) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

func (d *Directory) log() *slog.Logger { return cmp.Or(d.Log, slog.Default()) }

// AgeMetric is the gauge NewAgeGauge registers.
const AgeMetric = "broker_group_members_age_seconds"

// NewAgeGauge registers AgeMetric on r: at each scrape, the seconds from the as_of of the set this
// process holds to d's clock, NaN while no sync has told it a set. A set past SetStaleAfter lists
// no group as fresh, so an alert below it warns before that.
func (d *Directory) NewAgeGauge(r *metrics.Registry) {
	r.NewFloatGaugeFunc(AgeMetric, "Seconds since the sync read the set of group members this broker process holds (its as_of); NaN while no sync has told the broker a set.", func() float64 {
		v := d.View()
		if v.AsOf.IsZero() {
			return math.NaN()
		}
		return d.now().Sub(v.AsOf).Seconds()
	})
}

// View is the snapshot the next check reads.
func (d *Directory) View() *View {
	if v := d.view.Load(); v != nil {
		return v
	}
	return &View{}
}

// fresh is whether v still says who is a member at now.
func (v *View) fresh(now time.Time) bool {
	return !v.AsOf.IsZero() && !now.After(v.AsOf.Add(SetStaleAfter))
}

// Revision is the revision of the snapshot this process holds.
func (d *Directory) Revision() int64 { return d.View().Revision }

// ShareHead takes the store's head for share in tx, so no write commits another revision until tx
// ends, and answers the committed revision.
func (d *Directory) ShareHead(ctx context.Context, tx pgx.Tx) (int64, error) {
	var revision int64
	if err := tx.QueryRow(ctx, `select revision from group_members_head for share`).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read the group members' revision: %w", err)
	}
	return revision, nil
}

// Version names the snapshot's revision and whether it is fresh now, so a reader that holds
// something decided on the set can tell that a write changed the set, or that the set went stale,
// and decide again. A stale snapshot's version carries the set's as_of, so two stale periods of
// one revision are two versions: a set told and gone stale again moves it.
func (d *Directory) Version() string {
	v := d.View()
	version := "groups." + strconv.FormatInt(v.Revision, 10)
	if v.fresh(d.now()) {
		return version
	}
	return version + ".stale." + strconv.FormatInt(v.AsOf.UnixMicro(), 10)
}

// Held says when the sync that told the broker the held set read it, and how long ago by the
// Directory's clock.
func (d *Directory) Held() string {
	v := d.View()
	if v.AsOf.IsZero() {
		return "no sync has told this broker any group's members"
	}
	return fmt.Sprintf("the set of group members this broker holds was read at %s, %s ago", v.AsOf.UTC().Format(time.RFC3339), d.now().Sub(v.AsOf).Round(time.Second))
}

// Membership answers whether group lists login, and whether the broker holds a fresh list of it:
// a group the last set left out, or a set older than SetStaleAfter, is not fresh.
func (d *Directory) Membership(group, login string) (listed, fresh bool) {
	v := d.View()
	members, known := v.groups[record.CanonicalLogin(group)]
	_, listed = members[record.CanonicalLogin(login)]
	return listed && login != "", known && v.fresh(d.now())
}

// GroupsOf is every group a fresh set lists login in, sorted; none while the set is stale.
func (d *Directory) GroupsOf(login string) []string {
	v := d.View()
	if !v.fresh(d.now()) {
		return nil
	}
	return v.listing(login)
}

// GroupsListing is every group the held set lists login in, however old the set is, sorted.
func (d *Directory) GroupsListing(login string) []string { return d.View().listing(login) }

func (v *View) listing(login string) []string {
	login = record.CanonicalLogin(login)
	if login == "" {
		return nil
	}
	var names []string
	for name, members := range v.groups {
		if _, ok := members[login]; ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// Load reads the whole set from the store in one statement and makes it the snapshot where it is
// newer than the one held (keep).
func (d *Directory) Load(ctx context.Context) error {
	rows, err := d.Pool.Query(ctx, `select h.revision, h.as_of, l.group_name, l.members
		from group_members_head h left join group_member_lists l on true`)
	if err != nil {
		return fmt.Errorf("read the group members: %w", err)
	}
	next := &View{groups: map[string]map[string]struct{}{}}
	for rows.Next() {
		var asOf *time.Time
		var name *string
		var members []string
		if err := rows.Scan(&next.Revision, &asOf, &name, &members); err != nil {
			rows.Close()
			return fmt.Errorf("read the group members: %w", err)
		}
		if asOf != nil {
			next.AsOf = *asOf
		}
		if name != nil {
			next.groups[*name] = setOf(members)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the group members: %w", err)
	}
	d.keep(next)
	return nil
}

// keep makes next the snapshot when it is newer than the one held: a later revision, or the same
// revision read again as of a later time.
func (d *Directory) keep(next *View) {
	d.load.Lock()
	defer d.load.Unlock()
	held := d.View()
	if next.Revision > held.Revision || next.Revision == held.Revision && next.AsOf.After(held.AsOf) {
		d.view.Store(next)
	}
}

// CatchUp reads the store's head, one row, and brings the snapshot to it: a later revision is
// loaded whole; the same revision with a later as_of moves only the snapshot's as_of. A check that
// must not answer from a snapshot behind a committed write calls it first, so a change written on
// another process holds here from that check on, whether or not its notification has arrived.
func (d *Directory) CatchUp(ctx context.Context) error {
	var revision int64
	var asOf *time.Time
	if err := d.Pool.QueryRow(ctx, `select revision, as_of from group_members_head`).Scan(&revision, &asOf); err != nil {
		return fmt.Errorf("read the group members' revision: %w", err)
	}
	held := d.View()
	switch {
	case revision > held.Revision:
		return d.Load(ctx)
	case revision == held.Revision && asOf != nil && asOf.After(held.AsOf):
		d.keep(&View{Revision: revision, AsOf: *asOf, groups: held.groups})
	}
	return nil
}

// Replace makes groups, each group's whole member list as a sync read it at asOf, the broker's
// whole set, in one transaction: a group it leaves out is one the broker was not told from then
// on. A set whose asOf is not after the stored one is refused (OutdatedError) and writes nothing,
// so a delayed older write never undoes a newer one. The revision moves only where the content
// changed; every accepted write moves the stored as_of. It notifies Channel and moves this
// process's snapshot before it answers. asOf is held to the microsecond, as the store keeps it, so
// a set read within the microsecond of the held one is compared as the store will hold it.
func (d *Directory) Replace(ctx context.Context, asOf time.Time, groups map[string][]string, by string) (Replaced, error) {
	asOf = asOf.Truncate(time.Microsecond)
	set := make(map[string]map[string]struct{}, len(groups))
	for name, members := range groups {
		set[record.CanonicalLogin(name)] = setOf(members)
	}
	tx, err := d.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return Replaced{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var revision int64
	var held *time.Time
	if err := tx.QueryRow(ctx, `select revision, as_of from group_members_head for update`).Scan(&revision, &held); err != nil {
		return Replaced{}, fmt.Errorf("read the group members' revision: %w", err)
	}
	if held != nil {
		if !asOf.After(*held) {
			d.log().Warn(RefusedMessage, "by", by, "as_of", asOf, "held_as_of", *held, "age", d.now().Sub(asOf).Round(time.Second).String())
			return Replaced{}, OutdatedError{Held: *held}
		}
	}
	old := map[string]map[string]struct{}{}
	rows, err := tx.Query(ctx, `select group_name, members from group_member_lists`)
	if err != nil {
		return Replaced{}, err
	}
	for rows.Next() {
		var name string
		var members []string
		if err := rows.Scan(&name, &members); err != nil {
			rows.Close()
			return Replaced{}, err
		}
		old[name] = setOf(members)
	}
	if err := rows.Err(); err != nil {
		return Replaced{}, err
	}
	added, removed := difference(old, set)
	members := 0
	for _, m := range set {
		members += len(m)
	}
	result := Replaced{Changed: !maps.EqualFunc(old, set, maps.Equal)}
	if result.Changed {
		lists := make(map[string][]string, len(set))
		for name, members := range set {
			lists[name] = append([]string{}, slices.Sorted(maps.Keys(members))...)
		}
		payload, err := json.Marshal(lists)
		if err != nil {
			return Replaced{}, err
		}
		if _, err := tx.Exec(ctx, `delete from group_member_lists`); err != nil {
			return Replaced{}, err
		}
		if _, err := tx.Exec(ctx, `insert into group_member_lists (group_name, members)
			select key, array(select jsonb_array_elements_text(value)) from jsonb_each($1::jsonb)`, payload); err != nil {
			return Replaced{}, err
		}
		revision++
	}
	if _, err := tx.Exec(ctx, `update group_members_head set revision = $1, as_of = $2, written_at = now(), written_by = $3`,
		revision, asOf, by); err != nil {
		return Replaced{}, err
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, Channel, strconv.FormatInt(revision, 10)); err != nil {
		return Replaced{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Replaced{}, err
	}
	result.Revision = revision
	d.log().Info(ReplaceMessage, "by", by, "revision", revision, "changed", result.Changed, "groups", len(set),
		"members", members, "added", added, "removed", removed, "as_of", asOf)
	d.keep(&View{Revision: revision, AsOf: asOf, groups: set})
	return result, nil
}

// Listen keeps the snapshot following every process's writes until ctx ends: it catches up on
// each notification on Channel and each time its listen connection is made, so a notification
// missed while it was away is read at the reconnect. It logs ListeningMessage once a new
// connection's catch-up has read the store, so a write after that line reaches this process by
// its notification; a catch-up that fails is logged at WARN instead, and the next notification
// or connection catches up again. dial opens the listen connection (store.Store.Listener). A
// connection that fails is dialled again with a backoff (pglisten.Listener) for as long as ctx
// lasts; Listen returns only when ctx ends.
func (d *Directory) Listen(ctx context.Context, dial func(context.Context) (*pgx.Conn, error)) {
	catchUp := func() bool {
		err := d.CatchUp(ctx)
		if err != nil && ctx.Err() == nil {
			d.log().Warn("group members: a catch-up with the store failed", "error", err)
		}
		return err == nil
	}
	(&pglisten.Listener{
		Owner: "broker", Dial: dial, Channels: []string{Channel},
		OnConnected: func() {
			if catchUp() {
				d.log().Info(ListeningMessage, "channel", Channel, "revision", d.Revision())
			}
		},
		OnNotify: func(string, string) { catchUp() },
	}).Run(ctx)
}

func setOf(members []string) map[string]struct{} {
	set := make(map[string]struct{}, len(members))
	for _, m := range members {
		if login := record.CanonicalLogin(m); login != "" {
			set[login] = struct{}{}
		}
	}
	return set
}

// difference counts the memberships next adds to old and the ones it takes away.
func difference(old, next map[string]map[string]struct{}) (added, removed int) {
	for name, members := range next {
		for m := range members {
			if _, ok := old[name][m]; !ok {
				added++
			}
		}
	}
	for name, members := range old {
		for m := range members {
			if _, ok := next[name][m]; !ok {
				removed++
			}
		}
	}
	return added, removed
}
