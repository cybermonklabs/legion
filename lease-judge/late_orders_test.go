package nativeclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	nobodyKnown = "nobody"
	mineKnown   = mySession
	againKnown  = "nobody, and the library may claim again"
	twinKnown   = "another process of the session"
	unseenKnown = "a session that this one may not see"
	twinProcess = "process-0"
	lastSession = "01a2a80a-e8ad-7241-9081-1218b905fe00"
)

var lateOthers = []string{otherSession, "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"}

// known is what the answers that the library took say of the holder: rule 8 of the list, written without the library.
type known struct {
	top     uint64
	over    bool
	holder  string
	asked   int
	asks    time.Time
	within  time.Duration
	either  bool
	by      string
	since   time.Time
	refusal int
	// released says that the epoch ended because a read showed it as released: nobody else has had the role since.
	released bool
	// superseded says that a service has ended the epoch for a newer one: the host has to hear of the loss (rule 8).
	superseded bool
	// at is the epoch under which the holder was named, or 0 where an answer named the holder alone.
	at uint64
	// gones are the epochs that a read has shown as released.
	gones [6]goneEpoch
	// lowGone is an epoch below the highest that an answer has shown as released which did not count for the holder, and
	// lowGoneAt when: an older question that names a holder under it may count or not.
	lowGone   uint64
	lowGoneAt int
	// both says that two reads under one epoch crossed: a library may leave out the answer to the older question.
	both bool
	// lowAt is when a read last named a lower epoch than the library knew, as after a restore, and doubt is when such an answer
	// and another crossed: each holder that one of them names may count, or nobody, until a read that went out after that.
	lowAt, doubt, heardAt int
	// lowInHold says that such a read came while this session held the role.
	lowInHold bool
	// lowHeld is when a claim was answered held under a lower epoch than the library knew, as after a restore.
	lowHeld int
	// refusedAt is when the last refusal in the name of another session, or of another process of this one, came.
	refusedAt int
	// turn numbers each call that goes out and each answer that comes, so that two in one moment have an order too. asked,
	// refusal, those of gones and refusedAt are such numbers, and asksFrom is the one of asks.
	turn, asksFrom int
}

func lateHolder(h *native.RoleLeaseHolder) string {
	switch {
	case h == nil || h.HandedBack && h.Session == mySession && h.ClientInstanceID == myProcess:
		return nobodyKnown
	case h.Session == mySession && h.ClientInstanceID != myProcess:
		return twinKnown
	}
	return h.Session
}

// refusedFor says who holds the role by a refusal. One without a name speaks of a session that this one may not see (rule 2).
func refusedFor(h *native.RoleLeaseHolder) string {
	if h == nil {
		return unseenKnown
	}
	if h.Session == mySession && h.ClientInstanceID != myProcess {
		return twinKnown
	}
	return lateHolder(h)
}

// lowers says whether a read names a lower epoch than the highest one, which the library knew when the read went out: the
// service goes by an older lease. What it says of the holder counts then. The highest epoch stays as it is.
func (k known) lowers(c *lateCall, epoch uint64) bool {
	return c.q.Verb == native.RoleCallVerbRead && epoch != 0 && epoch < k.top && c.knew == k.top
}

func (k known) isMine() bool { return k.holder == mineKnown && !k.over }

// goneEpoch is an epoch that was released: first is when the library first knew that, and since when it last heard so. A read from
// before since that names a holder under the epoch may count or not.
type goneEpoch struct {
	epoch        uint64
	first, since int
}

func (k *known) goneOf(epoch uint64) goneEpoch {
	for _, g := range k.gones {
		if g.epoch == epoch && epoch != 0 {
			return g
		}
	}
	return goneEpoch{}
}

// gone notes that an epoch was released. A read from before the library first knew that names no holder under it any more; one
// from between that and a later word of the same release may count or not (rule 2).
func (k *known) gone(epoch uint64) {
	for i := range k.gones {
		if k.gones[i].epoch == epoch {
			k.gones[i].since = k.turn
			return
		}
	}
	copy(k.gones[1:], k.gones[:])
	k.gones[0] = goneEpoch{epoch, k.turn, k.turn}
}

func (k *known) names(c *lateCall, epoch uint64, holder string) {
	gone := k.goneOf(epoch)
	if holder == nobodyKnown && epoch != 0 && epoch < k.top && !k.lowers(c, epoch) {
		k.lowGone, k.lowGoneAt = epoch, k.turn
	}
	switch {
	case k.lowers(c, epoch) && holder != nobodyKnown && epoch == k.lowGone && c.went < k.lowGoneAt, k.lowers(c, epoch) && holder == nobodyKnown && epoch == k.at && c.went < k.asked && k.holder != nobodyKnown:
		k.both = true
	case k.lowers(c, epoch):
		if !k.isMine() && holder != mineKnown && c.went >= k.asked && c.went > k.refusedAt && (holder == nobodyKnown || c.went > gone.since) {
			k.holder, k.at, k.asked, k.by, k.released = holder, epoch, c.went, c.q.Verb, false
			if holder == nobodyKnown {
				k.gone(epoch)
			}
		}
	case epoch > k.top:
		*k = known{turn: k.turn, gones: k.gones, top: epoch, at: epoch, holder: holder, asked: c.went, over: holder != mineKnown, by: c.q.Verb}
		if holder == nobodyKnown {
			k.gone(epoch)
		}
	case epoch != 0 && epoch == k.top && holder == nobodyKnown:
		k.gone(epoch)
		if k.over && k.at != epoch && c.went < k.asked {
			return
		}
		k.both = k.over && k.holder != nobodyKnown && c.went < k.asked
		k.over, k.holder, k.by, k.released, k.at = true, nobodyKnown, c.q.Verb, !k.over || k.released, epoch
		if c.went > k.asked {
			k.asked = c.went
		}
	case epoch != 0 && c.went < gone.first:
	case epoch != 0 && c.went < gone.since:
		k.both = k.both || c.went >= k.asked
	case epoch == 0 && c.knew == k.top && holder == nobodyKnown && k.holder == mineKnown && !k.over:
		k.over, k.holder, k.by, k.asked = true, nobodyKnown, c.q.Verb, max(k.asked, c.went)
	case epoch == 0 && c.knew != k.top, epoch != 0 && epoch < k.top, c.went < k.asked, holder == mineKnown && k.over:
	default:
		k.both = false
		if epoch == 0 && holder == k.holder {
			epoch = k.at
		}
		k.holder, k.at, k.asked, k.over, k.by = holder, epoch, c.went, k.over || holder != mineKnown, c.q.Verb
	}
}

func (k *known) ends(c *lateCall, holder string) {
	if c.q.Epoch == k.top && !k.over {
		k.superseded = holder == ""
		k.over, k.holder, k.by = true, holder, c.q.Verb
	}
}

// goes notes what is known as a call goes out.
func (k *known) goes(c *lateCall) {
	k.turn++
	c.went, c.knew, c.holder, c.heldAt, c.overThen = k.turn, k.top, k.holder, k.at, k.over
	c.wasOver = c.q.Epoch != 0 && (c.q.Epoch < k.top || c.q.Epoch == k.top && k.over)
}

func (k *known) takes(t *testing.T, c *lateCall, isLast bool) {
	k.turn++
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && isLast && k.doubt != 0 && c.went > k.doubt && a.Result != native.LeaseResultUnavailable {
		k.doubt, k.either = 0, false
	}
	before := *k
	k.learns(t, c, isLast)
	k.crosses(c, before)
}

// crosses notes where an answer that names a lower epoch and another one speak of the holder, and neither was asked after the other
// had come: after a restore either may count (rule 2).
func (k *known) crosses(c *lateCall, before known) {
	var low bool
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil {
		low = k.lowers(c, a.HolderEpoch)
	}
	switch {
	case k.top != before.top:
		k.doubt, k.lowAt, k.lowInHold = 0, 0, false
		return
	case low && c.went < before.heardAt, before.lowAt != 0 && c.went < before.lowAt, before.lowInHold && before.isMine() && !k.isMine():
		k.doubt = k.turn
	}
	if low {
		k.lowAt, k.lowInHold = k.turn, k.isMine()
	}
	if c.q.Verb == native.RoleCallVerbClaim || c.q.Verb == native.RoleCallVerbRead || k.holder != before.holder || k.over != before.over {
		k.heardAt = k.turn
	}
	if k.doubt != 0 {
		k.either = true
	}
}

func (k *known) learns(t *testing.T, c *lateCall, isLast bool) {
	switch c.q.Verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(c.raw)
		switch {
		case err != nil:
			t.Fatal(err)
		case a.Result == native.RoleClaimResultHeld:
			if a.HolderEpoch < k.top && c.knew == k.top {
				k.lowHeld = k.turn
			}
			if a.HolderEpoch < k.top && c.knew == k.top && k.isMine() {
				k.over, k.holder, k.by = true, againKnown, c.q.Verb
			}
			k.names(c, a.HolderEpoch, mineKnown)
		case a.Result == native.RoleClaimResultRefused && (a.Reason == native.RoleClaimRefusalNotAllowed || lateHolder(a.Holder) == mineKnown):
		case a.Result == native.RoleClaimResultRefused && isLast:
			mine := c.knew == k.top && k.holder == mineKnown && !k.over
			if c.knew == k.top && refusedFor(a.Holder) != nobodyKnown {
				k.refusedAt = k.turn
			}
			if holder := refusedFor(a.Holder); holder == c.holder && k.holder == nobodyKnown && k.at != 0 && k.at == c.heldAt && k.goneOf(k.at).since > c.went {
				k.refusal = max(k.refusal, c.went)
			} else if c.knew == k.top && holder != c.holder && holder != nobodyKnown && c.went >= k.refusal {
				if k.lowHeld != 0 && k.holder == nobodyKnown && k.asked > c.went {
					k.doubt = k.turn
				}
				k.holder, k.at, k.over, k.by, k.asked, k.refusal = holder, 0, true, c.q.Verb, k.turn, c.went
			} else {
				if k.names(c, 0, holder); c.knew == k.top && holder == c.holder && k.holder == holder && k.at == 0 {
					k.at = c.heldAt
				}
			}
			k.asks = time.Time{}
			if mine && k.holder == mineKnown && lateHolder(a.Holder) != mineKnown {
				k.over, k.holder, k.by = true, "", c.q.Verb
			}
		case a.Result == native.RoleClaimResultRefused && (!k.over || k.holder != ""):
			k.asks, k.asksFrom, k.within = time.Now(), k.turn, 0
			if c.knew == k.top && k.holder == mineKnown && !k.over {
				k.over, k.holder, k.by, k.within, k.superseded = true, "", "an earlier try of a "+c.q.Verb, 5*time.Second, true
			}
		}
	case native.RoleCallVerbRead:
		before := *k
		defer func() {
			changed := k.top != before.top || k.holder != before.holder || k.over != before.over
			a, _ := native.DecodeRoleLeaseRead(c.raw)
			k.either = !isLast && (before.either || changed) || isLast && before.either && !changed && a.HolderEpoch != k.top || k.both
		}()
		a, err := native.DecodeRoleLeaseRead(c.raw)
		switch {
		case err != nil:
			t.Fatal(err)
		case a.Result == native.LeaseResultUnavailable:
			return
		default:
			if a.HolderEpoch == 0 && c.knew == k.top && k.over && k.holder == "" && c.went < k.asked {
				k.doubt = k.turn
			}
			k.names(c, a.HolderEpoch, lateHolder(a.Holder))
		}
		if c.went > k.asksFrom {
			k.asks = time.Time{}
		}
	case native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRelease:
		switch text := string(c.raw); {
		case strings.Contains(text, `"`+native.RoleEndResultSuperseded+`"`):
			k.ends(c, "")
		case strings.Contains(text, `"`+native.RoleEndResultClaimAgain+`"`):
			k.ends(c, againKnown)
		case c.q.Verb == native.RoleCallVerbRelease && strings.Contains(text, `"`+native.RoleEndResultDone+`"`):
			asked := k.asked
			if k.by == native.RoleCallVerbClaim && k.at == 0 && k.refusal != 0 {
				asked = k.refusal
			}
			if k.ends(c, nobodyKnown); c.wasOver && c.knew == k.top && k.over && c.q.Epoch <= k.top && k.holder != mineKnown && c.went > asked {
				k.holder, k.by, k.asked = nobodyKnown, c.q.Verb, c.went
			}
		}
	}
}

type fate int

const (
	quick fate = iota
	answerIsSlow
	requestIsSlow
	isLost
	isToldToWait
	isToldLate
)

// mostCalls is after how many calls the service falls silent, so that a loop comes to its end.
const mostCalls = 2000

// A request can still be served this long after it was sent: a replica's connection ends before that, and no library
// catches a claim that lands later than the margin once its program has ended.
const (
	lateAtMost       = 10 * time.Minute
	lateBeforeTheEnd = 9500 * time.Millisecond
)

type lateCall struct {
	q      request
	name   string
	number int
	knew   uint64
	holder string
	// heldAt is the epoch under which the library knew the holder when the call went out, or 0.
	heldAt uint64
	raw    []byte
	conn   *connection
	comes  chan struct{}
	served bool
	// leftOut says that a later read has gone beside this one: its answer may be left out, and it keeps no place.
	leftOut bool
	// wasOver says that the epoch was over for the library when the call went out.
	wasOver  bool
	overThen bool
	went     int
	nameless bool
	// anew gives a claim a new epoch, and stolen gives the role to another process of the session right after it.
	anew, stolen, blocked bool
	fate                  fate
	wait                  time.Duration
	rights                int
	beat                  bool
	serial                int
	// placeFrom is when the first try of the call went out: the call keeps its place for 5 seconds from then, and no
	// later try gives it a new one (rule 2).
	placeFrom time.Time
	// settled says that another try of the same call has had its answer.
	settled bool
}

