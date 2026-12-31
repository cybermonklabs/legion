import re
f='/legion/scratch/tmp/t9024/plan360/endings/late/late_orders_test.go'; t=open(f).read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('''	ended                    bool
''','''	ended                    bool
	script                   *lateScript
	rules                    []lateRule
	open                     []*lateCall
	heldAt                   map[string]time.Time
	seen                     map[string]bool
	movedAt, claimedAt       time.Time
	releasing                bool
	spoke, gaveUp            int
''')
r('''	served, ''','''	served, ''',0)
r('''	served bool
	rights int''','''	served bool
	fate   fate
	wait   time.Duration
	rights int''')
# sees
r('''type lateConnection struct {''','''func (o *lateOrder) sees(format string, args ...any) { o.seen[fmt.Sprintf(format, args...)] = true }

type lateConnection struct {''')
# goes
r('''	o.judgesPace(q.Verb)
	if q.Verb == native.RoleCallVerbRelease {
		o.lets = q.Epoch
	}
''','''	o.judgesPace(q.Verb)
	o.judgesDue()
	if q.Verb == native.RoleCallVerbRelease {
		o.lets, o.releasing = q.Epoch, true
	}
''')
r('''		o.judgesClaim(q)
		o.wish.served = true
	case q.Verb == native.RoleCallVerbRead && o.wish.byForce && !c.beat:
		o.wish.served = true
''','''		o.judgesClaim(q)
		o.wish.served = true
		o.movedAt, o.claimedAt = time.Now(), time.Now()
	case q.Verb == native.RoleCallVerbRead && o.wish.byForce && !c.beat:
		o.wish.served, o.movedAt = true, time.Now()
''')
r('''		case n < 13 && q.Verb == native.RoleCallVerbClaim:
			how = isToldToWait
		case n < 14 && q.Verb == native.RoleCallVerbClaim:
			how = isToldLate
		}
	}
''','''		case n < 13 && (q.Verb == native.RoleCallVerbClaim || o.rand.IntN(3) == 0):
			how = isToldToWait
		case n < 14 && (q.Verb == native.RoleCallVerbClaim || o.rand.IntN(3) == 0):
			how = isToldLate
		}
	}
	if how == isToldToWait || how == isToldLate {
		c.wait = []time.Duration{12 * time.Second, 2 * time.Minute, 30 * time.Minute}[o.rand.IntN(3)]
	}
	if o.script != nil {
		return o.scripted(c)
	}
''')
r('''	o.says("%s goes%s", c.name, []string{''','''	c.fate = how
	o.says("%s goes%s", c.name, []string{''')
r('''		c.raw, c.served = unavailable(q.Verb, []time.Duration{12 * time.Second, 2 * time.Minute, 30 * time.Minute}[o.rand.IntN(3)]), true
''','''		c.raw, c.served = unavailable(q.Verb, c.wait), true
''',2)
r('''	c.served = true
	switch now := time.Now(); {
''','''	c.served = true
	if late := time.Since(c.q.At); late > 5*time.Second {
		o.sees("a %s arrives after its five seconds", c.q.Verb)
	}
	switch now := time.Now(); {
''')
r('''		c.raw = claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason''','''		o.sees("a claim is refused in the session's own name")
		c.raw = claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason''')
r('''		c.raw = o.oldLook
''','''		o.sees("a read gets an old answer")
		c.raw = o.oldLook
''')
# wish
r('''	open, byForce bool
	blind         bool
''','''	open, byForce bool
	blind         bool
	nobody        bool
	asks          bool
''')
r('''	o.wanted, o.wish = true, wish{''','''	if o.waits(native.RoleCallVerbClaim) > 0 {
		o.sees("the host claims (by force %t) while a claim has to wait", byForce)
	}
	o.movedAt, o.claimedAt = time.Now(), time.Now()
	o.wanted, o.wish = true, wish{''')
