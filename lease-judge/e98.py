D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''func (o *lateOrder) endsWish(c *lateCall, isLast bool, was known) {
''','''// mayFree says whether a try of a release of this epoch has no answer: it can free the role still, and a read that names the
// session with that epoch ends no wish.
func (o *lateOrder) mayFree(epoch uint64) bool { return len(o.letsOut) > 0 && o.lets == epoch }

func (o *lateOrder) endsWish(c *lateCall, isLast bool, was known) {
''')
r('''lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			o.sees("a read after the host's soft claim names the session itself")
''','''lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			if o.mayFree(a.HolderEpoch) {
				o.sees("a read after the host's soft claim names the session itself, and a release of that epoch has no answer")
				return
			}
			o.sees("a read after the host's soft claim names the session itself")
''')
r('''		mine := lateHolder(a.Holder) == mineKnown
		o.wish.readMine = mine
''','''		mine := lateHolder(a.Holder) == mineKnown && !o.mayFree(a.HolderEpoch)
		o.wish.readMine = mine
''')
r('''			o.sees("a read names another session with a higher epoch while a claim by force waits for a named time")
			o.wish.open, o.wish.held = false, false
''','''			o.sees("a read names another session with a higher epoch while a claim by force waits for a named time")
			o.wish.open, o.wish.held = false, false
		case o.wish.epoch != 0 && a.HolderEpoch > o.wish.epoch && o.known.holder == twinKnown && o.waits(native.RoleCallVerbClaim) > 0:
			o.sees("a read names another process of the session with a higher epoch while a claim by force waits for a named time")
			o.wish.byForce = false
''')
r('''if o.wish.told = !o.wish.byForce; o.wish.readMine''','''if o.wish.told = !o.wish.byForce && !o.mayFree(o.known.top); o.wish.readMine''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S24 the host claims behind a release that has to wait", "version 84, K5.7", "held", 90, "release@10 lost, release@14-17 waits 1800", "10 host release, 20 host claim", 2400},
	{"S25 a look names the session before its late release arrives", "version 84, K5.8", "held", 10, "release@10 unheard arrives 40, release@14-17 waits 60", "10 host release, 21 host claim", 400},
	{"S26 a claim by force has to wait, and nobody has the role any more", "version 84, K22.6, by force, nobody", "none", 90, "claim@5-6 waits 300", "1 B takes, 5 host force, 6 C takes, 7 free", 600},
	{"S27 the host's claim has to wait, and a look names the other process", "version 84, K22.6, the other process", "none", 90, "claim@5-6 waits 300", "5 host claim, 6 twin takes", 600},
	{"S28 the host claims what it has handed back, and has to wait", "version 84, K22.8", "held", 90, "claim@20-21 waits 300", "10 host back, 20 host claim", 600},
	{"S29 a claim by force has to wait, and the other process has a newer epoch", "version 84, section 2", "none", 90, "claim@5-6 waits 300", "1 B takes, 5 host force, 6 twin takes", 600},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