type wordAt struct {
	kind nativeclient.WordKind
	at   time.Time
}

type lateOrder struct {
	t    *testing.T
	r    *rig
	rand *rand.Rand
	// calls is the source of what becomes of a call: the holder draws from it, and the play from rand.
	calls                    *rand.Rand
	begun                    time.Time
	mu                       sync.Mutex
	flows                    bool
	last                     request
	held                     []*lateCall
	count                    map[string]int
	known                    known
	until                    time.Time
	rights                   int
	atMost                   time.Duration
	early                    string
	turned                   time.Time
	wanted                   bool
	saidBefore               int
	oldLook                  []byte
	oldLookTill, ownNameTill time.Time
	callsAt                  map[string][]time.Time
	spokeAt                  []time.Time
	ended                    bool
	script                   *lateScript
	saved                    lease
	rules                    []lateRule
	open                     []*lateCall
	heldAt                   map[string]time.Time
	// stoodAt is when the host heard that the role stands still, and stoodOver when a word has ended that.
	stoodAt, stoodOver       time.Time
	seen                     map[string]bool
	keep                     lateKeeps
	ends                     string
	movedAt, claimedAt       time.Time
	releasing                bool
	lastRead                 int
	rightsAt, newsAt, twinAt time.Time
	twins                    bool
	callFrom                 map[string]time.Time
	callRights               int
	counted                  []time.Time
	checkBy                  time.Time
	// stillSeen is when a read last named the session with an epoch that is over: the library releases it and looks again,
	// with the pauses of rule 10.
	stillSeen time.Time
	// restoredAt is when a restore last brought a lease back.
	restoredAt time.Time
	// saysFree is when a read last said that nobody has the role, and claimWaitsAt when a claim was last told to wait.
	saysFree, claimWaitsAt time.Time
	// heldTop is the highest epoch known when the host last heard held.
	heldTop uint64
	// namedMine is when a read last named this session and process under an epoch, and letGo when a release last went for one.
	namedMine, letGo map[uint64]time.Time
	// readOwed is when a superseded came for the epoch that the library held: one read follows, until it is answered.
	readOwed time.Time
	// mayName is a holder that a refusal named after the library had learned of the epoch mayNameAt: the host may hear either.
	mayName string
	// named is the holder that a read has named since the host's last word and under the present rights, and namedAt when it first
	// did.
	named     string
	namedAt   time.Time
	mayNameAt uint64
	// doubtAt is when a read has put the hold in doubt since the last claim: the claim for it has the pauses of rule 10.
	doubtAt time.Time
	// ownOverAt is when a read has named this session and process with an epoch that is over, since the last claim: the next
	// one counts in the row of rule 10, and none has to go for it.
	ownOverAt time.Time
	// twinRow counts the waits of K2 that a pending role has had, twinAsked is the claim after the last one, and twinLast is
	// when the role was last pending. twinOn says that only a read has said "nobody" since: it is pending still.
	twinOn             bool
	twinRow, twinAsked int
	twinLast           time.Time
	// lastNamed is the holder as the last answer named him that says who the library knows.
	lastNamed *native.RoleLeaseHolder
	// sawYield is when the last read went out that named a holder who does not keep the role, and refusedAt the last refused claim.
	sawYield, refusedAt time.Time
	// lostToNobody says that nobody had the role when the host last heard lost.
	lostToNobody bool
	// heldBefore says that the last word before this one was held: the host may hear of the loss of that hold.
	heldBefore bool
	// mailBarred says that no answer since the last not_allowed has said that this session holds the role.
	mailBarred                     bool
	superAt, againHeard, claimWent time.Time
	owesLoss                       bool
	letsOut                        []int
	doneFor                        map[uint64]bool
	lastSaid                       wordAt
	lastHolder                     string
	lastOpen                       bool
	looks                          bool
	lookAt                         time.Time
	stood                          []known
	ownRefusedAt                   time.Time
	hurried                        map[string]time.Time
	claimBy, againAt               time.Time
	besideHold                     time.Time
	// overHeld is an epoch that was over when a claim was answered held under it: while its release waits, a library may leave
	// the claim out while it looks at each heartbeat, until a look from after that answer names another holder or nobody. Then that release is over too.
	overHeld   uint64
	overHeldAt time.Time
	// mayNotCount says that the claim which is owed may count in the row of rule 10 or not.
	mayNotCount bool
	// oldNews says that no call under rights that reach the role has had an answer since the last not_allowed: what was known of the
	// holder before is no news, and brings the host no word and no mail (version 84).
	oldNews   bool
	earlySaid bool
	// stillOut is the number of the last release of an epoch that has come back, while it has no answer. earlyDone is when an older
	// release was answered meanwhile: that says nothing of the later one, unless a look follows at the next heartbeat (rule 8).
	stillOut  int
	earlyDone time.Time
	// deniedAt is when an answer last said not_allowed: the read of rule 11 may go at once then, beside a call that is out.
	deniedAt time.Time
	// counts says that the claim which has no answer yet stands in the row of rule 10, and repeats that the last one that went
	// is a try of it: the row goes by the last try.
	counts, repeats, claimHeard bool
	saidHeld                    time.Time
	// mailRuns says that a call for the mail of the present hold has gone out on this connection, and barredUnder which rights
	// the service has called too narrow for the role, counted from 1.
	mailRuns    bool
	barredUnder int
	narrow      bool
	// givesUp is the epoch that the library releases because the rights no longer reach the role: that release goes on.
	givesUp uint64
	// mustName is who the refusal named that ended the host's wish: the host hears of the loss with that name (K14).
	mustName      string
	again         int
	brought       bool
	mostAt        map[string]time.Time
	still         uint64
	stillAt       time.Time
	spoke, gaveUp int
	beats         time.Duration
	slowLook      bool
	loseForce     bool
	mine          uint64
	lets          uint64
	traced        []string
	wish          wish
	words         []wordAt
	dialed        time.Time
	sent          int
}

func (o *lateOrder) says(format string, args ...any) {
	if o.early != "" && !o.earlySaid {
		o.earlySaid = true
		k := o.known
		o.traced = append(o.traced, fmt.Sprintf("%7.2f !!!! %s (top %d over %t holder %q at %d by %s, wish %t force %t)", time.Since(o.begun).Seconds(), o.early, k.top, k.over, k.holder, k.at, k.by, o.wish.open, o.wish.byForce))
	}
	o.traced = append(o.traced, fmt.Sprintf("%7.2f ", time.Since(o.begun).Seconds())+fmt.Sprintf(format, args...))
}

func (o *lateOrder) sees(format string, args ...any) { o.seen[fmt.Sprintf(format, args...)] = true }

type lateConnection struct {
	*connection
	o *lateOrder
}

func (c lateConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.o.mu.Lock()
	defer c.o.mu.Unlock()
	if verb := strings.Split(subject, ".")[3]; c.o.script != nil && c.o.cannotSend(verb) {
		return nil, errUnsent
	}
	p, err := c.connection.Send(subject, header, body, id)
	if err != nil || strings.Split(subject, ".")[3] == native.HeartbeatVerb {
		return p, err
	}
	return c.o.goes(c.connection), nil
}

func (o *lateOrder) goes(conn *connection) *latePending {
	q := o.last
	switch {
	case q.Verb == native.RoleCallVerbCatchup && o.barredUnder == o.rights+1 && o.early == "" && !o.ended:
		o.early = "a call for mail goes out, and the service has said that these rights don't reach the role"
	case q.Verb == native.RoleCallVerbCatchup && o.oldNews && o.early == "" && !o.ended:
		o.early = "a call for mail goes out, and nothing has said since the rights came back that the session holds the role"
	case q.Verb == native.RoleCallVerbCatchup && q.Epoch == o.known.top && !o.known.over:
		o.mailRuns = true
	case q.Verb == native.RoleCallVerbRelease:
		o.mailRuns = false
	}
	o.count[q.Verb]++
	o.sent++
	o.judgesDue()
	o.judgesPace(q.Verb)
	o.judgesPlace(q.Verb, conn)
	if q.Verb == native.RoleCallVerbRead || q.Verb == native.RoleCallVerbClaim {
		o.lookAt, o.earlyDone, o.wish.found = time.Now(), time.Time{}, time.Time{}
	}
	if q.Verb == native.RoleCallVerbRelease {
		o.letGo[q.Epoch] = time.Now()
		if o.barredUnder == o.rights+1 {
			o.givesUp = q.Epoch
		}
		o.letsOut = append(o.letsOut, o.count[q.Verb])
		o.earlyDone = time.Time{}
		if o.lets, o.releasing = q.Epoch, true; q.Epoch == o.still {
			o.still, o.stillOut = 0, o.count[q.Verb]
		}
	}
	c := &lateCall{q: q, name: fmt.Sprintf("%s %d", q.Verb, o.count[q.Verb]), number: o.count[q.Verb], conn: conn, comes: make(chan struct{}), rights: o.rights, serial: o.sent, beat: q.Verb == native.RoleCallVerbRead && time.Since(o.dialed) > 0 && time.Since(o.dialed)%o.beats == 0}
	if from := o.callFrom[q.Verb]; from.IsZero() || o.callRights != o.rights {
		o.callFrom[q.Verb] = time.Now()
	}
	if o.callRights != o.rights {
		o.callFrom, o.callRights = map[string]time.Time{q.Verb: time.Now()}, o.rights
	}
	c.placeFrom = o.callFrom[q.Verb]
	if o.wish.byForce && !o.wish.served && o.wish.since.Equal(time.Now()) {
		c.beat = false
	}
	if q.Verb == native.RoleCallVerbRead && !c.beat {
		o.lastRead = c.number
	}
	o.keep.goes(c)
	o.known.goes(c)
	switch {
	case q.Verb == native.RoleCallVerbClaim:
		first := o.wish.open && o.wish.goes.IsZero()
		o.judgesClaim(q)
		if o.known.holder == twinKnown && !o.known.either && !first && o.claimHeard {
			o.twinAsked = o.count[q.Verb]
		}
		o.claimWent = time.Now()
		o.repeats, o.claimHeard = !o.claimHeard && o.count[q.Verb] > 1, false
		doubted := !o.checkBy.IsZero() || !o.ownOverAt.IsZero()
		o.checkBy, o.ownOverAt = time.Time{}, time.Time{}
		if !first {
			o.counted = append(o.counted, time.Now())
		}
		o.wish.served = true
		if o.movedAt, o.claimedAt = time.Now(), time.Now(); !o.claimBy.IsZero() || doubted {
			if o.claimBy = (time.Time{}); !first && (!o.mayNotCount || doubted) {
				o.againAt, o.again = time.Now(), o.again+1
				o.counts = true
			} else {
				o.counts = false
			}
		} else if o.repeats && o.counts && !first {
			o.againAt = time.Now()
		} else {
			o.counts = false
		}
	case q.Verb == native.RoleCallVerbRead && o.wish.byForce && !c.beat:
		o.wish.served, o.movedAt = true, time.Now()
	case q.Verb == native.RoleCallVerbRelease && o.early == "" && o.wanted && o.barredUnder != o.rights+1 && q.Epoch != o.givesUp && o.known.holder == mineKnown && !o.known.over && slices.ContainsFunc(o.words[o.saidBefore:], func(w wordAt) bool { return w.kind == nativeclient.WordHeld }) && o.lastWord(0) == nativeclient.WordHeld:
		o.early = "the library releases a role that the host wants and believes to hold"
	}
	how := quick
	if n := o.calls.IntN(20); !o.flows {
		switch {
		case n < 7:
			how = answerIsSlow
		case n < 11:
			how = requestIsSlow
		case n < 12:
			how = isLost
		case n < 13 && (q.Verb == native.RoleCallVerbClaim || o.calls.IntN(3) == 0):
			how = isToldToWait
		case n < 14 && (q.Verb == native.RoleCallVerbClaim || o.calls.IntN(3) == 0):
			how = isToldLate
		}
	}
	if how == isToldToWait || how == isToldLate {
		c.wait = []time.Duration{12 * time.Second, 2 * time.Minute, 30 * time.Minute}[o.calls.IntN(3)]
	}
	if o.sent > mostCalls {
		return o.waitsFor(c)
	}
	if o.script != nil {
		return o.scripted(c)
	}
	if o.slowLook && q.Verb == native.RoleCallVerbRead {
		how = requestIsSlow
	}
	if o.loseForce {
		switch {
		case q.Verb == native.RoleCallVerbClaim:
			how = isLost
		case q.Verb == native.RoleCallVerbRead && o.count[native.RoleCallVerbClaim] > 1:
			how = answerIsSlow
		}
	}
	c.fate = how
	kind := ""
	if q.Verb == native.RoleCallVerbClaim && q.claim.Mode == native.RoleClaimModeHard {
		if kind = " by force"; q.claim.IfEpoch != nil {
			kind = fmt.Sprintf(" by force over %d", *q.claim.IfEpoch)
		}
	}
	o.says("%s goes%s%s", c.name, kind, []string{"", ", its answer is slow", ", its request is slow", " and is lost", ", and is told to wait", ", and is told to wait, slowly"}[how])
	switch how {
	case quick:
		time.AfterFunc(lag, func() { o.with(func() { o.serves(c); o.answers(c) }) })
	case answerIsSlow:
		o.held = append(o.held, c)
		time.AfterFunc(lag, func() { o.with(func() { o.serves(c) }) })
	case requestIsSlow:
		o.held = append(o.held, c)
	case isToldLate:
		c.raw, c.served = unavailable(q.Verb, c.wait), true
		o.held = append(o.held, c)
	case isToldToWait:
		c.raw, c.served = unavailable(q.Verb, c.wait), true
		time.AfterFunc(2*lag, func() { o.with(func() { o.answers(c) }) })
	}
	return o.waitsFor(c)
}

