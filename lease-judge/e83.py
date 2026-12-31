D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('		} else if o.repeats && o.counts {\n','		} else if o.repeats && o.counts && !first {\n')
# a claim that has no answer keeps its own pauses
r('o.claimedAt.Before(o.wish.found) && o.waits(native.RoleCallVerbClaim) <= 0 &&','o.claimedAt.Before(o.wish.found) && (o.claimHeard || since(o.claimedAt) > 40*time.Second) && o.waits(native.RoleCallVerbClaim) <= 0 &&')
# a program that ends cannot ask while its read has to wait
r('&& !o.restoredAt.After(latest(o.lookAt, o.claimedAt)):','&& !o.restoredAt.After(latest(o.lookAt, o.claimedAt)) && !time.Now().Before(o.mostAt[native.RoleCallVerbRead]):')
# the first epoch that a look gave may stay the one that the claim names
r('''			if o.wish.goes.IsZero() {
				o.wish.looked = a.HolderEpoch
			}
''','''			if o.wish.goes.IsZero() {
				o.wish.looks1(a.HolderEpoch)
			}
''')
r('''		if o.wish.goes.IsZero() {
			o.wish.looked = a.HolderEpoch
		}
''','''		if o.wish.goes.IsZero() {
			o.wish.looks1(a.HolderEpoch)
		}
''')
r('(q.claim.IfEpoch == nil || *q.claim.IfEpoch != o.wish.looked):','(q.claim.IfEpoch == nil || *q.claim.IfEpoch != o.wish.looked && *q.claim.IfEpoch != o.wish.lookedFirst):')
r('''func (o *lateOrder) wants(byForce bool) {
''','''// looks1 notes the epoch that a look has given before the claim by force went.
func (w *wish) looks1(epoch uint64) {
	if w.looked = epoch; w.lookedFirst == 0 {
		w.lookedFirst = epoch
	}
}

func (o *lateOrder) wants(byForce bool) {
''')
r('''	looks bool
	after int
''','''	looks bool
	// lookedFirst is the first epoch that a look has given: the claim may name it at each try, or the newest.
	lookedFirst uint64
	after       int
''')
r('''			o.sees("a read names another holder while a claim by force without an epoch waits or has no answer")
			o.wish.open, o.wish.held = false, false
''','''			o.sees("a read names another holder while a claim by force without an epoch waits or has no answer")
			o.wish.open, o.wish.held, o.wish.goesOn = false, false, o.wish.goes.IsZero()
''')
# the tenth check: a holder that an answer has named since the host's word is told
r('''	mayName   string
''','''	mayName string
	// named is the holder that a read has named since the host's last word and under the present rights, and namedAt when it first
	// did.
	named   string
	namedAt time.Time
''')
r('''				p.o.endsWish(p.c, isLast, was)
''','''				p.o.endsWish(p.c, isLast, was)
				p.o.hearsName(p.c)
''')
r('''func (o *lateOrder) spokeNow() bool {
''','''// hearsName notes the holder that a read has named since the host's last word, under the present rights.
func (o *lateOrder) hearsName(c *lateCall) {
	switch {
	case c.q.Verb != native.RoleCallVerbRead || c.rights != o.rights || c.serial <= o.wish.after || !o.isLast(c) || namedWait(c.raw) > 0:
	case !o.known.isOther() || o.known.either || o.known.holder == unseenKnown:
		o.named, o.namedAt = "", time.Time{}
	case o.named != o.known.holder:
		o.named, o.namedAt = o.known.holder, time.Now()
	}
}

// unnamed says that the host has not heard of the holder that a read has named since its last word, though no claim is out.
func (o *lateOrder) unnamed() bool {
	if o.named == "" || o.named != o.known.holder || o.wish.byForce || o.barredUnder == o.rights+1 || time.Since(o.namedAt) < 10*time.Second || !o.claimHeard && o.waits(native.RoleCallVerbClaim) <= 0 {
		return false
	}
	for _, w := range wordsOf(o.r, reviewer, nativeclient.WordLost) {
		if !w.At.Before(o.wish.since) && lateHolder(w.Holder) == o.named {
			return false
		}
	}
	return true
}

func (o *lateOrder) spokeNow() bool {
''')
r('''	case how == flowsLong && !waits && !releases && !o.releasing && o.wish.open && !o.wish.told && !o.known.isMine() &&''','''	case o.unnamed():
		return "a read has named the holder since the host's last word, and the host has not heard it"
	case how == flowsLong && !waits && !releases && !o.releasing && o.wish.open && !o.wish.told && !o.known.isMine() &&''')
r('''		if err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			o.sees("a read after the host's soft claim''','''		if err == nil && o.known.isOther() && lateHolder(a.Holder) == o.known.holder && o.waits(native.RoleCallVerbClaim) > 0 {
			o.sees("a read names another session while the host's soft claim waits for a named time")
			o.wish.open, o.wish.held = false, false
			return
		}
		if err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			o.sees("a read after the host's soft claim''')
i=t.index('	o.wanted, o.wish = true, wish{open: true'); t=t[:i]+'	o.named, o.namedAt = "", time.Time{}\n'+t[i:]
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S11 the host's claim has to wait, and the looks name a holder that it knew before", "the reviewer on the form, 30 December; version 84, rule 11", "none", 90, "claim@110-111 waits 1800", "0 B takes, 1 host claim, 95 narrow, 100 host claim, 110 full again", 800},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
