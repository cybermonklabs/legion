D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('p.o.wish.denied, p.o.deniedAt = p.o.rights+1, false, true, time.Now()\n				}\n','''p.o.wish.denied, p.o.deniedAt = p.o.rights+1, false, true, time.Now()
					p.o.oldNews = true
				} else if p.c.rights == p.o.rights && namedWait(p.c.raw) == 0 && p.o.barredUnder != p.o.rights+1 {
					p.o.oldNews = false
				}
''')
r('	mayNotCount bool\n','''	mayNotCount bool
	// oldNews says that no call under rights that reach the role has had an answer since the last not_allowed: what was known of the
	// holder before is no news, and brings the host no word and no mail (version 84).
	oldNews bool
''')
r('''	case q.Verb == native.RoleCallVerbCatchup && q.Epoch == o.known.top && !o.known.over:
''','''	case q.Verb == native.RoleCallVerbCatchup && o.oldNews && o.early == "" && !o.ended:
		o.early = "a call for mail goes out, and nothing has said since the rights came back that the session holds the role"
	case q.Verb == native.RoleCallVerbCatchup && q.Epoch == o.known.top && !o.known.over:
''')
r('''	if w == nativeclient.WordNotAllowed {
		o.lastSaid,''','''	if o.oldNews && (w == nativeclient.WordHeld || w == nativeclient.WordPending) {
		o.early = fmt.Sprintf("the host hears %s from what was known before the service refused the rights", w)
		return
	}
	if w == nativeclient.WordNotAllowed {
		o.lastSaid,''')
open(D+'late_orders_test.go','w').write(t)