func (o *lateOrder) waitsFor(c *lateCall) *latePending {
	o.open = append(o.open, c)
	return &latePending{c: c, o: o}
}

func (o *lateOrder) with(do func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	do()
}

func (o *lateOrder) serves(c *lateCall) {
	if c.served {
		return
	}
	if time.Since(c.q.At) > o.atMost {
		o.says("  %s never arrives", c.name)
		o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
		return
	}
	c.served = true
	if late := time.Since(c.q.At); late > 5*time.Second {
		o.sees("a %s arrives after its five seconds", c.q.Verb)
	}
	switch now := time.Now(); {
	case c.blocked:
		c.raw = claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: twinProcess, HolderState: native.HolderLive}})
	case c.q.Verb == native.RoleCallVerbClaim && now.Before(o.ownNameTill):
		o.sees("a claim is refused in the session's own name")
		c.raw = claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: myProcess, HolderState: native.HolderLive}})
	case c.q.Verb == native.RoleCallVerbRead && now.Before(o.oldLookTill):
		o.sees("a read gets an old answer")
		c.raw = o.oldLook
	default:
		o.r.svc.with(func() {
			if c.anew {
				delete(o.r.svc.leases, c.q.Role)
			}
			if c.raw = o.r.svc.serve(c.q); c.stolen {
				o.r.svc.grant(c.q.Role, mySession, twinProcess)
			}
		})
	}
	if a, err := native.DecodeRoleClaimAnswer(c.raw); c.nameless && err == nil && a.Holder != nil {
		a.Holder = nil
		c.raw = claimAnswer(a)
	}
	o.says("  %s is served: %s", c.name, c.raw)
}

// wish is what the host asked for last. Only a definite answer to a call that went out for it ends it (rule 4).
type wish struct {
	held, served  bool
	open, byForce bool
	// told says that the host has heard held since its word, by the answer to a call from before it: the wish still waits for its
	// own answer, and a library may let it rest.
	told   bool
	blind  bool
	nobody time.Time
	// found is when a read first found nobody for a claim by force that has not gone out yet.
	found time.Time
	// mayEnd says that a claim by force with an epoch is overtaken by a newer holder: the wish may end with that word, or
	// the same request goes again and is refused.
	mayEnd bool
	// looked is the epoch that the last read before a claim by force gave, whether it named a holder or nobody.
	looked uint64
	// readMine says that a read of the time since a word to claim by force names this session and process: with the word
	// "held" the wish ends, also if the claim has gone out already.
	readMine bool
	asks     bool
	asksTill time.Time
	epoch    uint64
	tries    int
	// denied says that the rights did not reach the role since the word: once they do, the wish goes on softly, and a read that
	// names another holder may end it with that word.
	denied bool
	// goesOn says that the wish may have ended with a word on the holder, or goes on by force over that holder.
	goesOn bool
	// looks says that a refusal in the name of another process of the session came after the library had learned of a newer
	// holder: one read decides, or the next claim.
	looks bool
	// givenUp is when the claim was refused while its holder gives the role up: the host hears pending (version 86).
	givenUp time.Time
	// lookedFirst is the first epoch that a look has given: the claim may name it at each try, or the newest.
	lookedFirst uint64
	after       int
	since       time.Time
	first       int
	goes        time.Time
}

// looks1 notes the epoch that a look has given before the claim by force went.
// named is the epoch that a claim by force names, or will name once its wait is over.
func (w *wish) named() uint64 {
	if w.epoch != 0 || !w.byForce {
		return w.epoch
	}
	return w.lookedFirst
}

func (w *wish) looks1(epoch uint64) {
	if w.looked = epoch; w.lookedFirst == 0 {
		w.lookedFirst = epoch
	}
}

func (o *lateOrder) wants(byForce bool) {
	if o.waits(native.RoleCallVerbClaim) > 0 {
		o.sees("the host claims (by force %t) while a claim has to wait", byForce)
	}
	o.movedAt, o.claimedAt, o.claimBy, o.owesLoss = time.Now(), time.Now(), time.Time{}, false
	o.twinRow, o.twinAsked, o.twinLast, o.twinOn = 0, 0, time.Time{}, false
	if len(o.letsOut) == 0 {
		o.releasing = false
	}
	o.named, o.namedAt = "", time.Time{}
	o.wanted, o.wish = true, wish{open: true, byForce: byForce, since: time.Now(), after: o.sent, first: o.count[native.RoleCallVerbClaim] + 1}
	o.keep.claims(o.sent, byForce)
}

// waits says how long the service still has to wait for a call of the verb, by its own word.
// waits is how long no such call may go, and mayWait how long none has to, with the random quarter of a named wait (rule 5).
func (o *lateOrder) waits(verb string) time.Duration   { return time.Until(o.heldAt[verb]) }
func (o *lateOrder) mayWait(verb string) time.Duration { return time.Until(o.mostAt[verb]) }

// claimMayWait says that a claim was told to wait, and that none has gone out since.
func (o *lateOrder) claimMayWait() bool {
	calls := o.callsAt[native.RoleCallVerbClaim]
	return o.mayWait(native.RoleCallVerbClaim) > 0 && (len(calls) == 0 || !calls[len(calls)-1].After(o.claimWaitsAt))
}

const (
	mostPause = 100 * time.Second
	mostDoubt = 8 * time.Second
)

// owesClaim notes that an answer has said "claim again" in one of its three forms, and when the claim has to go: at once
// after a quiet minute, and else with the pauses of rule 10.
// pauses are those of rule 10, by how many claims after such an answer count.
var pauses = []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second}

// rowPause is the longest pause of rule 10 that the next claim after such an answer may have. A quiet minute ends the row, as
// it stands when the first such answer since the last claim comes.
func (o *lateOrder) rowPause() time.Duration {
	if time.Since(o.againAt) >= time.Minute {
		o.again = 0
	}
	count := 0
	for _, at := range o.counted {
		if time.Since(at) < time.Minute {
			count++
		}
	}
	return pauses[min(max(o.again, count), len(pauses)-1)]
}

// owesClaim begins the pause of rule 10. It runs from the first answer since the last claim after which another one counts:
// a later one doesn't begin it anew.
func (o *lateOrder) owesClaim() {
	o.mayNotCount = false
	if !o.claimBy.IsZero() {
		return
	}
	if o.againHeard.Before(o.claimWent) || o.claimWent.IsZero() {
		o.againHeard = time.Now()
	}
	if !o.wanted {
		return
	}
	pause := o.rowPause()
	if o.lastWord(o.saidBefore) == nativeclient.WordPending || o.known.holder == twinKnown {
		pause = time.Minute
	}
	if !o.wish.goes.IsZero() && time.Since(o.wish.goes) < time.Minute {
		pause = max(pause, pauses[min(o.again+1, len(pauses)-1)])
	}
	o.claimBy = time.Now().Add(pause*5/4 + 1500*time.Millisecond)
	for _, x := range o.open {
		if x.q.Verb == native.RoleCallVerbRead || x.q.Verb == native.RoleCallVerbRelease {
			o.claimBy = latest(o.claimBy, x.q.At.Add(6500*time.Millisecond))
		}
	}
}

// isOther says whether the library knows of another session that holds the role.
func (k known) isOther() bool {
	return k.over && !slices.Contains([]string{nobodyKnown, againKnown, twinKnown, mineKnown, ""}, k.holder)
}

// judgesDue judges what has not happened: an open wish and a pending role always have a call to come, and the host
// hears of a holder that the library was told of.
func (o *lateOrder) judgesDue() {
	if o.wish.asks && time.Now().After(o.wish.asksTill) {
		o.wish.open, o.wish.asks = false, false
	}
	last, since := o.lastWord(o.saidBefore), func(at time.Time) time.Duration {
		for _, x := range []time.Time{o.mostAt[native.RoleCallVerbClaim], o.mostAt[native.RoleCallVerbRead], o.mostAt[native.RoleCallVerbRelease], o.dialed} {
			if x.After(at) {
				at = x
			}
		}
		return time.Since(latest(at, o.rightsAt))
	}
	if o.narrow {
		return
	}
	if from := latest(latest(latest(o.mostAt[native.RoleCallVerbClaim], o.mostAt[native.RoleCallVerbRead]), o.mostAt[native.RoleCallVerbRelease]), latest(o.dialed, o.rightsAt)); !o.ended && o.wanted {
		if wrong := o.keep.due(from); wrong != "" && o.ends == "" {
			o.ends = wrong
			o.sees("%s", wrong)
			if o.early == "" {
				o.early = wrong
			}
		}
	}
	told := o.known.top != 0 && (o.known.isOther() || o.known.over && (o.known.holder == "" || o.known.superseded))
	if at := latest(latest(o.readOwed, o.mostAt[native.RoleCallVerbRead]), latest(o.dialed, o.rightsAt)); o.early == "" && !o.ended && !o.readOwed.IsZero() && (o.lookAt.Before(o.readOwed) && time.Since(at) > 15*time.Second || time.Since(latest(at, o.lookAt)) > mostPause) {
		o.early = "a superseded for the epoch that the library held has brought no read"
	}
	if o.early == "" && !o.ended && o.wanted && last == nativeclient.WordHeld && o.lastSaid.kind == last && o.wish.open && o.known.over && o.known.holder == nobodyKnown && o.known.at == o.known.top && o.known.top > o.heldTop && !o.known.released && !o.known.either &&
		o.barredUnder != o.rights+1 && o.waits(native.RoleCallVerbClaim) > 0 && !o.saysFree.Before(o.claimWaitsAt) && time.Since(latest(o.saysFree, o.rightsAt)) > 10*time.Second {
		o.early = "nobody has the role, the claim waits for a time that the service named, and the host still believes in its hold"
	}
	if o.early == "" && !o.ended && o.looks && o.wanted && !(o.lastSaid.kind == nativeclient.WordLost && o.lastSaid.at.Equal(time.Now())) && (o.wish.open || last == nativeclient.WordHeld || last == nativeclient.WordPending || time.Since(o.claimedAt) < 12*time.Minute-2*o.beats) && o.mayWait(native.RoleCallVerbRead) <= 0 && time.Since(latest(latest(latest(o.lookAt, o.wish.since), latest(o.dialed, o.rightsAt)), o.mostAt[native.RoleCallVerbRead])) > 2*o.beats+15*time.Second {
		o.early = "for two heartbeats no look goes out for the role"
	}
	if o.early == "" && !o.ended && o.looks && !o.earlyDone.IsZero() && o.mayWait(native.RoleCallVerbRead) <= 0 && o.mayWait(native.RoleCallVerbRelease) <= 0 && since(o.earlyDone) > o.beats+15*time.Second {
		o.early = "an older release is answered, the one for the epoch that came back is not, and no look follows"
	}
	switch {
	case o.early != "" || o.ended || !o.wanted && o.still == 0 || o.releasing:
	case o.wish.open && !o.wish.told && since(o.movedAt) > mostPause:
		o.early = "the host's wish is open, and for a hundred seconds nothing goes out for it"
	case !o.claimBy.IsZero() && !(o.overHeld == o.known.top && o.mayWait(native.RoleCallVerbRelease) > 0 && time.Since(latest(o.lookAt, o.overHeldAt)) < mostPause) && !o.wish.byForce && !o.wish.asks && (o.wish.open || last == nativeclient.WordHeld) && since(latest(o.claimBy, o.rightsAt.Add(6500*time.Millisecond))) > 0:
		o.early = "the service has said that the role is to be claimed again, and no claim goes in its time"
	case o.wish.open && o.wish.byForce && !o.wish.found.IsZero() && !(last == nativeclient.WordHeld && o.known.isMine()) && o.claimedAt.Before(o.wish.found) && (o.claimHeard || since(o.claimedAt) > 40*time.Second) && o.mayWait(native.RoleCallVerbClaim) <= 0 && since(latest(o.wish.found, o.rightsAt)) > mostDoubt:
		o.early = "a read has found nobody, and no claim by force goes out"
	case !o.checkBy.IsZero() && o.known.isMine() && o.mayWait(native.RoleCallVerbClaim) <= 0 && since(o.checkBy) > 0:
		o.early = "a read has named a lower epoch than the one of the hold, and no claim asks whether the hold stands"
	case last == nativeclient.WordHeld && o.known.isMine() && !o.known.either && !o.mailRuns && !o.mailBarred && o.barredUnder != o.rights+1 && o.mayWait(native.RoleCallVerbCatchup) <= 0 && since(latest(latest(o.turned, o.wish.since), latest(o.rightsAt, o.saidHeld))) > mostDoubt:
		o.early = "the host holds the role, and no call for its mail goes out"
	case o.wish.open && !o.wish.givenUp.IsZero() && last != nativeclient.WordPending && !o.wish.byForce && time.Since(o.wish.givenUp) > 10*time.Second && time.Since(o.lastSaid.at) > 10*time.Second:
		o.early = "a claim was refused while its holder gives the role up, and the host has not heard that it is pending"
	case last == nativeclient.WordPending && !(o.wish.open && o.wish.byForce) && since(latest(o.claimedAt, o.lastSaid.at)) > mostPause:
		o.early = "the role is pending, and for a hundred seconds no claim goes out"
	case o.known.holder == mineKnown && !o.known.over && last != nativeclient.WordHeld && since(latest(o.turned, o.wish.since)) > mostDoubt && since(o.ownRefusedAt) > mostPause:
		o.early = "the library was told by the answer to " + o.known.by + " that the session holds the role, and it neither says held nor gives it back"
	case o.still != 0 && since(o.stillAt) > mostDoubt:
		o.early = fmt.Sprintf("the service still names the session with %d, which is over, and the library does not release it", o.still)
	case last == nativeclient.WordHeld && o.lastSaid.kind == last && told && !o.known.either && since(o.turned) > mostDoubt && since(o.wish.since) > mostDoubt:
		o.early = "the library was told by the answer to " + o.known.by + " that its epoch is over, and the host still has no other word than held"
	}
}

