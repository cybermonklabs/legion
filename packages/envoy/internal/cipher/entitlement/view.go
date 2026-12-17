// Package entitlement keeps the broker's one view of who is entitled: a person is entitled while
// a direct membership of one of the deployment's roster groups has not ended. The view reads every
// roster group whole from Cloud Identity each hour, reads one group again at once when a Workspace
// Reports API push names it, and judges each person in memory (View.Check), so every place that
// serves a person's credential asks it with no call to Google. It fails closed: while it cannot
// tell (Unknown), every person is refused.
package entitlement

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/entitlementwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	// ReadEvery is how often the view reads every roster group whole.
	ReadEvery = 60 * time.Minute
	// FailAfter is how long the view goes with neither a live channel nor a good full read before
	// it cannot tell: a push is lost unseen only while no channel is live, so a full read must
	// come within this span of the last moment one was.
	FailAfter = 15 * time.Minute
	// MaxAge is the oldest the last good full read may be, whatever the channels' state: a live
	// channel can still lose a push.
	MaxAge = 75 * time.Minute
	// RetryAfter is the wait before a full read or a watch that failed is tried again; an hour
	// would leave a broker that started during Google's outage refusing everyone for that hour.
	RetryAfter = time.Minute
	// ChannelLife is the life each watch asks Google for, the most the Reports API gives.
	ChannelLife = 6 * time.Hour
	// RenewBefore is how long before a channel's expiration the view watches again.
	RenewBefore = 30 * time.Minute
)

const (
	googleCloudIdentityURL = "https://cloudidentity.googleapis.com"
	googleDirectoryURL     = "https://admin.googleapis.com"
	// readTimeout bounds one group's read, every page and attribute of it, so a Google that never
	// answers fails that read and leaves the group to the next one.
	readTimeout = time.Minute
	// callTimeout bounds one watch, one stop and one fan-out to the other processes.
	callTimeout = 30 * time.Second
)

// The fixed words of an Unknown verdict.
const (
	reasonNoRead    = "no good full read of the roster groups yet"
	reasonStale     = "the last good full read of the roster groups has reached the maximum age"
	reasonNoChannel = "no live notification channel and no good full read for the fail-closed span"
)

// What caused a read of one group, as its log line names it.
const (
	causeNotification = "notification"
	causePeer         = "peer"
)

// applications are the Reports API applications whose activities the view watches: admin for a
// change an administrator makes in the Admin console or the Directory API, groups_enterprise for
// one made in Groups or Cloud Identity.
var applications = []string{"admin", "groups_enterprise"}

// ErrUnavailable is List's and Wait's answer while the view is Unknown.
var ErrUnavailable = errors.New("the entitlement view cannot tell who is entitled")

// GroupSpec is one roster group.
type GroupSpec struct {
	// Address is the group's lowercase address.
	Address string
	// EndAttribute is "<schema>.<field>", the Directory custom attribute, a DATE, that ends a
	// member's membership at its midnight UTC where the membership has no expiry; "" for none.
	EndAttribute string
}

// Config is what New builds a view from.
type Config struct {
	Groups []GroupSpec
	// Holders answers every person who holds something at the broker (enroll.Service.
	// PeopleHolding). Once, at the first good full read, the view ends through OnEnded what each
	// one it does not entitle holds, since one who left while no broker process served is a change
	// no read of this process saw; nil asks no one.
	Holders func(ctx context.Context) ([]string, error)
	// Source is the group reader's token (groups.NewTokenSource), which reads Cloud Identity
	// memberships, Directory users and Reports API activities.
	Source oauth2.TokenSource
	// HTTP is the client every call is made on, http.DefaultClient when nil; either way it
	// follows no redirect.
	HTTP *http.Client
	// CloudIdentityURL is Google's when empty.
	CloudIdentityURL string
	// DirectoryURL is Google's when empty; the Directory and the Reports API share it.
	DirectoryURL string
	// ReceiverURL is the https address Google pushes each notification to.
	ReceiverURL string
	// ChannelToken is the token each channel is opened with, which Google echoes in
	// X-Goog-Channel-Token; Receive refuses every push while it is empty.
	ChannelToken string
	// Clock is clock.Real() when nil.
	Clock clock.Clock
	// Log is slog.Default() when nil.
	Log *slog.Logger
	// OnEnded is called once for each person whose last live membership ended, by a read or at
	// its end time, and at the first good full read for each holder the view does not entitle; nil
	// calls nothing.
	OnEnded func(ctx context.Context, person string)
	// Notify tells the other broker processes to read group again; nil tells no one.
	Notify func(ctx context.Context, group string) error
}

