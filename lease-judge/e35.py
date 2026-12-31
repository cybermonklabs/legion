D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
# 1 and 3: known
r('''func (k *known) ends(c *lateCall, holder string) {
	if c.q.Epoch == k.top && !k.over {
''','''func (k *known) ends(c *lateCall, holder string) {
	if c.q.Epoch == k.top && !k.over {
		k.superseded = holder == ""
''')
r('''	released bool
''','''	released bool
	// superseded says that a service has ended the epoch for a newer one: the host has to hear of the loss (rule 8).
	superseded bool
''')
r('''		case a.Result == native.RoleClaimResultHeld:
			k.names(c, a.HolderEpoch, mineKnown)
''','''		case a.Result == native.RoleClaimResultHeld:
			if a.HolderEpoch < k.top && c.knew == k.top && k.isMine() {
				k.over, k.holder, k.by = true, againKnown, c.q.Verb
			}
			k.names(c, a.HolderEpoch, mineKnown)
''')
# 12
r('''		before := *k
		defer func() {
''','''		before, both := *k, false
		defer func() {
''')
r('''isLast && before.either && !changed && a.HolderEpoch != k.top
		}()''','''isLast && before.either && !changed && a.HolderEpoch != k.top || both
		}()''')
r('''		default:
			k.names(c, a.HolderEpoch, lateHolder(a.Holder))
		}
''','''		case k.at == 0 && k.isOther() && !k.refusal.IsZero() && !c.q.At.Before(k.refusal) && a.HolderEpoch <= k.top && lateHolder(a.Holder) != k.holder && lateHolder(a.Holder) != mineKnown:
			// Rule 2 gives two answers here: the refusal has named a later holder, and this question went out later.
			both = true
		default:
			k.names(c, a.HolderEpoch, lateHolder(a.Holder))
		}
''')
# state
r('''	checkBy                  time.Time
''','''	checkBy                  time.Time
	superAt, againHeard      time.Time
	owesLoss                 bool
	letsOut                  []int
	doneFor                  map[uint64]bool
	lastSaid                 wordAt
	lastHolder               string
	lastOpen                 bool
	looks                    bool
	lookAt                   time.Time
''')
r('seen: map[string]bool{}, atMost','seen: map[string]bool{}, doneFor: map[uint64]bool{}, looks: how == flowsLong, atMost')
# goes
r('''	o.judgesDue()
	o.judgesPace(q.Verb)
	if q.Verb == native.RoleCallVerbRelease {
''','''	o.judgesDue()
	o.judgesPace(q.Verb)
	o.judgesPlace(q.Verb, conn)
	if q.Verb == native.RoleCallVerbRead || q.Verb == native.RoleCallVerbClaim {
		o.lookAt = time.Now()
	}
	if q.Verb == native.RoleCallVerbRelease {
		o.letsOut = append(o.letsOut, o.count[q.Verb])
''')
r('''// judgesClaim judges a claim as it goes out.
''','''func (o *lateOrder) spokeNow() bool {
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
	if o.ended || verb == native.RoleCallVerbRead && o.known.superseded && time.Since(o.superAt) < 5*time.Second {
		return
	}
	for _, x := range o.open {
		if onHolder(x.q.Verb) && x.conn == conn && x.rights == o.rights && time.Since(x.q.At) < 5*time.Second-time.Millisecond {
			o.early = "a " + verb + " goes out beside a " + x.q.Verb + " that has not had its five seconds"
			return
		}
	}
}

// judgesClaim judges a claim as it goes out.
''')
r('''	case o.waits(native.RoleCallVerbClaim) > 0:
		o.early = "a claim goes out before''','''	case !o.wanted && !o.spokeNow():
		o.early = "a claim goes out, and the host has given the role up"
	case len(o.letsOut) > 0 && !o.spokeNow():
		o.early = "a claim goes out while a release has no answer"
	case o.owesLoss && !o.wish.open:
		o.early = "the library claims by itself after superseded, and the host has not heard of the loss"
	case o.again > 0 && time.Since(o.againAt) < time.Minute && time.Since(o.againHeard) < shortest && o.wish.served && latest(o.dialed, o.rightsAt).Before(o.againHeard):
		o.early = "a claim goes again at once, and the last one after a claim again is less than a minute old"
	case o.waits(native.RoleCallVerbClaim) > 0:
		o.early = "a claim goes out before''')