func (o *lateOrder) lastWord(from int) nativeclient.WordKind {
	last := nativeclient.WordKind("nothing")
	for _, w := range o.words[from:] {
		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves && w.kind != nativeclient.WordNotAllowed {
			last = w.kind
		}
	}
	return last
}

// shortest is the first pause of rules 5 and 10, less what a stand-in's own times can take from it.
const shortest = 4900 * time.Millisecond

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// judgesPace judges how often a call goes out: nothing goes round without a pause (rules 5 and 10).
func (o *lateOrder) judgesPace(verb string) {
	since := func(all []time.Time) int {
		return len(slices.DeleteFunc(slices.Clone(all), func(at time.Time) bool { return time.Since(at) > 10*time.Second }))
	}
	before := time.Time{}
	if all := o.callsAt[verb]; len(all) > 0 {
		before = all[len(all)-1]
	}
	if news := latest(latest(o.turned, o.dialed), latest(o.rightsAt, o.newsAt)); o.early == "" && !o.ended && (verb == native.RoleCallVerbClaim || verb == native.RoleCallVerbRead && time.Since(o.deniedAt) > shortest) && time.Since(before) < shortest && news.Before(before) && (len(o.spokeAt) == 0 || o.spokeAt[len(o.spokeAt)-1].Before(before)) {
		again := verb == native.RoleCallVerbClaim || o.wish.open && o.wish.byForce && !o.wish.nobody.IsZero()
		if !again || time.Since(o.hurried[verb]) < time.Minute {
			o.early = "a " + verb + " goes again at once, and nothing new has come since the last one went"
		}
		o.hurried[verb] = time.Now()
	}
	o.callsAt[verb] = append(o.callsAt[verb], time.Now())
	if n := since(o.callsAt[verb]); o.early == "" && !(o.ended && verb == native.RoleCallVerbRead) && n > 10+3*since(o.spokeAt) {
		o.early = "calls of " + verb + " go out without a pause"
	}
}

// hurriesTwin says whether a claim goes at the news that another process of the session has the role, or less than five
// seconds after that and after the claim before it (K2). The first claim for a word of the host may go at once.
func (o *lateOrder) hurriesTwin(byForce bool) bool {
	all := o.callsAt[native.RoleCallVerbClaim]
	if len(all) < 2 || o.wish.open && (!o.wish.served || o.wish.goes.IsZero() || byForce && !o.wish.byForce) {
		return false
	}
	before := all[len(all)-2]
	if news := latest(o.ownRefusedAt, latest(o.dialed, o.rightsAt)); !news.Before(before) {
		return false
	}
	if !o.claimHeard && time.Since(before) >= shortest {
		return false
	}
	at := time.Since(o.twinAt)
	due := pauses[min(o.twinRow+1, len(pauses)-1)] * 98 / 100
	return at < 100*time.Millisecond && time.Since(before) < due || at < shortest && time.Since(before) < shortest
}

// hurriesAgain says whether a claim goes before the wait of K2 that grows while the role is pending, or pending again within
// a minute. It runs from the claim before, once that one has an answer: its repeats have rule 5's pauses.
func (o *lateOrder) hurriesAgain(byForce bool) bool {
	all := o.callsAt[native.RoleCallVerbClaim]
	if len(all) < 2 || !o.claimHeard || o.twinRow < 1 || o.callFrom[native.RoleCallVerbClaim].Before(time.Now()) || o.wish.open && (!o.wish.served || o.wish.goes.IsZero() || byForce && !o.wish.byForce) {
		return false
	}
	before := all[len(all)-2]
	return latest(o.ownRefusedAt, latest(o.dialed, o.rightsAt)).Before(before) && time.Since(before) < pauses[min(o.twinRow+1, len(pauses)-1)]*98/100
}

// hearsTwin counts K2's waits: a claim that went for a pending role after its wait has had one, if it is refused in the name of
// the other process, or if the role is pending again within a minute. A new wish of the host begins them anew, and a read that
// says "nobody" does not.
func (o *lateOrder) hearsTwin(c *lateCall, was known) {
	isTwin, wasTwin := o.known.holder == twinKnown && !o.known.either, was.holder == twinKnown && !was.either
	a, err := native.DecodeRoleClaimAnswer(c.raw)
	if o.known.isMine() || o.known.isOther() {
		o.twinOn = false
	}
	switch {
	case isTwin && !wasTwin && (o.twinOn || !o.twinLast.IsZero() && time.Since(o.twinLast) < time.Minute):
		if o.twinAsked > 0 {
			o.twinRow, o.twinAsked = o.twinRow+1, 0
		}
	case isTwin && !wasTwin:
		o.twinRow, o.twinAsked = 0, 0
	case !isTwin && wasTwin:
		o.twinOn, o.twinLast = c.q.Verb == native.RoleCallVerbRead && o.known.holder == nobodyKnown, time.Now()
	case isTwin && c.q.Verb == native.RoleCallVerbClaim && c.number == o.twinAsked && o.isLast(c) && err == nil && a.Result == native.RoleClaimResultRefused && lateHolder(a.Holder) == twinKnown:
		o.twinRow, o.twinAsked = o.twinRow+1, 0
	}
}

// hearsName notes the holder that a read has named since the host's last word, under the present rights.
func (o *lateOrder) hearsName(c *lateCall) {
	switch {
	case c.q.Verb != native.RoleCallVerbRead || c.rights != o.rights || c.serial <= o.wish.after || !o.isLast(c) || namedWait(c.raw) > 0:
	case !o.known.isOther() || o.known.either || o.known.holder == unseenKnown || yields(holderOf(c)):
		o.named, o.namedAt = "", time.Time{}
	case o.named != o.known.holder:
		o.named, o.namedAt = o.known.holder, time.Now()
	}
}

// unnamed says that the host has not heard of the holder that a read has named since its last word, though no claim is out.
func (o *lateOrder) unnamed() bool {
	if o.named == "" || o.named != o.known.holder || o.wish.byForce && !(o.wish.epoch != 0 && o.known.top > o.wish.epoch) || o.barredUnder == o.rights+1 || time.Since(o.namedAt) < 10*time.Second || !o.claimHeard && o.mayWait(native.RoleCallVerbClaim) <= 0 {
		return false
	}
	for _, w := range wordsOf(o.r, reviewer, nativeclient.WordLost) {
		if !w.At.Before(o.wish.since) {
			return false
		}
	}
	return true
}

func (o *lateOrder) spokeNow() bool {
	return len(o.spokeAt) > 0 && o.spokeAt[len(o.spokeAt)-1].Equal(time.Now())
}

// judgesPlace judges whether a call on the holder may go out beside what is open: one at a time, each for 5 seconds at
// most (rule 2), and none before a wait is over that the service named for its kind (rule 5).
func (o *lateOrder) judgesPlace(verb string, conn *connection) {
	onHolder := func(verb string) bool {
		return verb == native.RoleCallVerbClaim || verb == native.RoleCallVerbRead || verb == native.RoleCallVerbRelease
	}
	if o.early != "" || !onHolder(verb) {
		return
	}
	if verb != native.RoleCallVerbClaim && o.waits(verb) > 0 && !(o.ended && verb == native.RoleCallVerbRelease) {
		o.early = "a " + verb + " goes out before the wait is over that the service named"
		return
	}
	if o.ended || verb == native.RoleCallVerbRead && (o.known.superseded && time.Since(o.superAt) < 5*time.Second || time.Since(o.deniedAt) < 5*time.Second) {
		for _, x := range o.open {
			x.leftOut = x.leftOut || x.q.Verb == native.RoleCallVerbRead
		}
		return
	}
	if from := o.callFrom[verb]; !from.IsZero() && o.callRights == o.rights {
		// A later try of a call goes beside whatever has the place by then, or waits for it: both are right.
		return
	}
	for _, x := range o.open {
		if onHolder(x.q.Verb) && !x.settled && !x.leftOut && x.conn == conn && x.rights == o.rights && time.Since(x.placeFrom) < 5*time.Second-time.Millisecond {
			o.early = "a " + verb + " goes out beside a " + x.q.Verb + " that has not had its five seconds"
			return
		}
	}
}

// judgesClaim judges a claim as it goes out.
func (o *lateOrder) judgesClaim(q request) {
	last := o.lastWord(0)
	byForce := q.claim.Mode == native.RoleClaimModeHard
	switch {
	case o.early != "":
	case o.ended:
		o.early = "a claim goes out after the host has ended the program"
	case !o.wanted && !o.spokeNow():
		o.early = "a claim goes out, and the host has given the role up"
	case len(o.letsOut) > 0 && !o.spokeNow() && o.lets == o.known.top && !o.known.over:
		o.early = "a claim goes out while a release has no answer"
	case o.owesLoss && !o.wish.open:
		o.early = "the library claims by itself after superseded, and the host has not heard of the loss"
	case o.again > 0 && !o.claimBy.IsZero() && time.Since(o.againHeard) < pauses[min(o.again, len(pauses)-1)]*98/100 && !(o.wish.open && o.wish.goes.IsZero()) && latest(o.dialed, o.rightsAt).Before(o.againHeard):
		o.early = fmt.Sprintf("a claim goes again before its pause, and %d after a claim again are less than a minute old", o.again)
	case o.again > 0 && o.claimBy.IsZero() && !o.ownOverAt.IsZero() && time.Since(o.ownOverAt) < pauses[min(o.again, len(pauses)-1)]*98/100 && !(o.wish.open && o.wish.goes.IsZero()) && latest(o.dialed, o.rightsAt).Before(o.ownOverAt):
		o.early = fmt.Sprintf("a claim goes before its pause after a read of an epoch that is over, and %d claims stand in the row of rule 10", o.again)
	case o.again > 0 && !o.checkBy.IsZero() && o.known.isMine() && time.Since(o.doubtAt) < pauses[min(o.again, len(pauses)-1)]*98/100 && !(o.wish.open && o.wish.goes.IsZero()) && latest(o.dialed, o.rightsAt).Before(o.doubtAt):
		o.early = fmt.Sprintf("a claim for a hold in doubt goes before its pause, and %d claims stand in the row of rule 10", o.again)
	case !o.besideHold.IsZero() && !o.wish.open && o.known.isMine() && !latest(latest(o.dialed, o.rightsAt), o.newsAt).After(o.besideHold) && time.Since(o.rightsAt) > 13*time.Minute:
		o.early = "the library claims by itself beside its hold, and only a refusal in its own name has come"
	case o.waits(native.RoleCallVerbClaim) > 0:
		o.early = "a claim goes out before the wait is over that the service named"
	case !o.wish.open && o.known.isOther() && !(byForce && o.wish.goesOn) && !(yields(o.lastNamed) || o.sawYield.After(o.refusedAt)):
		o.early = "the library claims by itself, and it was told that another session holds the role"
	case byForce && o.wish.looked != 0 && o.wish.epoch == 0 && !o.known.either && !((o.known.isOther() || o.known.holder == twinKnown) && o.known.top > o.wish.looked) && (q.claim.IfEpoch == nil || *q.claim.IfEpoch != o.wish.looked && *q.claim.IfEpoch != o.wish.lookedFirst):
		o.early = fmt.Sprintf("a claim by force does not name the epoch %d that the look before it gave", o.wish.looked)
	case byForce && q.claim.IfEpoch == nil && (o.wish.nobody.IsZero() || time.Since(o.wish.nobody) > time.Second):
		o.early = "a claim by force without an epoch does not go at once after a read that found nobody"
	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0 && *q.claim.IfEpoch != o.wish.epoch && !(o.claimHeard && *q.claim.IfEpoch == o.known.top):
		o.early = "a claim by force names another epoch at its next try"
	case o.wish.open && o.wish.asks && !byForce:
		o.early = "a claim goes out after an overtaken held, and the library has not asked who holds the role"
	case o.known.holder == twinKnown && !o.known.either && o.hurriesTwin(byForce):
		o.early = "a claim goes at once, and another process of the session has the role"
	case o.known.holder == twinKnown && !o.known.either && o.hurriesAgain(byForce):
		o.early = fmt.Sprintf("a claim for a pending role goes before its wait, which has grown %d times", o.twinRow)
	case byForce && o.wish.goesOn && o.wanted:
	case byForce && !(o.wanted && o.wish.byForce):
		o.early = "a claim by force goes out, and the host's last word is another one"
	case !o.wish.open && last == nativeclient.WordLost && !o.wish.held && !o.keep.open:
		o.early = "the library claims by itself after the host heard that the role is lost"
	case byForce && q.claim.IfEpoch == nil && o.known.top != 0 && o.known.holder != nobodyKnown:
		o.early = fmt.Sprintf("a claim by force names no epoch, and the library knows of %d and its holder", o.known.top)
	}
	if byForce {
		if q.claim.IfEpoch != nil {
			o.wish.epoch = *q.claim.IfEpoch
		}
		o.sees("a claim by force goes with an epoch: %t", q.claim.IfEpoch != nil)
	}
	if o.wish.open && (byForce == o.wish.byForce || o.wish.goes.IsZero() && (!o.wish.byForce || o.known.holder == nobodyKnown || o.known.holder == againKnown)) {
		o.wish.goes = time.Now()
		o.wish.blind = byForce && q.claim.IfEpoch == nil
	}
}