// endAttribute is a GroupSpec's EndAttribute, split.
type endAttribute struct{ schema, field string }

// View is the broker's entitlement view. Every method may be called from any goroutine.
type View struct {
	cfg              Config
	groups           []string
	endAttributes    map[string]endAttribute
	clock            clock.Clock
	log              *slog.Logger
	client           *http.Client
	cloudIdentityURL string
	directoryURL     string

	// firstRead closes once Start's first full read has ended, and stopped once everything Start
	// runs has returned after its context ended.
	firstRead, stopped chan struct{}
	// wake has a reread queued for the reread loop.
	wake chan struct{}
	// running counts what Start runs and every timer armed and not stopped, so stopped closes
	// only once the last of them returned.
	running sync.WaitGroup

	mu sync.Mutex
	// ctx is Start's context, nil before Start.
	ctx  context.Context
	done bool
	// members is each roster group's members by person, as its last good read found them, and
	// readSeq the sequence of that read: a read that started earlier than the one that set the
	// members lands no older answer over them.
	members map[string]map[string]member
	readSeq map[string]uint64
	seq     uint64
	// lastGood is when the last full read that read every group whole started.
	lastGood time.Time
	// channels is each application's newest channel, live until its expiration. allLiveAtChange is
	// whether every one was live at the last change of channels, and lastAllLive the last moment
	// all were live as of that change.
	channels        map[string]channel
	allLiveAtChange bool
	lastAllLive     time.Time
	// pending is each group a push named that the reread loop has not taken, in order.
	pending []string
	timers  map[string]clock.Timer
	// changed closes at each change of the list or of whether the view can tell, and is made
	// again; published is the digest and the Unknown reason at the last change.
	changed           chan struct{}
	publishedDigest   string
	publishedReason   string
	publishedAnything bool
	// entitled is each person a live membership listed at the last publish.
	entitled map[string]bool
	// swept is whether the first good full read has ended what the view's holders held.
	swept bool
}

var (
	groupLocal    = regexp.MustCompile(`^[a-z0-9._'+-]{1,64}$`)
	attributePart = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
)

// New makes a view of cfg. It refuses an empty roster, an address that is no lowercase group
// address, a group named twice, an end attribute that is no <schema>.<field>, no token source,
// and a receiver address that is neither https nor http to a loopback host.
func New(cfg Config) (*View, error) {
	if len(cfg.Groups) == 0 {
		return nil, errors.New("entitlement: no roster group")
	}
	if cfg.Source == nil {
		return nil, errors.New("entitlement: no token source")
	}
	if !receiverAddress(cfg.ReceiverURL) {
		return nil, errors.New("entitlement: the receiver address must be https, or http to a loopback host")
	}
	ends := make(map[string]endAttribute, len(cfg.Groups))
	for i, spec := range cfg.Groups {
		local, domain, ok := strings.Cut(spec.Address, "@")
		if !ok || !groupLocal.MatchString(local) || !oidc.IsDomainName(domain) {
			return nil, fmt.Errorf("entitlement: roster group %d, %q, is no lowercase group address", i+1, spec.Address)
		}
		if _, twice := ends[spec.Address]; twice {
			return nil, fmt.Errorf("entitlement: roster group %s is named twice", spec.Address)
		}
		var attribute endAttribute
		if spec.EndAttribute != "" {
			schema, field, ok := strings.Cut(spec.EndAttribute, ".")
			if !ok || !attributePart.MatchString(schema) || !attributePart.MatchString(field) {
				return nil, fmt.Errorf("entitlement: the end attribute of %s, %q, is no <schema>.<field>", spec.Address, spec.EndAttribute)
			}
			attribute = endAttribute{schema: schema, field: field}
		}
		ends[spec.Address] = attribute
	}
	groups := slices.Sorted(maps.Keys(ends))
	members := make(map[string]map[string]member, len(groups))
	for _, group := range groups {
		members[group] = map[string]member{}
	}
	c := cfg.Clock
	if c == nil {
		c = clock.Real()
	}
	return &View{
		cfg:              cfg,
		groups:           groups,
		endAttributes:    ends,
		clock:            c,
		log:              cmp.Or(cfg.Log, slog.Default()),
		client:           cmp.Or(cfg.HTTP, http.DefaultClient),
		cloudIdentityURL: strings.TrimSuffix(cmp.Or(cfg.CloudIdentityURL, googleCloudIdentityURL), "/"),
		directoryURL:     strings.TrimSuffix(cmp.Or(cfg.DirectoryURL, googleDirectoryURL), "/"),
		firstRead:        make(chan struct{}),
		stopped:          make(chan struct{}),
		wake:             make(chan struct{}, 1),
		members:          members,
		readSeq:          map[string]uint64{},
		channels:         map[string]channel{},
		timers:           map[string]clock.Timer{},
		changed:          make(chan struct{}),
		entitled:         map[string]bool{},
	}, nil
}

