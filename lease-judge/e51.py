D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('			o.overHeld = a.HolderEpoch\n','			o.overHeld, o.overHeldAt = a.HolderEpoch, time.Now()\n')
r('	overHeld uint64\n','	overHeld   uint64\n	overHeldAt time.Time\n')
r('the claim out, as long as it knows of no higher one.\n','the claim out, until a look from after that answer names another holder or nobody. Then that release is over too.\n') if 'the claim out, as long as it knows of no higher one.\n' in t else None
r('	if o.known.isOther() || o.known.holder == mineKnown && !o.known.over || o.known.holder == twinKnown {\n		o.claimBy = time.Time{}\n	}\n','''	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && o.overHeld != 0 && c.q.At.After(o.overHeldAt) &&
		(a.Result == native.LeaseResultNoLease || a.Result == native.LeaseResultLease && (a.Holder == nil || lateHolder(a.Holder) != mineKnown)) {
		if o.overHeld = 0; !o.claimBy.IsZero() {
			o.claimBy = latest(o.claimBy, time.Now().Add(1500*time.Millisecond))
		}
	}
	if o.known.isOther() || o.known.holder == mineKnown && !o.known.over || o.known.holder == twinKnown {
		o.claimBy = time.Time{}
	}
''')
open(D+'late_orders_test.go','w').write(t)