// endsWish takes in what an answer that reached the library says to the host's last wish.
// mayFree says whether a try of a release of this epoch has no answer: it can free the role still, and a read that names the
// session with that epoch ends no wish.
func (o *lateOrder) mayFree(epoch uint64) bool { return len(o.letsOut) > 0 && o.lets == epoch }

// yields says whether a soft claim still wins against this holder: he is not live, has handed the role back, or is the last
// session of this program (version 85, section 2).
func yields(h *native.RoleLeaseHolder) bool {
	return h != nil && (h.HolderState != native.HolderLive || h.HandedBack || h.Session == lastSession)
}

// holderOf is the holder that an answer names.
func holderOf(c *lateCall) *native.RoleLeaseHolder {
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil {
		return a.Holder
	}
	if a, err := native.DecodeRoleClaimAnswer(c.raw); c.q.Verb == native.RoleCallVerbClaim && err == nil {
		return a.Holder
	}
	return nil
}

func (o *lateOrder) endsWish(c *lateCall, isLast bool, was known) {
	switch {
	case !o.wish.open || c.serial <= o.wish.after:
	case c.q.Verb == native.RoleCallVerbClaim && c.number >= o.wish.first && (!o.wish.byForce || c.q.claim.Mode == native.RoleClaimModeHard || !o.wish.goes.IsZero() && !c.q.At.Before(o.wish.goes)):
		a, err := native.DecodeRoleClaimAnswer(c.raw)
		if err != nil {
			o.t.Fatal(err)
		}
		if a.Reason == native.RoleClaimRefusalNotAllowed {
			o.wish.denied = true
			return
		}
		won := a.Result == native.RoleClaimResultHeld
		stands := won && (a.HolderEpoch > was.top || a.HolderEpoch == was.top && !was.over)
		if won && !stands {
			switch {
			case (a.HolderEpoch == was.top || c.knew == was.top) && !c.q.At.Before(was.since):
				return
			case o.known.holder == nobodyKnown, o.known.holder == againKnown, o.known.holder == twinKnown, o.known.holder == "":
				o.sees("a held for the wish is overtaken, and the holder is %q", o.known.holder)
				if o.wish.byForce = false; o.known.holder == "" && o.still != a.HolderEpoch {
					o.wish.asks, o.wish.asksTill = true, time.Now().Add(6*time.Second)
				}
				return
			}
			if yields(o.lastNamed) {
				o.sees("a held for the wish is overtaken, and a soft claim still wins against the holder")
				o.wish.byForce = false
				return
			}
			o.sees("a held for the wish is overtaken, and another session holds the role")
		}
		if byForce := c.q.claim.Mode == native.RoleClaimModeHard; !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && (yields(a.Holder) || byForce && a.Holder == nil) && refusedFor(a.Holder) != twinKnown {
			switch {
			case byForce:
				o.sees("a claim by force is refused in the name of a holder against whom a soft claim still wins")
				o.wish.byForce = false
				return
			case a.Holder.HandedBack && a.Holder.HolderState == native.HolderLive:
				o.sees("a soft claim is refused while its holder gives the role up")
				if o.wish.givenUp.IsZero() {
					o.wish.givenUp = time.Now()
				}
				return
			}
		}
		overtaken := !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && lateHolder(a.Holder) != mineKnown && c.knew < o.known.top && o.known.holder != refusedFor(a.Holder)
		if overtaken && o.known.isOther() && yields(o.lastNamed) {
			o.wish.byForce = false
			return
		}
		if overtaken && o.known.isOther() {
			o.sees("a refusal for the wish names another holder than the newer one that the library has learned since, another process %t", lateHolder(a.Holder) == twinKnown)
			if o.newsAt = time.Now(); lateHolder(a.Holder) == twinKnown {
				o.wish.byForce, o.wish.looks = false, true
				return
			}
			o.mayName, o.mayNameAt = refusedFor(a.Holder), o.known.top
		}
		if !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && lateHolder(a.Holder) != mineKnown && (lateHolder(a.Holder) != twinKnown || overtaken) && o.known.holder != refusedFor(a.Holder) {
			o.sees("a refusal for the wish does not say who holds the role, and the holder is %q", o.known.holder)
			switch o.known.holder {
			case nobodyKnown, againKnown, twinKnown:
				o.wish.byForce = false
				return
			case "":
				o.wish.byForce, o.wish.asks, o.wish.asksTill = false, true, time.Now().Add(6*time.Second)
				return
			}
		}
		o.wish.mayEnd = o.wish.mayEnd || !won && lateHolder(a.Holder) == twinKnown
		if won || a.Result == native.RoleClaimResultRefused && isLast && lateHolder(a.Holder) != twinKnown && lateHolder(a.Holder) != mineKnown {
			o.wish.open, o.wish.held = false, stands || o.known.isMine()
			if o.mustName = ""; !won && refusedFor(a.Holder) == o.known.holder && o.known.isOther() && o.known.holder != unseenKnown {
				o.mustName = o.known.holder
			}
		}
	case c.q.Verb == native.RoleCallVerbRead && !o.wish.byForce && !o.wish.asks:
		a, err := native.DecodeRoleLeaseRead(c.raw)
		if err == nil && a.Result != native.LeaseResultUnavailable && o.wish.looks {
			o.wish.looks = false
			if o.known.isOther() && !yields(a.Holder) {
				o.wish.open = false
				return
			}
		}
		if err == nil && o.known.isOther() && lateHolder(a.Holder) == o.known.holder && yields(a.Holder) {
			o.sees("a read names a holder against whom the host's soft claim still wins")
			return
		}
		if err == nil && o.known.isOther() && lateHolder(a.Holder) == o.known.holder && o.claimMayWait() {
			o.sees("a read names another session while the host's soft claim waits for a named time")
			o.wish.open, o.wish.held = false, false
			return
		}
		if err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			if o.mayFree(a.HolderEpoch) {
				o.sees("a read after the host's soft claim names the session itself, and a release of that epoch has no answer")
				return
			}
			o.sees("a read after the host's soft claim names the session itself")
			o.wish.open, o.wish.held = false, true
		}
	case c.q.Verb == native.RoleCallVerbRead && (o.wish.byForce || o.wish.asks):
		a, err := native.DecodeRoleLeaseRead(c.raw)
		switch {
		case err != nil:
			o.t.Fatal(err)
		case a.Result == native.LeaseResultUnavailable:
			return
		case o.wish.asks:
			o.wish.asks = false
			if o.known.over && o.known.holder != nobodyKnown && o.known.holder != againKnown && o.known.holder != twinKnown && o.known.holder != "" {
				o.wish.open = false
			}
			return
		case lateHolder(a.Holder) == nobodyKnown:
			if a.HolderEpoch != 0 && a.HolderEpoch < was.top && !was.lowers(c, a.HolderEpoch) || a.HolderEpoch == 0 && c.knew != was.top {
				return
			}
			if !isLast {
				o.wish.mayEnd = true
				return
			}
			if o.wish.goes.IsZero() {
				o.wish.looks1(a.HolderEpoch)
			}
			if a.HolderEpoch == 0 {
				o.wish.nobody = time.Now()
			}
			if o.wish.found.IsZero() {
				o.wish.found = time.Now()
			}
			return
		case a.HolderEpoch < was.top && (!was.lowers(c, a.HolderEpoch) || lateHolder(a.Holder) == mineKnown), a.HolderEpoch == was.top && was.over && lateHolder(a.Holder) == mineKnown:
			return
		}
		if o.wish.goes.IsZero() {
			o.wish.looks1(a.HolderEpoch)
		}
		mine := lateHolder(a.Holder) == mineKnown && !o.mayFree(a.HolderEpoch)
		o.wish.readMine = mine
		switch waited := o.wish.goes.IsZero() || o.claimMayWait() || o.wish.blind; {
		case o.known.isOther() && yields(a.Holder) && (o.wish.epoch != 0 && a.HolderEpoch > o.wish.epoch || o.wish.epoch == 0 && (o.wish.blind || !o.wish.nobody.IsZero() && waited)):
			o.sees("a read names a holder against whom a soft claim still wins, and the claim by force does not")
			o.wish.byForce = false
		case mine && o.wish.goes.IsZero() && !c.beat:
			o.sees("the read before a claim by force names the session itself")
			o.wish.open, o.wish.held = false, true
		case o.wish.named() != 0 && a.HolderEpoch > o.wish.named() && o.known.isOther() && o.claimMayWait():
			o.sees("a read names another session with a higher epoch while a claim by force waits for a named time")
			o.wish.open, o.wish.held = false, false
		case o.wish.named() != 0 && a.HolderEpoch > o.wish.named() && o.known.holder == twinKnown && o.claimMayWait():
			o.sees("a read names another process of the session with a higher epoch while a claim by force waits for a named time")
			o.wish.byForce = false
		case !mine && (o.wish.blind || !o.wish.nobody.IsZero() && waited) && o.known.isOther():
			o.sees("a read names another holder while a claim by force without an epoch waits or has no answer")
			o.wish.open, o.wish.held, o.wish.goesOn = false, false, o.wish.goes.IsZero()
		}
	}
}

// endsStill notes that a word has ended the wish or the hold of a role that stood still.
func (o *lateOrder) endsStill() {
	if !o.stoodAt.IsZero() && o.stoodOver.IsZero() {
		o.stoodOver = time.Now()
	}
}

// judgesWord judges a word as the host hears it. A word of the same moment as an answer may come from before that answer:
// it is wrong only if it is wrong with all that the library knew in that moment.
func (o *lateOrder) judgesWord(w nativeclient.WordKind, holder string) {
	o.sees("the host hears %s", w)
	o.keep.hears(w, o.mayWait(native.RoleCallVerbClaim) > 0)
	switch now := time.Now(); {
	case w == nativeclient.WordStill:
		o.stoodAt, o.stoodOver = now, time.Time{}
	case w == nativeclient.WordMoves && !o.stoodOver.IsZero() && !o.stoodOver.Equal(now) && o.early == "":
		o.early = "the host hears that the role moves again after the word that has ended its standing still"
	case w == nativeclient.WordMoves:
		o.stoodAt, o.stoodOver = time.Time{}, time.Time{}
	case w == nativeclient.WordLost || w == nativeclient.WordNotAllowed:
		o.endsStill()
	}
	if w == nativeclient.WordLost {
		o.wish.held = false
	}
	if o.early != "" {
		return
	}
	if w == nativeclient.WordHeld && o.lastWord(0) == nativeclient.WordLost && !o.wish.open && !o.wish.held && !o.turned.Equal(time.Now()) {
		o.early = "the host hears held after lost, and it has not asked again"
		return
	}
	if o.oldNews && (w == nativeclient.WordHeld || w == nativeclient.WordPending) {
		o.early = fmt.Sprintf("the host hears %s from what was known before the service refused the rights", w)
		return
	}
	if w == nativeclient.WordNotAllowed {
		o.lastSaid, o.owesLoss = wordAt{}, false
		return
	}
	if w == nativeclient.WordHeld || w == nativeclient.WordPending || w == nativeclient.WordLost {
		last, lastHolder, open := o.lastSaid, o.lastHolder, o.lastOpen
		o.heldBefore = last.kind == nativeclient.WordHeld
		o.lastSaid, o.lastHolder, o.lastOpen = wordAt{w, time.Now()}, holder, o.wish.open
		switch {
		case !o.wanted && !o.spokeNow():
			o.early = fmt.Sprintf("the host hears %s of a role that it has given up", w)
			return
		case o.wanted && last.kind == w && (w != nativeclient.WordLost || lastHolder == holder) && !open && !o.wish.since.After(last.at) && !o.wish.since.Equal(last.at):
			o.early = fmt.Sprintf("the host hears %s twice, and it has asked for nothing in between", w)
			return
		case w != nativeclient.WordHeld && o.owesLoss && time.Since(o.superAt) > 5200*time.Millisecond:
			o.early = "the host hears of the loss more than five seconds after superseded"
			return
		case w == nativeclient.WordPending && last.kind == nativeclient.WordHeld && o.wish.open && !o.wish.givenUp.IsZero() && o.known.isOther() && !o.known.either:
			o.early = "the host hears pending for a hold that is over, and it has not heard first that the hold is lost"
			return
		}
		if w != nativeclient.WordHeld {
			o.owesLoss = false
		}
		if w == nativeclient.WordPending && last.kind != nativeclient.WordPending {
			o.twinRow, o.twinAsked = 0, 0
		}
		if w == nativeclient.WordHeld && o.wish.open && o.known.isMine() {
			if o.wish.told = !o.wish.byForce && !o.mayFree(o.known.top); o.wish.readMine || o.wish.mayEnd {
				o.wish.open, o.wish.held = false, true
			}
		}
		if w == nativeclient.WordLost && o.wish.open && (o.wish.mayEnd || o.wish.denied) && !yields(o.lastNamed) && o.known.isOther() && holder == o.known.holder {
			o.wish.open, o.wish.goesOn = false, o.wish.byForce
		}
	}
	wrong := o.wrongWord(o.known, w, holder)
	if o.turned.Equal(time.Now()) {
		for _, before := range o.stood {
			if o.wrongWord(before, w, holder) == "" {
				return
			}
		}
	}
	o.early = wrong
}