// receiverAddress reports whether address is one the view can open channels to: https, or http to
// a loopback host, on which a test or a local broker serves and Google pushes nothing.
func receiverAddress(address string) bool {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
		ip := net.ParseIP(parsed.Hostname())
		return parsed.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	}
	return false
}

// Start runs, until ctx ends, the first full read at once and then one every ReadEvery, a watch
// of each application's channel at once and its renewals, the reread of each group a push names,
// and the timer that acts at each end time. Once ctx ends it stops every channel it holds. It is
// called once.
func (v *View) Start(ctx context.Context) {
	v.mu.Lock()
	if v.ctx != nil {
		v.mu.Unlock()
		return
	}
	v.ctx = ctx
	v.running.Add(2 + len(applications))
	v.mu.Unlock()
	go func() {
		defer v.running.Done()
		defer close(v.firstRead)
		v.fullRead()
	}()
	for _, application := range applications {
		go func() {
			defer v.running.Done()
			v.renew(application)
		}()
	}
	go func() {
		defer v.running.Done()
		v.rereadLoop(ctx)
	}()
	go func() {
		<-ctx.Done()
		v.shutdown()
	}()
}

// shutdown stops every timer, waits for what is under way, and stops the channels it left.
func (v *View) shutdown() {
	v.mu.Lock()
	v.done = true
	for name, timer := range v.timers {
		if timer.Stop() {
			v.running.Done()
		}
		delete(v.timers, name)
	}
	v.mu.Unlock()
	v.running.Wait()
	v.mu.Lock()
	channels := slices.Collect(maps.Values(v.channels))
	v.mu.Unlock()
	for _, ch := range channels {
		if err := v.stop(context.WithoutCancel(v.ctx), ch); err != nil {
			v.log.Warn("entitlement channel stop", "channel", ch.id, "result", err.Error())
		}
	}
	close(v.stopped)
}

// WaitFirstRead returns once Start's first full read has ended, good or not, or once ctx ends.
func (v *View) WaitFirstRead(ctx context.Context) {
	select {
	case <-v.firstRead:
	case <-ctx.Done():
	}
}

