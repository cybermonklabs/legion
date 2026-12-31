D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''func (o *lateOrder) owesClaim() {
	o.againHeard = time.Now()
''','''// pauses are those of rule 10, by how many claims after such an answer count.
var pauses = []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second}

// owesClaim begins the pause of rule 10. It runs from the first answer since the last claim after which another one counts:
// a later one doesn't begin it anew.
func (o *lateOrder) owesClaim() {
	if !o.claimBy.IsZero() {
		return
	}
	o.againHeard = time.Now()
''')
r('	pause := []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second}[min(max(o.again, count), 5)]\n','	pause := pauses[min(max(o.again, count), len(pauses)-1)]\n')
r('time.Since(o.againHeard) < shortest && !(o.wish.open && o.wish.goes.IsZero())','time.Since(o.againHeard) < pauses[min(o.again, len(pauses)-1)]*98/100 && !(o.wish.open && o.wish.goes.IsZero())')
r('''		o.early = "a claim goes again at once, and the last one after a claim again is less than a minute old"
''','''		o.early = fmt.Sprintf("a claim goes again before its pause, and %d after a claim again are less than a minute old", o.again)
	case !o.besideHold.IsZero() && !o.wish.open && o.known.isMine() && !latest(latest(o.dialed, o.rightsAt), o.newsAt).After(o.besideHold) && time.Since(o.rightsAt) > 13*time.Minute:
		o.early = "the library claims by itself beside its hold, and only a refusal in its own name has come"
''')
r('lateHolder(a.Holder) == mineKnown && o.isLast(c) {\n			o.owesClaim()\n','lateHolder(a.Holder) == mineKnown && o.isLast(c) {\n			if o.known.isMine() && !o.wish.open {\n				o.besideHold = time.Now()\n				return\n			}\n			o.owesClaim()\n')
r('	claimBy, againAt         time.Time\n','	claimBy, againAt         time.Time\n	besideHold               time.Time\n')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"F1 a release waits, and the program ends"'; assert s.count(a)==1
s=s.replace(a,'	{"W3 a claim again soon after a refusal in the own name", "INFRA-9025; version 82, rule 10", "none", 90, "", "0 own name, 0.1 host claim, 3 right again, 8 gone, 8 push", 120},\n'+a)
open(D+'late_scripts_test.go','w').write(s)