r('''func (o *lateOrder) lastWord() nativeclient.WordKind {''','''// waits says how long the service still has to wait for a call of the verb, by its own word.
func (o *lateOrder) waits(verb string) time.Duration { return time.Until(o.heldAt[verb]) }

const (
	mostPause = 100 * time.Second
	mostDoubt = 8 * time.Second
)

// judgesDue judges what has not happened: an open wish and a pending role always have a call to come, and the host
// hears of a holder that the library was told of.
func (o *lateOrder) judgesDue() {
	last, since := o.lastWord(), func(at time.Time) time.Duration {
		for _, x := range []time.Time{o.heldAt[native.RoleCallVerbClaim], o.heldAt[native.RoleCallVerbRead], o.heldAt[native.RoleCallVerbRelease], o.dialed} {
			if x.After(at) {
				at = x
			}
		}
		return time.Since(at)
	}
	told := o.known.top != 0 && o.known.over && o.known.holder != nobodyKnown && o.known.holder != againKnown && o.known.holder != twinKnown && o.known.holder != mineKnown
	switch {
	case o.early != "" || o.ended || !o.wanted || o.releasing:
	case o.wish.open && since(o.movedAt) > mostPause:
		o.early = "the host's wish is open, and for a hundred seconds nothing goes out for it"
	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:
		o.early = "the role is pending, and for a hundred seconds no claim goes out"
	case last == nativeclient.WordHeld && told && !o.known.either && since(o.turned) > mostDoubt:
		o.early = "the library was told by the answer to " + o.known.by + " that its epoch is over, and the host still has no other word than held"
	}
}

func (o *lateOrder) lastWord() nativeclient.WordKind {''')
# judgesClaim: named wait
r('''	case o.ended:
		o.early = "a claim goes out after the host has ended the program"
''','''	case o.ended:
		o.early = "a claim goes out after the host has ended the program"
	case o.waits(native.RoleCallVerbClaim) > 0:
		o.early = "a claim goes out before the wait is over that the service named"
	case o.wish.open && o.wish.asks && !byForce:
		o.early = "a claim goes out after an overtaken held, and the library has not asked who holds the role"
''')
r('''	if o.wish.open && (byForce == o.wish.byForce || o.wish.goes.IsZero()) {''','''	if byForce {
		o.sees("a claim by force goes with an epoch: %t", q.claim.IfEpoch != nil)
	}
	if o.wish.open && (byForce == o.wish.byForce || o.wish.goes.IsZero()) {''')
r('''		if won && !stands && o.known.over && (o.known.holder == nobodyKnown || o.known.holder == againKnown) {
			o.wish.byForce = false
			return
		}
		if won || a.Result''','''		if won && !stands {
			switch o.known.holder {
			case nobodyKnown, againKnown, "":
				o.sees("a held for the wish is overtaken, and the holder is %q", o.known.holder)
				o.wish.byForce, o.wish.asks = false, o.known.holder == ""
				return
			}
			o.sees("a held for the wish is overtaken, and another session holds the role")
		}
		if won || a.Result''')
r('''won && !stands && o.known.holder == ""
''','''false
''')
r('''	case c.q.Verb == native.RoleCallVerbRead && o.wish.byForce && !c.beat:
		a, err := native.DecodeRoleLeaseRead(c.raw)
		if err != nil {
			o.t.Fatal(err)
		}
		if a.Holder == nil || a.HolderEpoch < was.top || a.HolderEpoch == was.top && was.over && a.Holder.Session == mySession {
			return
		}
		if mine := a.Holder.Session == mySession && !a.Holder.HandedBack; mine && o.wish.goes.IsZero() || !mine && o.wish.blind {
			o.wish.open, o.wish.held = false, mine
		}
''','''	case c.q.Verb == native.RoleCallVerbRead && (o.wish.byForce || o.wish.asks):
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
		case a.Holder == nil:
			o.wish.nobody = o.wish.nobody || o.wish.goes.IsZero()
			return
		case a.HolderEpoch < was.top || a.HolderEpoch == was.top && was.over && a.Holder.Session == mySession:
			return
		}
		mine := a.Holder.Session == mySession && !a.Holder.HandedBack
		switch waited := o.wish.goes.IsZero() || o.waits(native.RoleCallVerbClaim) > 0 || o.wish.blind; {
		case mine && o.wish.goes.IsZero() && !c.beat:
			o.sees("the read before a claim by force names the session itself")
			o.wish.open, o.wish.held = false, true
		case !mine && (o.wish.blind || o.wish.nobody && waited) && lateHolder(a.Holder) != twinKnown:
			o.sees("a read names another holder while a claim by force without an epoch waits or has no answer")
			o.wish.open, o.wish.held = false, false
		}
''')
r('''	case w == nativeclient.WordLost && mine:''','''	case w == nativeclient.WordPending && o.known.holder != twinKnown:
		o.early = "the host hears pending, and no answer has named another process of the session"
	case w == nativeclient.WordLost && mine:''')