// Check judges person, in record.CanonicalLogin form, from memory: Entitled for a Google service
// account, which is no person and acts at the broker as its own account; for any other login
// Unknown while the view cannot tell, and else Entitled while a membership of a roster group lists
// them and has not ended. A login off the Workspace's domains is judged as any other: a roster
// group may hold an outside account, and one it does not hold is not entitled.
func (v *View) Check(person string) Verdict {
	login := record.CanonicalLogin(person)
	if !isPerson(login) {
		return Verdict{Kind: Entitled}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock.Now()
	if reason := v.unknownLocked(now); reason != "" {
		return Verdict{Kind: Unknown, Reason: reason}
	}
	for _, group := range v.groups {
		if m, ok := v.members[group][login]; ok && m.liveAt(now) {
			return Verdict{Kind: Entitled}
		}
	}
	return Verdict{Kind: NotEntitled}
}

// isPerson reports whether login is one the view judges: every login but a Google service
// account's address, which no roster read lists as a person either.
func isPerson(login string) bool {
	return !strings.HasSuffix(login, serviceAccountSuffix)
}

// List is everyone entitled now, or ErrUnavailable while the view cannot tell.
func (v *View) List() (entitlementwire.List, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.listLocked(v.clock.Now())
}

// Wait answers the list at once when its digest is not after, and otherwise once the list changes
// or the view can no longer tell, or once ctx ends, with the list of that moment.
func (v *View) Wait(ctx context.Context, after string) (entitlementwire.List, error) {
	v.mu.Lock()
	list, err := v.listLocked(v.clock.Now())
	changed := v.changed
	v.mu.Unlock()
	if err != nil || list.Digest != after {
		return list, err
	}
	select {
	case <-changed:
	case <-ctx.Done():
	}
	return v.List()
}

func (v *View) listLocked(now time.Time) (entitlementwire.List, error) {
	if v.unknownLocked(now) != "" {
		return entitlementwire.List{}, ErrUnavailable
	}
	people := v.peopleLocked(now)
	return entitlementwire.List{
		Digest: entitlementwire.Digest(v.groups, people),
		AsOf:   now.UTC(),
		Groups: slices.Clone(v.groups),
		People: people,
	}, nil
}

// peopleLocked is every person with a membership live at now, sorted, each membership sorted by
// group.
func (v *View) peopleLocked(now time.Time) []entitlementwire.Person {
	memberships := map[string][]entitlementwire.Membership{}
	for _, group := range v.groups {
		for login, m := range v.members[group] {
			if !m.liveAt(now) {
				continue
			}
			membership := entitlementwire.Membership{Group: group, EndMissing: m.endMissing}
			if m.ends {
				end := m.endsAt
				membership.EndsAt = &end
			}
			memberships[login] = append(memberships[login], membership)
		}
	}
	people := make([]entitlementwire.Person, 0, len(memberships))
	for _, login := range slices.Sorted(maps.Keys(memberships)) {
		people = append(people, entitlementwire.Person{Person: login, Memberships: memberships[login]})
	}
	return people
}

// unknownLocked is why the view cannot tell at now, or "".
func (v *View) unknownLocked(now time.Time) string {
	switch {
	case v.lastGood.IsZero():
		return reasonNoRead
	case !now.Before(v.lastGood.Add(MaxAge)):
		return reasonStale
	case !now.Before(later(v.lastGood, v.liveMarkLocked(now)).Add(FailAfter)):
		return reasonNoChannel
	}
	return ""
}

// allLiveLocked reports whether every application holds a channel live at now.
func (v *View) allLiveLocked(now time.Time) bool {
	for _, application := range applications {
		ch, ok := v.channels[application]
		if !ok || !now.Before(ch.expiration) {
			return false
		}
	}
	return true
}

// liveMarkLocked is the last moment by now at which every channel was live: now while they all
// are, the earliest expiration where they all were at the last change and one has expired since,
// and else the mark that change left.
func (v *View) liveMarkLocked(now time.Time) time.Time {
	if v.allLiveLocked(now) {
		return now
	}
	if v.allLiveAtChange {
		return v.earliestExpirationLocked()
	}
	return v.lastAllLive
}

func (v *View) earliestExpirationLocked() time.Time {
	var earliest time.Time
	for _, ch := range v.channels {
		if earliest.IsZero() || ch.expiration.Before(earliest) {
			earliest = ch.expiration
		}
	}
	return earliest
}

// setChannelLocked makes ch application's live channel at now, keeping the last moment every
// channel was live across the change.
func (v *View) setChannelLocked(now time.Time, application string, ch channel) {
	v.lastAllLive = v.liveMarkLocked(now)
	v.channels[application] = ch
	v.allLiveAtChange = v.allLiveLocked(now)
	if v.allLiveAtChange {
		v.lastAllLive = now
	}
}

// nextChangeLocked is the next moment after now at which the view changes by itself: a live
// membership's end, or, while it can tell, the first instant it can no longer. It is zero when no
// such moment comes.
func (v *View) nextChangeLocked(now time.Time) time.Time {
	var next time.Time
	for _, group := range v.groups {
		for _, m := range v.members[group] {
			if m.ends && m.endsAt.After(now) && (next.IsZero() || m.endsAt.Before(next)) {
				next = m.endsAt
			}
		}
	}
	if v.unknownLocked(now) != "" {
		return next
	}
	mark := v.liveMarkLocked(now)
	if v.allLiveLocked(now) {
		mark = v.earliestExpirationLocked()
	}
	// The view cannot tell from the instant a span ends.
	unknownAt := later(v.lastGood, mark).Add(FailAfter)
	if stale := v.lastGood.Add(MaxAge); stale.Before(unknownAt) {
		unknownAt = stale
	}
	if next.IsZero() || unknownAt.Before(next) {
		next = unknownAt
	}
	return next
}

// publishLocked reads the view at now. Where the list or whether the view can tell changed since
// the last reading, it wakes every Wait and logs a change of whether it can tell. It answers each
// person of the Workspace a live membership listed at the last reading and lists no longer, and
// arms the timer for the next moment the view changes by itself.
func (v *View) publishLocked(now time.Time) []string {
	people := v.peopleLocked(now)
	digest := entitlementwire.Digest(v.groups, people)
	reason := v.unknownLocked(now)
	if !v.publishedAnything || digest != v.publishedDigest || (reason == "") != (v.publishedReason == "") {
		if v.publishedAnything && reason != "" && v.publishedReason == "" {
			v.log.Warn("the entitlement view cannot tell who is entitled", "reason", reason)
		}
		if reason == "" && (!v.publishedAnything || v.publishedReason != "") {
			v.log.Info("the entitlement view can tell who is entitled")
		}
		close(v.changed)
		v.changed = make(chan struct{})
		v.publishedDigest, v.publishedReason, v.publishedAnything = digest, reason, true
	}
	entitled := make(map[string]bool, len(people))
	for _, person := range people {
		entitled[person.Person] = true
	}
	var ended []string
	for person := range v.entitled {
		if !entitled[person] {
			ended = append(ended, person)
		}
	}
	slices.Sort(ended)
	v.entitled = entitled
	v.armLocked("change", v.nextChangeLocked(now), v.atChange)
	return ended
}

// atChange is the timer of the next moment the view changes by itself.
func (v *View) atChange() {
	v.mu.Lock()
	ended := v.publishLocked(v.clock.Now())
	v.mu.Unlock()
	v.end(ended)
}

// end tells OnEnded of each person in ended.
func (v *View) end(ended []string) {
	ctx := v.serving()
	for _, person := range ended {
		v.log.Info("a person is no longer entitled", "person", person)
		if v.cfg.OnEnded != nil {
			v.cfg.OnEnded(ctx, person)
		}
	}
}

// serving is Start's context, or the background before Start.
func (v *View) serving() context.Context {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ctx == nil {
		return context.Background()
	}
	return v.ctx
}

// armLocked runs f at the instant at on the view's clock, in place of what name ran before; a
// zero at arms nothing. It arms nothing once the view is done.
func (v *View) armLocked(name string, at time.Time, f func()) {
	if old, ok := v.timers[name]; ok {
		if old.Stop() {
			v.running.Done()
		}
		delete(v.timers, name)
	}
	if v.done || at.IsZero() {
		return
	}
	v.running.Add(1)
	v.timers[name] = v.clock.AfterFunc(at.Sub(v.clock.Now()), func() {
		defer v.running.Done()
		f()
	})
}

// fullRead reads every roster group, keeps each group read whole, counts the read good when every
// group was, and arms the next one: ReadEvery after a good read, RetryAfter after another.
func (v *View) fullRead() {
	ctx := v.serving()
	started := v.clock.Now()
	type read struct {
		group   string
		seq     uint64
		members map[string]member
		err     error
	}
	var reads []read
	for _, group := range v.groups {
		seq := v.nextSeq()
		members, err := v.readGroup(ctx, group)
		reads = append(reads, read{group: group, seq: seq, members: members, err: err})
	}
	v.mu.Lock()
	good := true
	for _, r := range reads {
		if r.err != nil {
			good = false
			continue
		}
		v.keepLocked(r.group, r.seq, r.members)
	}
	sweep := false
	if good {
		v.lastGood = started
		sweep, v.swept = !v.swept && v.cfg.Holders != nil, v.swept || v.cfg.Holders != nil
	}
	now := v.clock.Now()
	ended := v.publishLocked(now)
	people := len(v.peopleLocked(now))
	next := now.Add(RetryAfter)
	if good {
		next = now.Add(ReadEvery)
	}
	v.armLocked("read", next, v.fullRead)
	v.mu.Unlock()
	for _, r := range reads {
		if r.err != nil {
			v.log.Warn("entitlement group read", "group", r.group, "cause", "full read", "result", r.err.Error())
		}
	}
	if good {
		v.log.Info("entitlement roster read", "groups", len(v.groups), "people", people, "result", "ok")
	} else {
		v.log.Warn("entitlement roster read", "groups", len(v.groups), "people", people, "result", "a group was not read")
	}
	if sweep {
		ended = v.sweepHolders(ctx, ended)
	}
	v.end(ended)
}

// sweepHolders adds to ended, once each, every holder (Config.Holders) the view does not entitle.
// A failed read of the holders is logged, and the next good full read sweeps again.
func (v *View) sweepHolders(ctx context.Context, ended []string) []string {
	holders, err := v.cfg.Holders(ctx)
	if err != nil {
		v.log.Warn("entitlement: the people who hold something could not be read, so the next good full read ends what each one not entitled holds", "error", err)
		v.mu.Lock()
		v.swept = false
		v.mu.Unlock()
		return ended
	}
	for _, holder := range holders {
		if v.Check(holder).Kind == NotEntitled && !slices.Contains(ended, holder) {
			v.log.Info("entitlement: a person who holds something is not entitled at the first good full read", "person", holder)
			ended = append(ended, holder)
		}
	}
	return ended
}

// reread reads group again and keeps it, for cause.
func (v *View) reread(ctx context.Context, group, cause string) {
	seq := v.nextSeq()
	members, err := v.readGroup(ctx, group)
	if err != nil {
		v.log.Warn("entitlement group read", "group", group, "cause", cause, "result", err.Error())
		return
	}
	v.mu.Lock()
	v.keepLocked(group, seq, members)
	ended := v.publishLocked(v.clock.Now())
	v.mu.Unlock()
	v.log.Info("entitlement group read", "group", group, "cause", cause, "members", len(members), "result", "ok")
	v.end(ended)
}

// Reread reads group again at once, as another broker process asked, and tells no one else; a
// group that is no roster group is ignored.
func (v *View) Reread(ctx context.Context, group string) {
	group = record.CanonicalLogin(group)
	if _, ok := v.endAttributes[group]; !ok {
		return
	}
	v.reread(ctx, group, causePeer)
}

func (v *View) nextSeq() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.seq++
	return v.seq
}

