D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	namedMine, letGo map[uint64]time.Time
''','''	namedMine, letGo map[uint64]time.Time
	// readOwed is when a superseded came for the epoch that the library held: one read follows, until it is answered.
	readOwed time.Time
''')
r('				p.o.hearsName(p.c)\n','''				p.o.hearsName(p.c)
				if o := p.o; o.known.top != was.top || p.c.q.Verb == native.RoleCallVerbRead && namedWait(p.c.raw) == 0 && !p.c.q.At.Before(o.readOwed) {
					o.readOwed = time.Time{}
				} else if strings.Contains(string(p.c.raw), `"`+native.RoleEndResultSuperseded+`"`) && p.c.q.Epoch == was.top && !was.over && !o.ended {
					o.readOwed = time.Now()
				}
''')
i=t.index('	if o.early == "" && !o.ended && o.wanted && last == nativeclient.WordHeld && o.wish.open && o.known.over')
t=t[:i]+'''	if at := latest(latest(o.readOwed, o.mostAt[native.RoleCallVerbRead]), latest(o.dialed, o.rightsAt)); o.early == "" && !o.ended && !o.readOwed.IsZero() && (o.lookAt.Before(o.readOwed) && time.Since(at) > 15*time.Second || time.Since(latest(at, o.lookAt)) > mostPause) {
		o.early = "a superseded for the epoch that the library held has brought no read"
	}
'''+t[i:]
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S17 the release of a role that another session has taken", "both architects, 30 December; version 84, rule 8", "held", 90, "", "800 B takes, 900 host release", 1300},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