r('''func (o *lateOrder) judgesWord(w nativeclient.WordKind) {
''','''func (o *lateOrder) judgesWord(w nativeclient.WordKind) {
	o.sees("the host hears %s", w)
''')
# answers accepted
r('''				if o := p.o; o.known.top != was.top || o.known.over != was.over || o.known.holder != was.holder {
					o.turned = time.Now()
				}
			}
			if p.c.q.Verb != native.RoleCallVerbClaim {
				return
			}
''','''				if o := p.o; o.known.top != was.top || o.known.over != was.over || o.known.holder != was.holder {
					o.turned = time.Now()
				}
				p.o.notes(p.c, isLast, was)
			}
			if wait := namedWait(p.c.raw); wait > 0 {
				p.o.sees("a %s is told to wait", p.c.q.Verb)
				if till := time.Now().Add(wait); p.c.number == p.o.count[p.c.q.Verb] && p.c.rights == p.o.rights && till.After(p.o.heldAt[p.c.q.Verb]) {
					p.o.heldAt[p.c.q.Verb] = till
				}
				if at := time.Now().Add(wait * 5 / 4); p.c.q.Verb == native.RoleCallVerbRead && at.After(p.o.until) {
					p.o.until = at
				}
			}
			if p.c.q.Verb == native.RoleCallVerbRelease && namedWait(p.c.raw) == 0 {
				p.o.releasing = false
			}
			if p.c.q.Verb != native.RoleCallVerbClaim {
				return
			}
''')
r('''type lateEvent struct {''','''func namedWait(raw []byte) time.Duration {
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
		case a.Result == native.RoleClaimResultRefused:
			o.sees("a refusal by %s%s", map[string]string{mineKnown: "the session itself", twinKnown: "its other process", nobodyKnown: "nobody"}[lateHolder(a.Holder)], late)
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

type lateEvent struct {''')
r('''	return &latePending{c: c, o: o}
''','''	return o.waitsFor(c)
''')
r('''func (o *lateOrder) with(do func()) {''','''func (o *lateOrder) waitsFor(c *lateCall) *latePending {
	o.open = append(o.open, c)
	return &latePending{c: c, o: o}
}

func (o *lateOrder) with(do func()) {''')
r('''func (p *latePending) Answer(ctx context.Context) ([]byte, error) {
''','''func (p *latePending) Answer(ctx context.Context) ([]byte, error) {
	defer p.o.with(func() { p.o.open = slices.DeleteFunc(p.o.open, func(x *lateCall) bool { return x == p.c }) })
''')
r('''	case last == nativeclient.WordPending:
		return ""
	case waits''','''	case last == nativeclient.WordPending && o.known.holder == twinKnown:
		return ""
	case waits''')
# split the play
r('''func playLateOrder(t *testing.T, seed uint64) (wrong, how string, trace []string) {
	var roles []nativeclient.Role
	draw := rand.New(rand.NewPCG(seed, 9024))
	starts := draw.IntN(7)
	if starts > 0 {
		roles = append(roles, reviewer)
	}
	how = []string{flowsOn, flowsOn, flowsLong, programEnds}[draw.IntN(4)]
	r := newRig(t, roles...)
	o := &lateOrder{t: t, r: r, rand: draw, begun: time.Now(), flows: starts > 1, count: map[string]int{}, callsAt: map[string][]time.Time{}, atMost: lateAtMost}
''','''func newLateOrder(t *testing.T, draw *rand.Rand, how string, roles ...nativeclient.Role) *lateOrder {
	r := newRig(t, roles...)
	o := &lateOrder{t: t, r: r, rand: draw, begun: time.Now(), count: map[string]int{}, callsAt: map[string][]time.Time{}, heldAt: map[string]time.Time{}, seen: map[string]bool{}, atMost: lateAtMost}
''')
r('''		})
	}
	if starts > 0 {
		o.wants(false)
	}
	if starts == twinHolds {''','''		})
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
	o.flows = starts > 1
	if starts == twinHolds {''')
r('''	if o.early != "" {
		return o.early, how, o.traced
	}
	return o.finds(how, wants, spokeAt, gaveUpAt), how, o.traced
''','''	o.with(o.judgesDue)
	if o.early != "" {
		return o.early, how, o
	}
	return o.finds(how, wants, spokeAt, gaveUpAt), how, o
''')
r('''		e.do(o)
		after(time.Duration(draw.IntN(3)) * 2 * lag)
''','''		e.do(o)
		after(time.Duration(draw.IntN(3)) * 2 * lag)
		o.with(o.judgesDue)
''')
r('''			found, shortest := map[string]int{}, map[string][]string{}
''','''			found, shortest, seen := map[string]int{}, map[string][]string{}, map[string]int{}
''')
r('''					wrong, how, trace := playLateOrder(t, (first+i)*shares+share)
''','''					wrong, how, o := playLateOrder(t, (first+i)*shares+share)
					trace := o.traced
					for what := range o.seen {
						seen[what]++
					}
''')
r('''			for wrong, n := range found {''','''			for what, n := range seen {
				fmt.Printf("SEEN %d %s\\n", n, what)
			}
			for wrong, n := range found {''')
r('import (\n','import (\n\t"encoding/json"\n')
open(f,'w').write(t)
