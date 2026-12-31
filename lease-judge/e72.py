D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''func (o *lateOrder) says(format string, args ...any) {
''','''func (o *lateOrder) says(format string, args ...any) {
	if o.early != "" && !o.earlySaid {
		o.earlySaid = true
		k := o.known
		o.traced = append(o.traced, fmt.Sprintf("%7.2f !!!! %s (top %d over %t holder %q at %d by %s, wish %t force %t)", time.Since(o.begun).Seconds(), o.early, k.top, k.over, k.holder, k.at, k.by, o.wish.open, o.wish.byForce))
	}
''')
r('	mayNotCount bool\n','	mayNotCount bool\n	earlySaid   bool\n')
r('''	c.fate = how
	o.says("%s goes%s", c.name,''','''	c.fate = how
	kind := ""
	if q.Verb == native.RoleCallVerbClaim && q.claim.Mode == native.RoleClaimModeHard {
		if kind = " by force"; q.claim.IfEpoch != nil {
			kind = fmt.Sprintf(" by force over %d", *q.claim.IfEpoch)
		}
	}
	o.says("%s goes%s%s", c.name, kind,''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'show.py').read()
if 'THIRD' not in s:
    s=s.replace("' MINE' if 'fe01' in m[2] else ''","' MINE' if 'fe01' in m[2] else ' THIRD' if 'bbb0' in m[2] else ' FOURTH' if 'ccc0' in m[2] else ''"); open(D+'show.py','w').write(s)