# wants
r('''	o.movedAt, o.claimedAt, o.claimBy = time.Now(), time.Now(), time.Time{}
''','''	o.movedAt, o.claimedAt, o.claimBy, o.owesLoss = time.Now(), time.Now(), time.Time{}, false
	if len(o.letsOut) == 0 {
		o.releasing = false
	}
''')
# 6
r('''	if time.Since(o.againAt) >= time.Minute {
		o.again = 0
	}
''','''	if time.Since(o.againAt) >= time.Minute {
		o.again = 0
	}
	for _, at := range o.callsAt[native.RoleCallVerbClaim] {
		if time.Since(at) < time.Minute {
			count++
		}
	}
''')
r('''min(o.again, 5)]
''','''min(max(o.again, count), 5)]
''')
r('''func (o *lateOrder) owesClaim() {
''','''func (o *lateOrder) owesClaim() {
	o.againHeard = time.Now()
	count := 0
''')
r('''	o.claimBy = time.Now().Add(pause*5/4 + 1500*time.Millisecond)
''','''	o.claimBy = time.Now().Add(pause*5/4 + 1500*time.Millisecond)
	for _, x := range o.open {
		if x.q.Verb == native.RoleCallVerbRead || x.q.Verb == native.RoleCallVerbRelease {
			o.claimBy = latest(o.claimBy, x.q.At.Add(6500*time.Millisecond))
		}
	}
''')
# 7
r('''	told := o.known.top != 0 && (o.known.isOther() || o.known.over && o.known.holder == "")
''','''	told := o.known.top != 0 && (o.known.isOther() || o.known.over && (o.known.holder == "" || o.known.superseded))
	if o.early == "" && !o.ended && o.looks && o.wanted && o.waits(native.RoleCallVerbRead) <= 0 && since(latest(o.lookAt, o.wish.since)) > 2*o.beats+15*time.Second {
		o.early = "for two heartbeats no look goes out for the role"
	}
''')
# endsWish
r('''	case c.q.Verb == native.RoleCallVerbClaim && c.number >= o.wish.first:
''','''	case c.q.Verb == native.RoleCallVerbClaim && c.number >= o.wish.first && (!o.wish.byForce || c.q.claim.Mode == native.RoleClaimModeHard):
''')
r('''			case a.HolderEpoch == was.top && c.q.At.After(was.since):
				o.sees("a held of an epoch that was over when its claim went out")
				o.still, o.stillAt = a.HolderEpoch, time.Now()
				return
''','''			case (a.HolderEpoch == was.top || c.knew == was.top) && c.q.At.After(was.since):
				return
''')
r('''			o.wish.open, o.wish.held = false, stands
		}
''','''			o.wish.open, o.wish.held = false, stands || o.known.isMine()
		}
''')
r('''		case a.Holder == nil:
			if a.HolderEpoch == 0''','''		case lateHolder(a.Holder) == nobodyKnown:
			if a.HolderEpoch == 0''')
