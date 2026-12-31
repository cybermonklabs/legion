import re
f='/legion/scratch/tmp/t9024/plan360/endings/late/late_orders_test.go'; t=open(f).read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:90]); t=t.replace(a,b)
# what counts
r('func (k *known) names(c *lateCall, epoch uint64, holder string) {\n	switch {\n	case epoch > k.top:\n','func (k *known) names(c *lateCall, epoch uint64, holder string) {\n	switch {\n	case epoch > k.top:\n')
# the wish of the host
i=t.index('type lateOrder struct {'); j=t.index('\n}',i); body=t[i:j]
for x in ('asked','answered','carried'): body=re.sub(r'\n\t%s +\S+'%x,'',body)
t=t[:i]+body+'\n	wish     wish'+t[j:]
i=t.index('// claimsAlone says whether'); j=t.index('func (o *lateOrder) answers(',i)
t=t[:i]+'''// wish is what the host asked for last. Only a definite answer to a call that went out for it ends it (rule 4).
type wish struct {
	open, byForce bool
	since         time.Time
	first         int
	goes          time.Time
}

func (o *lateOrder) wants(byForce bool) {
	o.wish = wish{open: true, byForce: byForce, since: time.Now(), first: o.count[native.RoleCallVerbClaim] + 1}
}

// judgesClaim judges a claim as it goes out.
func (o *lateOrder) judgesClaim(q request) {
	last := nativeclient.WordKind("nothing")
	for _, w := range o.r.host.heard(reviewer) {
		if w != nativeclient.WordStill && w != nativeclient.WordMoves {
			last = w
		}
	}
	byForce := q.claim.Mode == native.RoleClaimModeHard
	switch {
	case o.early != "":
	case !o.wish.open && last == nativeclient.WordLost:
		o.early = "the library claims by itself after the host heard that the role is lost"
	case byForce && q.claim.IfEpoch == nil && o.known.top != 0 && o.known.holder != nobodyKnown:
		o.early = fmt.Sprintf("a claim by force names no epoch, and the library knows of %d and its holder", o.known.top)
	}
	if o.wish.open && (byForce == o.wish.byForce || o.wish.goes.IsZero()) {
		o.wish.goes = time.Now()
	}
}

// endsWish takes in what an answer that reached the library says to the host's last wish.
func (o *lateOrder) endsWish(c *lateCall, isLast bool, was known) {
	switch {
	case !o.wish.open || c.q.At.Before(o.wish.since):
	case c.q.Verb == native.RoleCallVerbClaim && c.number >= o.wish.first:
		a, err := native.DecodeRoleClaimAnswer(c.raw)
		if err != nil {
			o.t.Fatal(err)
		}
		held := a.Result == native.RoleClaimResultHeld && (a.HolderEpoch > was.top || a.HolderEpoch == was.top && !was.over)
		if held || a.Result == native.RoleClaimResultRefused && isLast {
			o.wish.open = false
		}
	case c.q.Verb == native.RoleCallVerbRead && o.wish.byForce:
		a, err := native.DecodeRoleLeaseRead(c.raw)
		if err != nil {
			o.t.Fatal(err)
		}
		if a.Holder == nil || a.HolderEpoch < was.top || a.HolderEpoch == was.top && was.over && a.Holder.Session == mySession {
			return
		}
		if mine := a.Holder.Session == mySession && !a.Holder.HandedBack; mine || !o.wish.goes.IsZero() {
			o.wish.open = false
		}
	}
}

// judgesWord judges a word as the host hears it.
func (o *lateOrder) judgesWord(w nativeclient.WordKind) {
	mine := o.known.holder == mineKnown && !o.known.over
	switch {
	case o.early != "":
	case w == nativeclient.WordHeld && !mine:
		o.early = "the host hears held, and the library was told that its epoch is over"
	case w == nativeclient.WordLost && mine:
		o.early = "the host hears lost, and the library was told by the answer to " + o.known.by + " that the session holds the role"
	}
}

'''+t[j:]
i=t.index('	if q.Verb == native.RoleCallVerbClaim {\n		if o.early == "" && o.claimsAlone()'); j=t.index('	how := quick\n',i)
t=t[:i]+'	if q.Verb == native.RoleCallVerbClaim {\n		o.judgesClaim(q)\n	}\n'+t[j:]
r('	if c.q.Verb == native.RoleCallVerbClaim && c.number == o.count[c.q.Verb] {\n		o.answered = len(o.r.host.heard(reviewer))\n	}\n','')
r('o.with(func() { o.asked, o.carried = len(o.r.host.heard(reviewer)), false })','o.with(func() { o.wants(name == wordForce) })')
r('				p.o.known.takes(p.o.t, p.c, p.c.number == p.o.count[p.c.q.Verb])\n','				was, isLast := p.o.known, p.c.number == p.o.count[p.c.q.Verb]\n				p.o.known.takes(p.o.t, p.c, isLast)\n				p.o.endsWish(p.c, isLast, was)\n')
r('			o.says("  the host hears %s", w.Kind)\n','			o.says("  the host hears %s", w.Kind)\n			o.judgesWord(w.Kind)\n')
r('	r.start(t)\n	after(time.Second)\n','	if starts > 0 {\n		o.wants(false)\n	}\n	r.start(t)\n	after(time.Second)\n')
r('	case !wants, how == programEnds, how == flowsOn && o.known.either:\n		return ""\n','''	case !wants, how == programEnds:
		return ""
	case !waits && o.unheard():
		return "the host's last claim has had no word since it went out"
	case how == flowsOn && o.known.either:
		return ""
''')
r('func playLateOrder(','''// unheard says whether the host still waits for the word on its last claim.
func (o *lateOrder) unheard() bool {
	since := o.wish.goes
	if since.IsZero() {
		since = o.wish.since
	}
	held := false
	for _, w := range o.words {
		switch w.kind {
		case nativeclient.WordStill, nativeclient.WordMoves:
			continue
		}
		if held = w.kind == nativeclient.WordHeld; !w.at.Before(since) {
			return false
		}
	}
	return !o.wish.since.IsZero() && !held
}

func playLateOrder(''')
r('			o.judgesWord(w.Kind)\n','			o.judgesWord(w.Kind)\n			o.words = append(o.words, wordAt{w.Kind, time.Now()})\n')
i=t.index('type lateOrder struct {'); j=t.index('\n}',i); t=t[:j]+'\n	words    []wordAt'+t[j:]
r('type lateOrder struct {','type wordAt struct {\n	kind nativeclient.WordKind\n	at   time.Time\n}\n\ntype lateOrder struct {')
# by whom it was refused; not allowed is a word as well
r('word(4, true, wordClaim), word(1, false, wordForce),','word(4, true, wordClaim), word(2, false, wordForce),')
r('	{1, false, "the leases are lost", always,','	{2, false, "the leases are lost", always,')
open(f,'w').write(t)
