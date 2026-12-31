D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('	case q.Verb == native.RoleCallVerbRelease && o.early == "" && o.wanted && ','	case q.Verb == native.RoleCallVerbRelease && o.early == "" && o.wanted && o.barredUnder != o.rights+1 && ')
r('''					p.o.barredUnder = p.o.rights + 1
''','''					p.o.barredUnder, p.o.wish.byForce = p.o.rights+1, false
''')
r('''				if till := time.Now().Add(wait); p.c.number ==''','''				if at := time.Now().Add(wait * 5 / 4); at.After(p.o.mostAt[p.c.q.Verb]) {
					p.o.mostAt[p.c.q.Verb] = at
				}
				if till := time.Now().Add(wait); p.c.number ==''')
r('p.o.heldAt[p.c.q.Verb], p.o.mostAt[p.c.q.Verb] = till, time.Now().Add(wait*5/4)','p.o.heldAt[p.c.q.Verb] = till')
r('if w == nativeclient.WordHeld && o.wish.open && (o.wish.readMine || o.wish.mayEnd) && o.known.isMine() {','if w == nativeclient.WordHeld && o.wish.open && (o.wish.readMine || o.wish.mayEnd || !o.wish.byForce) && o.known.isMine() {')
r('case last == nativeclient.WordPending && since(o.claimedAt) > mostPause:','case last == nativeclient.WordPending && since(latest(o.claimedAt, o.lastSaid.at)) > mostPause:')
r('''			if a.HolderEpoch != 0 && a.HolderEpoch < was.top && !was.lowers(c, a.HolderEpoch) {
				return
			}
''','''			if a.HolderEpoch != 0 && a.HolderEpoch < was.top && !was.lowers(c, a.HolderEpoch) || a.HolderEpoch == 0 && c.knew != was.top {
				return
			}
''')
open(D+'late_orders_test.go','w').write(t)
