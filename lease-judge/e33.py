D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('''// lowers says whether a read names a lower epoch than the one that the library knew when the read went out, while this
// session does not hold the role: the leases have come back from a restore, and that epoch is the known one from now on.
func (k known) lowers(c *lateCall, epoch uint64) bool {
	return c.q.Verb == native.RoleCallVerbRead && epoch != 0 && epoch < k.top && c.knew == k.top && (k.holder != mineKnown || k.over)
}
''','''// lowers says whether a read names a lower epoch than the highest one, which the library knew when the read went out: the
// service goes by an older lease. What it says of the holder counts then. The highest epoch stays as it is.
func (k known) lowers(c *lateCall, epoch uint64) bool {
	return c.q.Verb == native.RoleCallVerbRead && epoch != 0 && epoch < k.top && c.knew == k.top
}

func (k known) isMine() bool { return k.holder == mineKnown && !k.over }
''')
r('''	case k.lowers(c, epoch):
		*k = known{top: epoch, holder: holder, asked: c.q.At, over: true, by: c.q.Verb}
	case epoch > k.top:
		*k = known{top: epoch,''','''	case k.lowers(c, epoch):
		if !k.isMine() && holder != mineKnown && !c.q.At.Before(k.asked) {
			k.holder, k.at, k.asked, k.by, k.released = holder, epoch, c.q.At, c.q.Verb, false
		}
	case epoch > k.top:
		*k = known{top: epoch, at: epoch,''')
r('''		k.holder, k.asked, k.over, k.by = holder, c.q.At, k.over || holder != mineKnown, c.q.Verb
''','''		k.holder, k.at, k.asked, k.over, k.by = holder, epoch, c.q.At, k.over || holder != mineKnown, c.q.Verb
''')
r('''				k.holder, k.over, k.by, k.asked, k.refusal = holder, true, c.q.Verb, time.Now(), c.q.At
''','''				k.holder, k.at, k.over, k.by, k.asked, k.refusal = holder, 0, true, c.q.Verb, time.Now(), c.q.At
''')
r('''	released bool
}''','''	released bool
	// at is the epoch under which the holder was named, or 0 where an answer named the holder alone.
	at uint64
}''')
# one soft claim
r('''	twins                    bool
''','''	twins                    bool
	checkBy                  time.Time
''')
r('''func (o *lateOrder) hearsAgain(c *lateCall, was known) {
''','''func (o *lateOrder) hearsAgain(c *lateCall, was known) {
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && o.known.isMine() && o.known.lowers(c, a.HolderEpoch) && o.wanted && o.isLast(c) {
		o.sees("a read names a lower epoch while the session holds the role")
		o.newsAt = time.Now()
		if o.checkBy.IsZero() {
			o.checkBy = time.Now().Add(8 * time.Second)
		}
	}
''')
r('''	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:''','''	case !o.checkBy.IsZero() && o.known.isMine() && o.waits(native.RoleCallVerbClaim) <= 0 && since(o.checkBy) > 0:
		o.early = "a read has named a lower epoch than the one of the hold, and no claim asks whether the hold stands"
	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:''')
r('''		o.judgesClaim(q)
''','''		o.judgesClaim(q)
		o.checkBy = time.Time{}
''')
r('''	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0 && *q.claim.IfEpoch != o.wish.epoch:''','''	case byForce && q.claim.IfEpoch != nil && o.wish.epoch == 0 && o.known.at != 0 && o.known.holder != nobodyKnown && !o.known.either && *q.claim.IfEpoch != o.known.at:
		o.early = fmt.Sprintf("a claim by force names the epoch %d, and the holder that the library knows of has %d", *q.claim.IfEpoch, o.known.at)
	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0 && *q.claim.IfEpoch != o.wish.epoch:''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
import re
s,n=re.subn(r'\t\{"V19 [^\n]*\n\t\{"V20 [^\n]*\n','''\t{"V19 the service goes by an older lease, which is free", "version 82, K3", "held", 90, "", "5 save, 10 B takes, 10 push, 20 restored, 20.5 free, 21 host force", 200},
\t{"V20 a hold, and the service goes by another's older lease", "version 82, K3", "none", 90, "", "0 B takes, 1 save, 2 free, 3 host claim, 80 restored", 330},
\t{"V21 a hold, and the service goes by an older lease, which is free", "version 82, K3", "none", 90, "", "0 B takes, 1 save, 2 free, 3 host claim, 80 restored, 80.1 free", 330},
''',s); assert n==1
open(D+'late_scripts_test.go','w').write(s)