// wrongWord says what is wrong with a word if this is what the library knows of the holder.
func (o *lateOrder) wrongWord(k known, w nativeclient.WordKind, holder string) string {
	mine := k.holder == mineKnown && !k.over
	switch {
	case w == nativeclient.WordHeld && !mine:
		return "the host hears held, and the library was told that its epoch is over"
	case w == nativeclient.WordLost && holder == nobodyKnown && o.wish.open && o.wish.denied && !o.wish.told:
		return "the host hears lost without a name after the service has refused the rights, and the soft wish stands"
	case w == nativeclient.WordLost && o.wish.open && k.isOther() && !k.either && holder == k.holder && yields(o.lastNamed) && !o.heldBefore:
		return "the host hears lost, and its claim still wins against that holder"
	case w == nativeclient.WordPending && k.holder != twinKnown && !(o.wish.open && !o.wish.givenUp.IsZero()):
		return "the host hears pending, and no answer has named another process of the session"
	case w == nativeclient.WordLost && k.holder == twinKnown && !k.either:
		return "the host hears lost, and another process of the session has the role"
	case w == nativeclient.WordLost && k.holder == nobodyKnown && k.at != 0 && !k.released && !k.either && o.wish.open && o.mayWait(native.RoleCallVerbClaim) <= 0:
		return "the host hears lost while its claim is out, and nobody has the role"
	case w == nativeclient.WordLost && k.released && k.holder == nobodyKnown && !k.either && !o.releasing:
		return "the host hears lost, and a read has shown the library's own epoch as released"
	case w == nativeclient.WordLost && k.isOther() && k.holder != unseenKnown && !k.either && holder != k.holder && !(holder == o.mayName && k.top == o.mayNameAt):
		return "the host hears lost, and not to whom, and the library was told by the answer to " + k.by
	case w == nativeclient.WordLost && mine:
		return "the host hears lost, and the library was told by the answer to " + k.by + " that the session holds the role"
	}
	return ""
}

func (o *lateOrder) answers(c *lateCall) {
	if !c.served {
		return
	}
	o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
	close(c.comes)
}

type latePending struct {
	c *lateCall
	o *lateOrder
}

func (p *latePending) Answer(ctx context.Context) ([]byte, error) {
	defer p.o.with(func() { p.o.open = slices.DeleteFunc(p.o.open, func(x *lateCall) bool { return x == p.c }) })
	select {
	case <-p.c.comes:
		p.o.with(func() {
			p.o.says("  %s is answered: %s", p.c.name, p.c.raw)
			p.o.claimHeard = p.o.claimHeard || p.c.q.Verb == native.RoleCallVerbClaim && namedWait(p.c.raw) == 0
			if p.c.rights == p.o.rights || p.c.q.Verb == native.RoleCallVerbCatchup {
				p.o.keep.takes(p.c)
				was, isLast := p.o.known, p.o.isLast(p.c)
				p.o.known.takes(p.o.t, p.c, isLast)
				if time.Since(p.c.q.At) > 12*time.Minute {
					p.o.known.either = true
				}
				if strings.Contains(string(p.c.raw), `"`+string(native.LeaseResultNotAllowed)+`"`) && p.c.rights == p.o.rights {
					if o := p.o; o.wanted && !o.ended && !o.wish.open && (o.lastWord(0) == nativeclient.WordHeld || o.lastWord(0) == nativeclient.WordPending) {
						o.sees("the service refuses the rights of a role that the host has, and a soft wish stands")
						o.wish, o.movedAt = wish{open: true, since: time.Now(), after: o.sent, first: o.count[native.RoleCallVerbClaim] + 1}, time.Now()
					}
					p.o.barredUnder, p.o.wish.byForce, p.o.wish.denied, p.o.deniedAt = p.o.rights+1, false, true, time.Now()
					p.o.oldNews, p.o.mailBarred = true, true
				} else if p.c.rights == p.o.rights && namedWait(p.c.raw) == 0 && p.o.barredUnder != p.o.rights+1 {
					p.o.oldNews = false
				}
				if h := holderOf(p.c); p.c.rights == p.o.rights && p.o.barredUnder != p.o.rights+1 && (h != nil && lateHolder(h) == mineKnown && p.c.q.Verb == native.RoleCallVerbRead || strings.Contains(string(p.c.raw), `"`+native.RoleClaimResultHeld+`"`)) {
					p.o.mailBarred = false
				}
				p.o.mailRuns = p.o.mailRuns && !p.o.known.over
				p.o.endsWish(p.c, isLast, was)
				if h := holderOf(p.c); h != nil && lateHolder(h) == p.o.known.holder {
					p.o.lastNamed = h
					if p.c.q.Verb == native.RoleCallVerbClaim {
						p.o.refusedAt = p.c.q.At
					} else if yields(h) {
						p.o.sawYield = p.c.q.At
					}
				}
				p.o.hearsName(p.c)
				if o := p.o; o.known.top != was.top || p.c.q.Verb == native.RoleCallVerbRead && namedWait(p.c.raw) == 0 && !p.c.q.At.Before(o.readOwed) {
					o.readOwed = time.Time{}
				} else if strings.Contains(string(p.c.raw), `"`+native.RoleEndResultSuperseded+`"`) && p.c.q.Epoch == was.top && !was.over && o.heldTop >= p.c.q.Epoch && !o.ended {
					o.readOwed = time.Now()
				}
				if a, err := native.DecodeRoleLeaseRead(p.c.raw); p.c.q.Verb == native.RoleCallVerbRead && err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && !p.c.settled {
					p.o.namedMine[a.HolderEpoch] = time.Now()
				}
				if p.c.q.Verb == native.RoleCallVerbRead && namedWait(p.c.raw) == 0 && p.o.known.holder == nobodyKnown {
					p.o.saysFree = time.Now()
				}
				p.o.hearsTwin(p.c, was)
				if o := p.o; o.known.top != was.top || o.known.over != was.over || o.known.holder != was.holder {
					if !o.turned.Equal(time.Now()) {
						o.stood = nil
					}
					o.stood = append(o.stood, was)
					if o.turned = time.Now(); o.known.holder == twinKnown {
						o.twinAt = time.Now()
					}
				}
				if o := p.o; o.known.over && (!was.over || o.known.top != was.top) {
					o.known.since = time.Now()
				} else if o.known.since.IsZero() {
					o.known.since = was.since
				}
				p.o.notes(p.c, isLast, was)
				if p.o.findsStill(p.c, was); p.o.known.isOther() || p.o.known.isMine() {
					p.o.still = 0
				}
				if o := p.o; o.wish.open && p.c.serial > o.wish.after && o.wish.byForce && (o.wish.blind || !o.wish.nobody.IsZero()) && o.known.isOther() && !o.known.either && !yields(o.lastNamed) {
					o.wish.open, o.wish.held = false, false
				}
				if o := p.o; o.wish.open && p.c.serial > o.wish.after && o.wish.byForce && !o.wish.goes.IsZero() && o.known.isOther() && (o.known.holder != was.holder || o.known.top != was.top) && !yields(o.lastNamed) {
					o.wish.mayEnd = true
				}
				if o := p.o; o.wish.open && !o.wish.byForce && p.c.q.Verb == native.RoleCallVerbRead && p.c.serial > o.wish.after && o.known.isMine() && o.known.top > was.top {
					o.sees("a read shows a hold with a newer epoch while a wish is open")
					o.wish.mayEnd = true
				}
				if o := p.o; o.known.superseded && !was.superseded {
					o.superAt, o.owesLoss = time.Now(), o.wanted && !o.wish.open && o.lastSaid.kind == nativeclient.WordHeld
				} else if o.known.isMine() {
					o.owesLoss = false
				}
				if o := p.o; p.c.q.Verb == native.RoleCallVerbRelease && namedWait(p.c.raw) == 0 && !o.doneFor[p.c.q.Epoch] {
					o.doneFor[p.c.q.Epoch], o.newsAt = true, time.Now()
				}
				p.o.hearsAgain(p.c, was)
			}
			if a, err := native.DecodeRoleClaimAnswer(p.c.raw); namedWait(p.c.raw) == 0 && (p.c.q.Verb != native.RoleCallVerbClaim || err == nil && (a.Result == native.RoleClaimResultHeld || p.o.isLast(p.c))) {
				for _, x := range p.o.open {
					x.settled = x.settled || x.q.Verb == p.c.q.Verb
				}
				if !p.c.q.At.Before(p.o.callFrom[p.c.q.Verb]) {
					delete(p.o.callFrom, p.c.q.Verb)
				}
			}
			if wait := namedWait(p.c.raw); wait > 0 {
				p.o.sees("a %s is told to wait", p.c.q.Verb)
				if p.c.q.Verb == native.RoleCallVerbClaim {
					p.o.claimWaitsAt = time.Now()
					if o := p.o; o.wish.open && !o.wish.byForce && o.named != "" && o.named == o.known.holder && !o.namedAt.Before(o.wish.since) && !yields(o.lastNamed) {
						o.wish.mayEnd = true
						for _, w := range wordsOf(o.r, reviewer, nativeclient.WordLost) {
							if !w.At.Before(o.wish.since) && w.Holder != nil && w.Holder.Session == o.named {
								o.wish.open, o.wish.held = false, false
							}
						}
					}
				}
				if at := time.Now().Add(wait * 5 / 4); at.After(p.o.mostAt[p.c.q.Verb]) {
					p.o.mostAt[p.c.q.Verb] = at
				}
				if till := time.Now().Add(wait); p.c.number == p.o.count[p.c.q.Verb] && p.c.rights == p.o.rights && till.After(p.o.heldAt[p.c.q.Verb]) {
					p.o.heldAt[p.c.q.Verb] = till
				}
				if at := time.Now().Add(wait * 5 / 4); p.c.q.Verb == native.RoleCallVerbRead && at.After(p.o.until) {
					p.o.until = at
				}
			}
			if o := p.o; p.c.q.Verb == native.RoleCallVerbRelease {
				if p.c.number >= o.stillOut {
					o.stillOut = 0
				} else if namedWait(p.c.raw) == 0 && o.earlyDone.IsZero() {
					o.sees("the answer to a release from before the epoch was back comes, and the later release has none")
					o.earlyDone = time.Now()
				}
				if o.letsOut = slices.DeleteFunc(slices.Clone(o.letsOut), func(n int) bool { return n == p.c.number }); namedWait(p.c.raw) == 0 {
					o.letsOut, o.releasing, o.movedAt = nil, false, time.Now()
					if !o.claimBy.IsZero() {
						o.claimBy = latest(o.claimBy, time.Now().Add(1500*time.Millisecond))
					}
				}
				if o.wanted && len(o.letsOut) == 0 {
					o.releasing = false
				}
			}
			if p.c.q.Verb != native.RoleCallVerbClaim {
				return
			}
			a, _ := native.DecodeRoleClaimAnswer(p.c.raw)
			p.o.mine = max(p.o.mine, a.HolderEpoch)
			if wait := time.Duration(a.RetryAfterMs) * time.Millisecond; wait > 0 {
				if at := time.Now().Add(wait * 5 / 4); at.After(p.o.until) {
					p.o.until = at
				}
			}
		})
		return p.c.raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-p.c.conn.over:
		return nil, errClosed
	}
}

// isLast says whether no later try of the call has gone out. A heartbeat's read is no later try of another read.
func (o *lateOrder) isLast(c *lateCall) bool {
	if c.q.Verb == native.RoleCallVerbRead {
		return c.number >= o.lastRead
	}
	return c.number == o.count[c.q.Verb]
}

// hearsAgain takes in an answer after which the library claims the role again (rule 10).
func (o *lateOrder) hearsAgain(c *lateCall, was known) {
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && lateHolder(a.Holder) == mineKnown && a.HolderEpoch == o.known.top && o.known.isMine() {
		o.checkBy = time.Time{}
	}
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && o.known.isMine() && o.known.lowers(c, a.HolderEpoch) && o.wanted && o.isLast(c) {
		o.sees("a read names a lower epoch while the session holds the role")
		o.newsAt = time.Now()
		if o.checkBy.IsZero() {
			o.doubtAt = time.Now()
			o.rowPause()
			o.checkBy = time.Now().Add(max(pauses[min(max(o.again, len(slices.DeleteFunc(slices.Clone(o.callsAt[native.RoleCallVerbClaim]), func(at time.Time) bool { return time.Since(at) > time.Minute })))+1, len(pauses)-1)]*5/4+1500*time.Millisecond, mostDoubt))
		}
	}
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && o.overHeld != 0 && c.q.At.After(o.overHeldAt) &&
		(a.Result == native.LeaseResultNoLease || a.Result == native.LeaseResultLease && (a.Holder == nil || lateHolder(a.Holder) != mineKnown || a.HolderEpoch > o.overHeld)) {
		if o.overHeld = 0; !o.claimBy.IsZero() {
			o.claimBy = latest(o.claimBy, time.Now().Add(1500*time.Millisecond))
		}
	}
	if o.known.isOther() || o.known.holder == mineKnown && !o.known.over || o.known.holder == twinKnown {
		o.claimBy = time.Time{}
	}
	if slices.ContainsFunc(o.open, func(x *lateCall) bool {
		return x != c && x.q.Verb == native.RoleCallVerbClaim && time.Since(x.q.At) < 5*time.Second
	}) {
		if o.known.over && !was.over && (o.known.holder == againKnown || c.q.Verb == native.RoleCallVerbRead && o.known.holder == nobodyKnown) && o.againHeard.Before(o.claimWent) {
			o.againHeard = time.Now()
		}
		return
	}
	switch {
	case c.q.Verb == native.RoleCallVerbClaim:
		a, _ := native.DecodeRoleClaimAnswer(c.raw)
		if a.Result == native.RoleClaimResultHeld && was.over && a.HolderEpoch <= was.top && !o.known.isMine() && !o.known.isOther() && o.known.holder != twinKnown {
			o.overHeld, o.overHeldAt = a.HolderEpoch, time.Now()
			o.owesClaim()
			o.mayNotCount = a.HolderEpoch > c.knew || a.HolderEpoch == c.knew && !c.overThen
		}
		if a.Result == native.RoleClaimResultRefused && lateHolder(a.Holder) == mineKnown && o.isLast(c) {
			if o.known.isMine() && !o.wish.open {
				o.besideHold = time.Now()
				return
			}
			o.owesClaim()
		}
	case o.known.over && !was.over && (o.known.holder == againKnown || c.q.Verb == native.RoleCallVerbRead && o.known.holder == nobodyKnown):
		o.owesClaim()
		o.mayNotCount = o.mayNotCount || strings.Contains(string(c.raw), `"`+string(native.LeaseResultNotAllowed)+`"`)
	}
}

