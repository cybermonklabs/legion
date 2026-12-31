D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('''		if time.Since(o.hurried[verb]) < time.Minute {
''','''		again := verb == native.RoleCallVerbClaim || o.wish.open && o.wish.byForce && !o.wish.nobody.IsZero()
		if !again || time.Since(o.hurried[verb]) < time.Minute {
''')
r('goes again at once a second time in a minute, and nothing new has come"','goes again at once, and nothing new has come since the last one went"')
r('	hurried                  map[string]time.Time\n','	hurried                  map[string]time.Time\n	claimBy, againAt         time.Time\n	again                    int\n')
# due claims
r('''		o.movedAt, o.claimedAt = time.Now(), time.Now()
	case q.Verb == native.RoleCallVerbRead && o.wish.byForce && !c.beat:''','''		if o.movedAt, o.claimedAt = time.Now(), time.Now(); !o.claimBy.IsZero() {
			o.claimBy, o.againAt, o.again = time.Time{}, time.Now(), o.again+1
		}
	case q.Verb == native.RoleCallVerbRead && o.wish.byForce && !c.beat:''')
r('''// judgesDue judges what''','''// owesClaim notes that an answer has said "claim again" in one of its three forms, and when the claim has to go: at once
// after a quiet minute, and else with the pauses of rule 10.
func (o *lateOrder) owesClaim() {
	if time.Since(o.againAt) >= time.Minute {
		o.again = 0
	}
	pause := []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second}[min(o.again, 5)]
	o.claimBy = time.Now().Add(pause*5/4 + 1500*time.Millisecond)
}

// isOther says whether the library knows of another session that holds the role.
func (k known) isOther() bool {
	return k.over && !slices.Contains([]string{nobodyKnown, againKnown, twinKnown, mineKnown, ""}, k.holder)
}

// judgesDue judges what''')
r('''	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:''','''	case !o.claimBy.IsZero() && !o.wish.byForce && !o.wish.asks && (o.wish.open || last == nativeclient.WordHeld) && since(o.claimBy) > 0:
		o.early = "the service has said that the role is to be claimed again, and no claim goes in its time"
	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:''')
r('''				p.o.findsStill(p.c, was)
''','''				p.o.findsStill(p.c, was)
				if o := p.o; o.wish.open && o.wish.byForce && (o.wish.blind || !o.wish.nobody.IsZero()) && o.known.isOther() && !o.known.either {
					o.wish.open, o.wish.held = false, false
				}
				p.o.hearsAgain(p.c, was)
''')
r('// findsStill takes in','''// hearsAgain takes in an answer after which the library claims the role again (rule 10).
func (o *lateOrder) hearsAgain(c *lateCall, was known) {
	if o.known.isOther() || o.known.holder == mineKnown && !o.known.over || o.known.holder == twinKnown {
		o.claimBy = time.Time{}
	}
	if slices.ContainsFunc(o.open, func(x *lateCall) bool { return x != c && x.q.Verb == native.RoleCallVerbClaim && time.Since(x.q.At) < 5*time.Second }) {
		return
	}
	switch {
	case c.q.Verb == native.RoleCallVerbClaim:
		if a, _ := native.DecodeRoleClaimAnswer(c.raw); a.Result == native.RoleClaimResultRefused && lateHolder(a.Holder) == mineKnown && o.isLast(c) {
			o.owesClaim()
		}
	case o.known.over && !was.over && (o.known.holder == againKnown || c.q.Verb == native.RoleCallVerbRead && o.known.holder == nobodyKnown):
		o.owesClaim()
	}
}

// findsStill takes in''')
# lost with its name
r('func (o *lateOrder) judgesWord(w nativeclient.WordKind) {\n','func (o *lateOrder) judgesWord(w nativeclient.WordKind, holder string) {\n')
r('			o.judgesWord(w.Kind)\n','			o.judgesWord(w.Kind, lateHolder(w.Holder))\n')
r('''	case w == nativeclient.WordLost && mine:''','''	case w == nativeclient.WordLost && o.known.isOther() && !o.known.either && holder != o.known.holder:
		o.early = "the host hears lost, and not to whom, and the library was told by the answer to " + o.known.by
	case w == nativeclient.WordLost && mine:''')
r('''	told := o.known.top != 0 && o.known.over && o.known.holder != nobodyKnown && o.known.holder != againKnown && o.known.holder != twinKnown && o.known.holder != mineKnown
''','''	told := o.known.top != 0 && (o.known.isOther() || o.known.over && o.known.holder == "")
''')
r('''	case !o.wish.open && o.known.over && o.known.holder != nobodyKnown && o.known.holder != againKnown && o.known.holder != twinKnown && o.known.holder != mineKnown && o.known.holder != "":
''','''	case !o.wish.open && o.known.isOther():
''')
open(D+'late_orders_test.go','w').write(t)
