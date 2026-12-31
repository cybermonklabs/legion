D='/legion/scratch/tmp/t9024/plan360/endings/late/'
import re
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''		case lateHolder(a.Holder) == nobodyKnown:
			if a.HolderEpoch == 0''','''		case a.Holder != nil && a.Holder.HandedBack && a.Holder.Session == mySession:
			if o.wish.goes.IsZero() {
				o.sees("the read before a claim by force shows a role that this session has handed back")
				o.wish.back = a.HolderEpoch
			}
			return
		case a.Holder == nil:
			o.wish.back = 0
			if a.HolderEpoch == 0''')
r('''	mayEnd   bool
''','''	mayEnd   bool
	// back is the epoch of this session's own lease, if the read before a claim by force showed it as handed back.
	back uint64
''')
r('''	case byForce && q.claim.IfEpoch == nil && (o.wish.nobody''','''	case byForce && o.wish.back != 0 && o.wish.epoch == 0 && !o.known.either && (q.claim.IfEpoch == nil || *q.claim.IfEpoch != o.wish.back):
		o.early = fmt.Sprintf("a claim by force does not name the epoch %d, under which this session has handed the role back", o.wish.back)
	case byForce && q.claim.IfEpoch == nil && (o.wish.nobody''')
# a read shows a hold with a newer epoch while a wish is open: over either way
r('''				if o := p.o; o.known.superseded && !was.superseded {''','''				if o := p.o; o.wish.open && !o.wish.byForce && p.c.q.Verb == native.RoleCallVerbRead && o.known.isMine() && o.known.top > was.top {
					o.sees("a read shows a hold with a newer epoch while a wish is open")
					o.wish.mayEnd = true
				}
				if o := p.o; o.known.superseded && !was.superseded {''')
r('''		if w == nativeclient.WordHeld && o.wish.open && o.wish.byForce && o.known.isMine() {''','''		if w == nativeclient.WordHeld && o.wish.open && (o.wish.byForce || o.wish.mayEnd) && o.known.isMine() {''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"F1 a release waits'; assert s.count(a)==1
s=s.replace(a,'''	{"K4 another session takes a role that was handed back", "version 82, K7", "held", 90, "claim@10 arrives 14", "5 host back, 10 host force, 12 C takes", 200},
'''+a); open(D+'late_scripts_test.go','w').write(s)