// findsStill takes in a read that names this session and process with an epoch that was over when it went out (rule 8).
func (o *lateOrder) findsStill(c *lateCall, was known) {
	if a, err := native.DecodeRoleClaimAnswer(c.raw); c.q.Verb == native.RoleCallVerbClaim && err == nil && a.Result == native.RoleClaimResultHeld && (a.HolderEpoch == was.top && was.over || a.HolderEpoch < was.top && c.knew == was.top) && !c.q.At.Before(was.since) {
		o.sees("a held of an epoch that was over when its claim went out")
		o.still, o.stillAt = a.HolderEpoch, time.Now()
	}
	if c.q.Verb != native.RoleCallVerbRead {
		return
	}
	a, _ := native.DecodeRoleLeaseRead(c.raw)
	if a.Holder == nil || a.Holder.HandedBack || lateHolder(a.Holder) != mineKnown || a.HolderEpoch > was.top || !was.over || c.q.At.Before(was.since) {
		return
	}
	if calls := o.callsAt[native.RoleCallVerbRelease]; len(calls) > 0 && calls[len(calls)-1].After(c.q.At) {
		return
	}
	o.sees("a read names the session with an epoch that was over when it went out")
	o.owesLoss = false
	o.stillSeen = time.Now()
	if o.still, o.stillAt = a.HolderEpoch, time.Now(); o.ownOverAt.IsZero() {
		o.rowPause()
		o.ownOverAt = time.Now()
	}
}

func namedWait(raw []byte) time.Duration {
	var a struct {
		Ms int64 `json:"retry_after_ms"`
	}
	_ = json.Unmarshal(raw, &a)
	return time.Duration(a.Ms) * time.Millisecond
}

// notes counts the situations that an answer brings about.
func (o *lateOrder) notes(c *lateCall, isLast bool, was known) {
	late := ""
	if !isLast {
		late = " for an earlier try"
	}
	switch c.q.Verb {
	case native.RoleCallVerbClaim:
		a, _ := native.DecodeRoleClaimAnswer(c.raw)
		switch {
		case a.Result == native.RoleClaimResultHeld && (a.HolderEpoch < was.top || a.HolderEpoch == was.top && was.over):
			o.sees("a held of an epoch that is over%s", late)
		case a.Result == native.RoleClaimResultHeld:
			o.sees("a held%s", late)
		case a.Reason == native.RoleClaimRefusalNotAllowed:
			o.sees("a claim is refused for the rights%s", late)
		case a.Result == native.RoleClaimResultRefused:
			if lateHolder(a.Holder) == mineKnown {
				o.ownRefusedAt = time.Now()
			}
			o.sees("a refusal by %s%s", map[string]string{mineKnown: "the session itself", twinKnown: "its other process", unseenKnown: "a session without a name"}[refusedFor(a.Holder)], late)
		}
	case native.RoleCallVerbRead:
		a, _ := native.DecodeRoleLeaseRead(c.raw)
		claims := slices.ContainsFunc(o.open, func(x *lateCall) bool { return x.q.Verb == native.RoleCallVerbClaim })
		switch {
		case a.Result == native.LeaseResultNoLease:
			o.sees("a read finds no lease, the library believes to hold %t", was.holder == mineKnown && !was.over)
		case a.HolderEpoch < was.top:
			o.sees("a read names an epoch below the known one")
		case a.HolderEpoch > was.top && lateHolder(a.Holder) == mineKnown:
			o.sees("a read names a new epoch of the session itself")
		case a.HolderEpoch > was.top:
			o.sees("a read names a new holder, while a claim is out %t", claims)
		}
	}
}

type lateEvent struct {
	often int
	core  bool
	name  string
	may   func(o *lateOrder) bool
	do    func(o *lateOrder)
}

func always(*lateOrder) bool { return true }

func isLive(l *lease) bool { return l.state == "" || l.state == native.HolderLive }

func otherHolds(o *lateOrder) bool {
	l := o.r.svc.leaseOf(reviewer)
	return l.session != "" && (l.session != mySession || l.process != myProcess) && !(&l).isNobodys()
}

func pushesOwn(o *lateOrder) {
	var mine uint64
	o.with(func() { mine, o.newsAt = o.mine, time.Now() })
	if mine == 0 {
		return
	}
	raw := must(native.EncodeRolePush(native.RolePush{Role: reviewer.Name, HolderEpoch: mine}))
	o.r.svc.mu.Lock()
	c := o.r.svc.conn
	o.r.svc.mu.Unlock()
	if c != nil {
		c.events.Push(raw)
	}
}

func passes(often int, core bool, d time.Duration) lateEvent {
	return lateEvent{often, core, d.String() + " pass", always, func(*lateOrder) { after(d) }}
}

func word(often int, core bool, name string) lateEvent {
	return lateEvent{often, core, "the host: " + name, always, func(o *lateOrder) {
		o.with(func() { o.spokeAt = append(o.spokeAt, time.Now()) })
		switch name {
		case wordClaim, wordForce:
			o.with(func() { o.wants(name == wordForce) })
			_ = o.r.Claim(reviewer, name == wordForce)
		case wordRelease:
			o.with(func() {
				o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = false, len(o.words), false, wordAt{}
				o.endsStill()
			})
			o.r.Release(reviewer)
		case wordBack:
			o.with(func() {
				o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = false, len(o.words), false, wordAt{}
				o.endsStill()
			})
			o.r.HandBack(reviewer)
		}
	}}
}

var lateEvents = []lateEvent{
	word(4, true, wordClaim), word(2, false, wordForce), word(2, true, wordRelease), word(1, false, wordBack),
	{4, true, "another session takes the role", always, func(o *lateOrder) {
		if o.twins && o.rand.IntN(3) > 0 {
			o.says("  it is another process of the session")
			o.r.svc.with(func() { o.r.svc.grant(reviewer, mySession, twinProcess) })
			return
		}
		o.r.svc.with(func() { o.r.svc.grant(reviewer, lateOthers[o.rand.IntN(len(lateOthers))], "other") })
	}},
	{3, true, "the other session lets the role go", otherHolds, func(o *lateOrder) { o.r.svc.with(func() { o.r.svc.leases[reviewer].free = true }) }},
	{1, false, "the holder goes", otherHolds, func(o *lateOrder) { o.r.svc.with(func() { o.r.svc.leases[reviewer].state = native.HolderGone }) }},
	{1, false, "the holder hands the role back", otherHolds, func(o *lateOrder) {
		o.r.svc.with(func() { l := o.r.svc.leases[reviewer]; l.handedBack, l.backAt = true, time.Now() })
	}},
	{2, false, "another process of the session takes the role", always, func(o *lateOrder) { o.r.svc.with(func() { o.r.svc.grant(reviewer, mySession, twinProcess) }) }},
	{1, false, "for 12 s the service refuses each claim in the session's own name", always, func(o *lateOrder) { o.with(func() { o.ownNameTill = time.Now().Add(12 * time.Second) }) }},
	{1, false, "for 40 s the service knows only the lease of now", always, func(o *lateOrder) {
		var raw []byte
		o.r.svc.with(func() { raw = o.r.svc.serve(request{Verb: native.RoleCallVerbRead, Role: reviewer, Authority: "full"}) })
		o.with(func() { o.oldLook, o.oldLookTill = raw, time.Now().Add(40*time.Second) })
	}},
	{1, false, "a backup of the leases is made", func(o *lateOrder) bool { return o.r.svc.leaseOf(reviewer).session != "" }, func(o *lateOrder) { o.saved = o.r.svc.leaseOf(reviewer) }},
	{1, false, "a restore brings the lease of the backup back", func(o *lateOrder) bool { return o.saved.session != "" }, func(o *lateOrder) {
		o.brought = o.brought || o.saved.session == mySession
		o.sees("a restore brings a lease back, the session's own %t", o.saved.session == mySession)
		o.restoredAt = time.Now()
		o.r.svc.with(func() { l := o.saved; o.r.svc.leases[reviewer] = &l })
	}},
	{2, false, "the leases are lost", always, func(o *lateOrder) { o.r.svc.with(func() { delete(o.r.svc.leases, reviewer) }) }},
	{3, false, "a push comes", func(o *lateOrder) bool { return o.mine > 0 }, pushesOwn},
	{8, true, "a slow call moves on", holdsBack, func(o *lateOrder) {
		o.with(func() {
			c := o.held[o.rand.IntN(len(o.held))]
			if wasServed := c.served; !wasServed {
				o.serves(c)
				if o.rand.IntN(2) == 0 {
					return
				}
			}
			o.answers(c)
		})
	}},
	{1, false, "a slow answer is lost", holdsBack, func(o *lateOrder) {
		o.with(func() {
			c := o.held[o.rand.IntN(len(o.held))]
			o.says("  that of %s", c.name)
			o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
		})
	}},
	{1, false, "the rights no longer reach the role", func(o *lateOrder) bool { return !o.narrow }, func(o *lateOrder) { o.reaches(false) }},
	{4, false, "the rights reach the role again", func(o *lateOrder) bool { return o.narrow }, func(o *lateOrder) { o.reaches(true) }},
	{1, false, "the rights change", func(o *lateOrder) bool { return !o.narrow }, func(o *lateOrder) {
		o.with(func() { o.rights++; o.rightsAt = time.Now() })
		o.r.SetRights(rights([]string{"full", "other"}[o.rights%2]))
	}},
	{1, false, "the connection breaks", always, func(o *lateOrder) { o.r.svc.lose(nil) }},
	passes(2, false, time.Second), passes(5, true, 6500*time.Millisecond), passes(1, false, 12*time.Second), passes(1, false, 150*time.Second), passes(1, false, 30*time.Minute),
}

// reaches gives the session rights that reach the role, or some that do not.
func (o *lateOrder) reaches(full bool) {
	name := "narrow"
	if full {
		name = "full"
	}
	o.r.svc.with(func() { o.r.svc.hidesAll = true })
	o.with(func() { o.narrow = !full; o.rights++; o.rightsAt = time.Now() })
	o.r.SetRights(rights(name))
}

func holdsBack(o *lateOrder) bool { return len(o.held) > 0 }

const (
	lostAtOnce  = 4
	blindIsLost = 5
	twinHolds   = 6

	flowsOn     = "all calls are answered"
	flowsLong   = "all calls are answered, and the heartbeats go on"
	programEnds = "the program ends"
)

func (o *lateOrder) finds(how string, wants bool, spokeAt, gaveUpAt int) string {
	l, words := o.r.svc.leaseOf(reviewer), o.r.host.heard(reviewer)
	since := words[spokeAt:]
	words = words[gaveUpAt:]
	last := nativeclient.WordKind("nothing")
	for _, w := range words {
		if w != nativeclient.WordStill && w != nativeclient.WordMoves && w != nativeclient.WordNotAllowed {
			last = w
		}
	}
	stands := wordsOf(o.r, reviewer, nativeclient.WordStill, nativeclient.WordMoves)
	mine, holds, waits := tenureMine(l), last == nativeclient.WordHeld, time.Now().Before(o.until)
	knows, lost := o.known.holder == mineKnown && !o.known.over, wordsOf(o.r, reviewer, nativeclient.WordLost)
	releases := time.Now().Before(o.mostAt[native.RoleCallVerbRelease])
	switch {
	case !wants && slices.ContainsFunc(since, func(w nativeclient.WordKind) bool { return w == nativeclient.WordHeld || w == nativeclient.WordLost }):
		return "the host hears a word about a hold that it gave up"
	case !wants && how == flowsLong && mine && !releases && !o.namedMine[l.epoch].IsZero() && o.letGo[l.epoch].Before(o.namedMine[l.epoch]) && time.Since(o.namedMine[l.epoch]) > mostPause:
		return "the host gave the role up, a read has named the session under an epoch that the service still has, and no release goes for it"
	case !wants && how != flowsOn && mine && !releases && (how != programEnds || o.known.top == l.epoch || !o.namedMine[l.epoch].IsZero()) && time.Since(o.claimedAt) < 14*time.Minute && !o.restoredAt.After(latest(o.lookAt, o.claimedAt)) && !time.Now().Before(o.mostAt[native.RoleCallVerbRead]):
		return "the host gave the role up, and the session holds it"
	case !wants && mine && knows && l.epoch == o.known.top && !releases:
		return "the host gave the role up, and the library was told that the session holds it"
	case o.narrow && how == flowsLong && mine && !releases && o.namedMine[l.epoch].After(o.rightsAt) && o.letGo[l.epoch].Before(o.namedMine[l.epoch]) && time.Since(o.namedMine[l.epoch]) > mostPause:
		return "the rights do not reach the role, a read has named the session as its holder, and no release goes for it"
	case !wants, how == programEnds, o.narrow:
		return ""
	case o.unnamed():
		return "a read has named the holder since the host's last word, and the host has not heard it"
	case how == flowsLong && !waits && !releases && !o.releasing && o.wish.open && !o.wish.told && !o.known.isMine() && (l.session == "" || (&l).isNobodys() || !isLive(&l)):
		return "the host wants the role, nobody has it, and in fifteen minutes the session has not taken it"
	case !waits && !releases && !o.releasing && o.wish.open && !o.wish.told && !o.wish.served:
		return "no call went out for the host's last claim"
	case how == flowsOn && o.known.over && !o.stillSeen.IsZero() && time.Since(o.stillSeen) < mostPause:
		return ""
	case !waits && !releases && !o.releasing && o.mayWait(native.RoleCallVerbClaim) <= 0 && o.unheard() && (o.claimHeard || time.Since(o.claimedAt) > 5*time.Second):
		return "the host's last claim has no answer, or the host has heard none"
	case o.known.either && (how == flowsOn || o.known.both):
		return ""
	case knows && !holds && (releases || o.releasing):
		return ""
	case knows && !holds:
		return fmt.Sprintf("the library was told by the answer to %s that the session holds the role, and the host last heard %s", o.known.by, last)
	case knows:
		return ""
	case o.known.top != 0 && o.known.holder != nobodyKnown && o.known.holder != againKnown && holds && o.lastSaid.kind != nativeclient.WordNotAllowed:
		return "the library was told by the answer to " + o.known.by + " that its epoch is over, and the host last heard held"
	case how == flowsLong && !waits && last == nativeclient.WordPending && (l.session == "" || l.free):
		return "nobody holds the role, and the host last heard pending"
	case last == nativeclient.WordPending && (o.known.holder == twinKnown || o.twinOn || o.wish.open && !o.wish.givenUp.IsZero()):
		return ""
	case waits && !noStandstill && last != nativeclient.WordLost && (len(stands) == 0 || stands[len(stands)-1].Kind == nativeclient.WordMoves):
		return "the role waits, and the host has heard nothing of it"
	case !waits && last != nativeclient.WordLost:
		return "the session does not hold the role, and the host last heard " + string(last)
	case !waits && o.known.holder != nobodyKnown && o.known.holder != againKnown && o.known.holder != "" && o.known.holder != mineKnown && o.known.holder != twinKnown && last == nativeclient.WordLost && lost[len(lost)-1].Holder != nil && lost[len(lost)-1].Holder.Session != o.known.holder && !(lost[len(lost)-1].Holder.Session == o.mayName && o.known.top == o.mayNameAt):
		return "the library was told by the answer to " + o.known.by + " of another holder than the host has heard of last"
	case !waits && o.mustName != "" && o.mustName == o.known.holder && last == nativeclient.WordLost && lost[len(lost)-1].Holder == nil:
		return "the host's claim is refused in the name of another session, and the last word it hears is lost without a name"
	case how == flowsLong && mine && !o.brought && !waits:
		return "the session holds the role, and the library does not know it"
	}
	return ""
}