// keepLocked makes members group's members, unless a read that started later already set them.
func (v *View) keepLocked(group string, seq uint64, members map[string]member) {
	if seq < v.readSeq[group] {
		return
	}
	v.members[group], v.readSeq[group] = members, seq
}

// renew watches application's channel again, makes the new one live, arms its renewal
// RenewBefore its expiration, and stops the one it replaced; a watch that fails is tried again
// RetryAfter later, while the old channel lives out its expiration.
func (v *View) renew(application string) {
	ctx := v.serving()
	v.mu.Lock()
	old, replaced := v.channels[application]
	v.mu.Unlock()
	name := "channel " + application
	again := func() { v.renew(application) }
	ch, err := v.watch(ctx, application)
	now := v.clock.Now()
	if err != nil {
		v.log.Warn("entitlement channel watch", "application", application, "result", err.Error())
		v.mu.Lock()
		v.armLocked(name, now.Add(RetryAfter), again)
		v.mu.Unlock()
		return
	}
	v.mu.Lock()
	v.setChannelLocked(now, application, ch)
	ended := v.publishLocked(now)
	// A channel Google gave less than RenewBefore is renewed no sooner than a failed watch would
	// be, so a short answer cannot make a loop of watches.
	renewAt := later(ch.expiration.Add(-RenewBefore), now.Add(RetryAfter))
	v.armLocked(name, renewAt, again)
	v.mu.Unlock()
	v.log.Info("entitlement channel watch", "application", application, "channel", ch.id, "expiration", ch.expiration, "result", "ok")
	v.end(ended)
	if replaced {
		if err := v.stop(ctx, old); err != nil {
			v.log.Warn("entitlement channel stop", "application", application, "channel", old.id, "result", err.Error())
		}
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
