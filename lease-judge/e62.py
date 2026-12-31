D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
i=t.index('	// goneAt is the epoch that a read has shown as released'); j=t.index('	// lowGone is an epoch below',i)
t=t[:i]+'''	// gones are the epochs that a read has shown as released.
	gones [6]goneEpoch
'''+t[j:]
r('// gone notes that an epoch was released.','''// goneEpoch is an epoch that was released: first is when the library first knew that, and since when it last heard so. A read from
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

// gone notes that an epoch was released.''')
r('''	if k.goneAt != epoch {
		k.goneAt, k.goneFirst = epoch, k.turn
	}
	k.goneSince = k.turn
''','''	for i := range k.gones {
		if k.gones[i].epoch == epoch {
			k.gones[i].since = k.turn
			return
		}
	}
	copy(k.gones[1:], k.gones[:])
	k.gones[0] = goneEpoch{epoch, k.turn, k.turn}
''')
r('''func (k *known) names(c *lateCall, epoch uint64, holder string) {
''','''func (k *known) names(c *lateCall, epoch uint64, holder string) {
	gone := k.goneOf(epoch)
''')
r('(holder == nobodyKnown || epoch != k.goneAt || c.went > k.goneSince)','(holder == nobodyKnown || c.went > gone.since)')
r('*k = known{turn: k.turn, top: epoch,','*k = known{turn: k.turn, gones: k.gones, top: epoch,')
r('	case epoch != 0 && epoch == k.goneAt && c.went < k.goneFirst:\n	case epoch != 0 && epoch == k.goneAt && c.went < k.goneSince:\n','	case epoch != 0 && c.went < gone.first:\n	case epoch != 0 && c.went < gone.since:\n')
r('	// refusal, goneSince and refusedAt are such numbers','	// refusal, those of gones and refusedAt are such numbers')
r('c.knew == k.top && holder != c.holder && holder != nobodyKnown && c.went >= k.refusal {','c.knew == k.top && (holder != c.holder || k.at != 0 && k.at < k.top) && holder != nobodyKnown && c.went >= k.refusal {')
# rights that no longer reach the role, at any moment
r('''	{1, false, "the rights change", always, func(o *lateOrder) {
''','''	{1, false, "the rights no longer reach the role", func(o *lateOrder) bool { return !o.narrow }, func(o *lateOrder) { o.reaches(false) }},
	{4, false, "the rights reach the role again", func(o *lateOrder) bool { return o.narrow }, func(o *lateOrder) { o.reaches(true) }},
	{1, false, "the rights change", func(o *lateOrder) bool { return !o.narrow }, func(o *lateOrder) {
''')
r('func holdsBack(o *lateOrder) bool {','''// reaches gives the session rights that reach the role, or some that do not.
func (o *lateOrder) reaches(full bool) {
	name := "narrow"
	if full {
		name = "full"
	}
	o.r.svc.with(func() { o.r.svc.hidesAll = true })
	o.with(func() { o.narrow = !full; o.rights++; o.rightsAt = time.Now() })
	o.r.SetRights(rights(name))
}

func holdsBack(o *lateOrder) bool {''')
r('	barredUnder int\n','	barredUnder int\n	narrow      bool\n')
r('''	o.with(func() { o.says("%s", how); o.flows = true })
	if how == programEnds {
''','''	if o.narrow && draw.IntN(4) > 0 {
		o.with(func() { o.says("the rights reach the role again") })
		o.reaches(true)
		after(time.Duration(draw.IntN(3)) * time.Minute)
	}
	o.with(func() { o.says("%s", how); o.flows = true })
	if how == programEnds {
''')
r('''	case !wants, how == programEnds:
		return ""
''','''	case !wants, how == programEnds, o.narrow:
		return ""
	case how == flowsLong && !waits && !releases && !o.releasing && o.wish.open && !o.known.isMine() && (l.session == "" || l.free):
		return "the host wants the role, nobody has it, and in fifteen minutes the session has not taken it"
''')
open(D+'late_orders_test.go','w').write(t)
