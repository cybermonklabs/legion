D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('''func (k *known) names(c *lateCall, epoch uint64, holder string) {
	switch {
	case epoch > k.top:
''','''// lowers says whether a read names a lower epoch than the one that the library knew when the read went out, while this
// session does not hold the role: the leases have come back from a restore, and that epoch is the known one from now on.
func (k known) lowers(c *lateCall, epoch uint64) bool {
	return c.q.Verb == native.RoleCallVerbRead && epoch != 0 && epoch < k.top && c.knew == k.top && (k.holder != mineKnown || k.over)
}

func (k *known) names(c *lateCall, epoch uint64, holder string) {
	switch {
	case k.lowers(c, epoch):
		*k = known{top: epoch, holder: holder, asked: c.q.At, over: true, by: c.q.Verb}
	case epoch > k.top:
''')
r('''		case a.HolderEpoch < was.top || a.HolderEpoch == was.top && was.over && lateHolder(a.Holder) == mineKnown:
			return''','''		case a.HolderEpoch < was.top && (!was.lowers(c, a.HolderEpoch) || lateHolder(a.Holder) == mineKnown), a.HolderEpoch == was.top && was.over && lateHolder(a.Holder) == mineKnown:
			return''')
r('''		case a.Holder == nil:
			o.wish.nobody = time.Now()
			return''','''		case a.Holder == nil:
			if a.HolderEpoch >= was.top || was.lowers(c, a.HolderEpoch) {
				if o.wish.nobody = time.Now(); o.wish.found.IsZero() {
					o.wish.found = time.Now()
				}
			}
			return''')
r('''	nobody        time.Time
''','''	nobody        time.Time
	// found is when a read first found nobody for a claim by force that has not gone out yet.
	found time.Time
''')
r('''	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:''','''	case o.wish.open && o.wish.byForce && !o.wish.found.IsZero() && o.claimedAt.Before(o.wish.found) && o.waits(native.RoleCallVerbClaim) <= 0 && since(latest(o.wish.found, o.rightsAt)) > mostDoubt:
		o.early = "a read has found nobody, and no claim by force goes out"
	case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"F1 a release waits'; assert s.count(a)==1
s=s.replace(a,'''	{"V19 a restore brings back a lower epoch that is free", "version 82, K3", "held", 90, "", "5 host release, 6 save, 8 B takes, 20 restored, 21 host force", 200},
	{"V20 a restore brings back a lower epoch of the session itself", "version 82, K3", "held", 90, "", "5 save, 10 B takes, 10 push, 20 restored, 21 host force", 200},
'''+a); open(D+'late_scripts_test.go','w').write(s)