// unheard says whether the host still waits for the word on its last claim: that claim has no definite answer, or none
// was told. A word that says the same since the wish is enough (section 2).
func (o *lateOrder) unheard() bool {
	last, told := nativeclient.WordKind("nothing"), false
	for _, w := range o.words {
		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves && w.kind != nativeclient.WordNotAllowed {
			last, told = w.kind, told || !w.at.Before(o.wish.since)
		}
	}
	return !o.wish.since.IsZero() && last != nativeclient.WordHeld && last != nativeclient.WordPending && (o.wish.open && !o.wish.told || !told)
}

func newLateOrder(t *testing.T, draw *rand.Rand, how string, roles ...nativeclient.Role) *lateOrder {
	r := newRig(t, roles...)
	o := &lateOrder{t: t, r: r, rand: draw, calls: rand.New(rand.NewPCG(draw.Uint64(), 9025)), begun: time.Now(), count: map[string]int{}, namedMine: map[uint64]time.Time{}, letGo: map[uint64]time.Time{}, callsAt: map[string][]time.Time{}, heldAt: map[string]time.Time{}, hurried: map[string]time.Time{}, mostAt: map[string]time.Time{}, seen: map[string]bool{}, doneFor: map[uint64]bool{}, callFrom: map[string]time.Time{}, looks: how == flowsLong, atMost: lateAtMost, beats: nativeclient.DefaultTimes().Heartbeat}
	if how == programEnds {
		o.atMost = lateBeforeTheEnd
	}
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		o.with(func() { o.dialed, o.mailRuns = time.Now(), false })
		return lateConnection{c.(*connection), o}, nil
	}
	r.svc.treat = func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			return nil
		}
		o.last = q
		return &treatment{loseRequest: true}
	}
	if how != flowsLong {
		r.config.Times.Heartbeat = 24 * time.Hour
	}
	r.host.busy = func(w nativeclient.Word) {
		o.with(func() {
			o.says("  the host hears %s", w.Kind)
			o.judgesWord(w.Kind, lateHolder(w.Holder))
			if o.words = append(o.words, wordAt{w.Kind, time.Now()}); w.Kind == nativeclient.WordHeld {
				o.saidHeld, o.heldTop = time.Now(), o.known.top
			}
			if l := o.r.svc.leaseOf(reviewer); w.Kind == nativeclient.WordLost {
				o.lostToNobody = l.session == "" || (&l).isNobodys() || !isLive(&l)
			}
			if asks := o.known.asks; w.Kind == nativeclient.WordLost && !asks.IsZero() && time.Since(asks) <= max(0, o.known.within-time.Millisecond) {
				o.early = "the host hears of a loss by the refusal of an earlier try, and no read has said so"
			}
		})
	}
	if len(roles) > 0 {
		o.wants(false)
	}
	return o
}

func playLateOrder(t *testing.T, seed uint64) (wrong, how string, o *lateOrder) {
	var roles []nativeclient.Role
	draw := rand.New(rand.NewPCG(seed, 9024))
	starts := draw.IntN(7)
	if starts > 0 {
		roles = append(roles, reviewer)
	}
	how = []string{flowsOn, flowsOn, flowsLong, programEnds}[draw.IntN(4)]
	o = newLateOrder(t, draw, how, roles...)
	r := o.r
	o.flows, o.twins = starts > 1, draw.IntN(4) == 0
	r.svc.with(func() { r.svc.hidesOwnLease = seed%8 == 7 })
	if starts == twinHolds {
		o.says("the process before still counts as the holder")
		r.svc.with(func() { r.svc.grant(reviewer, mySession, twinProcess) })
	}
	r.start(t)
	after(time.Second)
	if starts == lostAtOnce || starts == blindIsLost {
		o.with(func() {
			o.says("another session takes the role, and the look for it is slow")
			o.slowLook = true
		})
		r.svc.take(reviewer)
		pushesOwn(o)
		after(4 * lag)
	}
	wants, spokeAt, gaveUpAt := len(roles) > 0, 0, 0
	if starts == blindIsLost {
		o.with(func() {
			o.says("the leases are lost, the host claims by force, and that claim is lost")
			o.slowLook, o.loseForce = false, true
		})
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		spokeAt = len(r.host.heard(reviewer))
		o.with(func() { o.wants(true) })
		_ = r.Claim(reviewer, true)
		after(6500 * time.Millisecond)
		o.with(func() { o.loseForce = false })
	}
	o.with(func() { o.flows, o.slowLook = false, false })
	coreAlone := draw.IntN(2) == 0
	for range 3 + draw.IntN(10) {
		var may []lateEvent
		for _, e := range lateEvents {
			fits := false
			o.with(func() { fits = e.may(o) })
			if fits && (e.core || !coreAlone) {
				for range e.often {
					may = append(may, e)
				}
			}
		}
		e := may[draw.IntN(len(may))]
		o.with(func() { o.says("%s", e.name) })
		if spoken, says := strings.CutPrefix(e.name, "the host: "); says {
			if wants, spokeAt = spoken == wordClaim || spoken == wordForce, len(r.host.heard(reviewer)); !wants {
				gaveUpAt = spokeAt
			}
		}
		e.do(o)
		after(time.Duration(draw.IntN(3)) * 2 * lag)
		o.with(o.judgesDue)
	}
	if o.narrow && draw.IntN(4) > 0 {
		o.with(func() { o.says("the rights reach the role again") })
		o.reaches(true)
		after(time.Duration(draw.IntN(3)) * time.Minute)
	}
	o.with(func() { o.says("%s", how); o.flows = true })
	if how == programEnds {
		o.with(func() {
			for _, c := range slices.Clone(o.held) {
				o.held = o.held[1:]
				if left := min(8500*time.Millisecond, time.Until(c.q.At.Add(lateBeforeTheEnd))); left > 0 && !c.served {
					time.AfterFunc(left, func() { o.with(func() { o.serves(c) }) })
				}
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		o.with(func() { o.ended, o.oldLookTill = true, time.Time{} })
		r.End(ctx)
		after(time.Minute)
	} else {
		for holdsBack(o) {
			o.with(func() {
				c := o.held[draw.IntN(len(o.held))]
				o.serves(c)
				o.answers(c)
			})
			after(4 * lag)
		}
		if after(40 * time.Second); how == flowsLong {
			after(15 * time.Minute)
		} else if time.Now().Before(o.until) {
			after(150 * time.Second)
		}
	}
	if os.Getenv("OUTCOME") != "" && how == flowsLong {
		after(50 * time.Minute)
	}
	o.with(o.judgesDue)
	if o.early != "" {
		return o.early, how, o
	}
	return o.finds(how, wants, spokeAt, gaveUpAt), how, o
}

// outcome says what an order leaves behind an hour after its last event, whatever the judge says of the way there: a role that nobody
// has, a hold that nobody wants, a host with an old word, or calls without end.
func (o *lateOrder) outcome() string {
	l, last, calls := o.r.svc.leaseOf(reviewer), nativeclient.WordKind("nothing"), 0
	for _, w := range o.words[o.saidBefore:] {
		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves {
			last = w.kind
		}
	}
	for _, all := range o.callsAt {
		for _, at := range all {
			if time.Since(at) < 10*time.Minute {
				calls++
			}
		}
	}
	nobody := l.session == "" || (&l).isNobodys() || !isLive(&l)
	switch mine := tenureMine(l); {
	case calls > 40:
		return fmt.Sprintf("LOOP: %d calls in the last ten minutes", calls)
	case o.narrow:
		return ""
	case !o.wanted && mine && o.restoredAt.After(latest(o.lookAt, o.claimedAt)):
		return "held by a restore after the last look (rule 11)"
	case !o.wanted && mine:
		return "HELD: the host gave the role up, and the session has it"
	case o.wanted && nobody && last != nativeclient.WordLost:
		return "FREE: the host wants the role, nobody has it, and it last heard " + string(last)
	case o.wanted && nobody && o.lostToNobody:
		return "FREE: the host heard lost while nobody had the role"
	case o.wanted && nobody:
		return "free: the holder that the host heard of has gone since"
	case o.wanted && mine && last != nativeclient.WordHeld:
		return "UNHEARD: the session has the role, and the host last heard " + string(last)
	case o.wanted && !mine && last == nativeclient.WordHeld:
		return "STALE: another holds the role, and the host last heard held"
	}
	return ""
}

func TestOutcomes(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("OUTCOME"))
	if err != nil {
		t.Skip("no orders are named")
	}
	for _, field := range strings.Fields(string(raw)) {
		var number uint64
		fmt.Sscan(field, &number)
		synctest.Test(t, func(t *testing.T) {
			wrong, how, o := playLateOrder(t, number)
			if how != flowsLong {
				fmt.Printf("OUTCOME %d | not played on | %s\n", number, how)
				return
			}
			what := ""
			o.with(func() { what = o.outcome() })
			fmt.Printf("OUTCOME %d | %s | %s | %s\n", number, what, wrong, o.ends)
		})
	}
}

func TestNoOrderOfLateAnswersLeavesTheHostWithAnOldWord(t *testing.T) {
	t.Parallel()
	shares := uint64(8)
	fmt.Sscan(os.Getenv("SHARES"), &shares)
	plays := uint64(150)
	if n := os.Getenv("PLAYS"); n != "" {
		fmt.Sscan(n, &plays)
	}
	first := uint64(0)
	fmt.Sscan(os.Getenv("FIRST"), &first)
	if n := os.Getenv("ONE"); n != "" {
		var number uint64
		fmt.Sscan(n, &number)
		synctest.Test(t, func(t *testing.T) {
			wrong, how, o := playLateOrder(t, number)
			fmt.Printf("ONE %d | %s: %s\nENDS %s\n%s\n", number, how, wrong, o.ends, strings.Join(o.traced, "\n"))
		})
		return
	}
	if *everyCall {
		plays = 40_000
	}
	until := time.Now().Add(24 * time.Hour)
	if n := os.Getenv("SECONDS"); n != "" {
		var seconds int
		fmt.Sscan(n, &seconds)
		until = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	var mu sync.Mutex
	found, shortest, seen, played := map[string]int{}, map[string][]string{}, map[string]int{}, 0
	t.Cleanup(func() {
		for what, n := range seen {
			fmt.Printf("SEEN %d %s\n", n, what)
		}
		for wrong, n := range found {
			t.Errorf("%s, in %d of %d orders, such as:\n%s", wrong, n, played, strings.Join(shortest[wrong][:min(len(shortest[wrong]), 160)], "\n"))
		}
	})
	for share := range shares {
		t.Run(fmt.Sprintf("share %d of %d", share+1, shares), func(t *testing.T) {
			t.Parallel()
			for i := range plays {
				if time.Now().After(until) {
					break
				}
				synctest.Test(t, func(t *testing.T) {
					number := (first+i)*shares + share
					wrong, how, o := playLateOrder(t, number)
					mu.Lock()
					defer mu.Unlock()
					played++
					for what := range o.seen {
						seen[what]++
					}
					if wrong == "" {
						return
					}
					wrong = how + ": " + wrong
					if found[wrong]++; shortest[wrong] == nil || len(o.traced) < len(shortest[wrong]) {
						shortest[wrong] = append([]string{fmt.Sprintf("   0.00  order %d", number)}, o.traced...)
					}
				})
			}
		})
	}
}