# findsStill: claims too
r('''func (o *lateOrder) findsStill(c *lateCall, was known) {
''','''func (o *lateOrder) findsStill(c *lateCall, was known) {
	if a, err := native.DecodeRoleClaimAnswer(c.raw); c.q.Verb == native.RoleCallVerbClaim && err == nil && a.Result == native.RoleClaimResultHeld && (a.HolderEpoch == was.top && was.over || a.HolderEpoch < was.top && c.knew == was.top) && c.q.At.After(was.since) {
		o.sees("a held of an epoch that was over when its claim went out")
		o.still, o.stillAt = a.HolderEpoch, time.Now()
	}
''')
# Answer
r('''				p.o.hearsAgain(p.c, was)
			}
''','''				if o := p.o; o.wish.open && o.wish.byForce && !o.wish.goes.IsZero() && o.known.isOther() && (o.known.holder != was.holder || o.known.top != was.top) {
					o.wish.mayEnd = true
				}
				if o := p.o; o.known.superseded && !was.superseded {
					o.superAt, o.owesLoss = time.Now(), o.wanted && !o.wish.open && o.lastWord(o.saidBefore) == nativeclient.WordHeld
				} else if o.known.isMine() {
					o.owesLoss = false
				}
				if o := p.o; p.c.q.Verb == native.RoleCallVerbRelease && namedWait(p.c.raw) == 0 && !o.doneFor[p.c.q.Epoch] {
					o.doneFor[p.c.q.Epoch], o.newsAt = true, time.Now()
				}
				p.o.hearsAgain(p.c, was)
			}
''')
r('''			if p.c.q.Verb == native.RoleCallVerbRelease && namedWait(p.c.raw) == 0 {
				p.o.releasing = false
			}
''','''			if o := p.o; p.c.q.Verb == native.RoleCallVerbRelease {
				if o.letsOut = slices.DeleteFunc(slices.Clone(o.letsOut), func(n int) bool { return n == p.c.number }); namedWait(p.c.raw) == 0 {
					o.letsOut, o.releasing = nil, false
				}
				if o.wanted && len(o.letsOut) == 0 {
					o.releasing = false
				}
			}
''')
r('''	found    time.Time
''','''	found    time.Time
	// mayEnd says that a claim by force with an epoch is overtaken by a newer holder: the wish may end with that word, or
	// the same request goes again and is refused.
	mayEnd bool
''')
# words
r('''	wrong := o.wrongWord(o.known, w, holder)
''','''	if w == nativeclient.WordHeld || w == nativeclient.WordPending || w == nativeclient.WordLost {
		last, lastHolder, open := o.lastSaid, o.lastHolder, o.lastOpen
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
		}
		if w != nativeclient.WordHeld {
			o.owesLoss = false
		}
		if w == nativeclient.WordHeld && o.wish.open && o.wish.byForce && o.known.isMine() {
			o.wish.open, o.wish.held = false, true
		}
		if w == nativeclient.WordLost && o.wish.open && o.wish.mayEnd && holder == o.known.holder {
			o.wish.open = false
		}
	}
	wrong := o.wrongWord(o.known, w, holder)
''')
r('''		case wordRelease:
			o.with(func() { o.wanted, o.saidBefore = false, len(o.words) })
''','''		case wordRelease:
			o.with(func() { o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = false, len(o.words), false, wordAt{} })
''')
r('''		case wordBack:
			o.with(func() { o.wanted, o.saidBefore = false, len(o.words) })
''','''		case wordBack:
			o.with(func() { o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = false, len(o.words), false, wordAt{} })
''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='			o.gaveUp, o.wanted, o.saidBefore = o.spoke, false, len(o.words)\n'; assert s.count(a)==1
s=s.replace(a,'			o.gaveUp, o.wanted, o.saidBefore, o.owesLoss, o.lastSaid = o.spoke, false, len(o.words), false, wordAt{}\n')
a='	{"F1 a release waits'; assert s.count(a)==1
s=s.replace(a,'''	{"R1 a held of an older lease, softly", "the reader, 1", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored, 85 host claim", 330},
	{"R3 superseded, and nobody has the role any more", "the reader, 3; version 81, K17", "held", 90, "", "10 B takes, 10 free, 10 push", 330},
	{"R4 a claim beside a release", "the reader, 4; version 81, K5.1", "held", 90, "release@10 arrives 30, release@10 quick", "10 host release, 11 host claim", 200},
	{"R7 a claim waits half an hour, and an earlier try has won", "the reader, 7; version 81, K22.1", "none", 90, "claim@0 arrives 6 answers 500, claim@5 waits 1800", "0 host claim", 400},
	{"R15 a release waits, and the host claims", "the reader, 15; version 81, K5.3", "held", 90, "release@10 waits 60", "10 host release, 11 host claim", 200},
'''+a)
open(D+'late_scripts_test.go','w').write(s)
