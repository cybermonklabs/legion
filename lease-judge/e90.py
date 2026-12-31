D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('o.waits(native.RoleCallVerbClaim) > 0 && time.Since(latest(o.turned, o.rightsAt)) > 10*time.Second {','o.waits(native.RoleCallVerbClaim) > 0 && !o.saysFree.Before(o.claimWaitsAt) && time.Since(latest(o.saysFree, o.rightsAt)) > 10*time.Second {')
r('				p.o.sees("a %s is told to wait", p.c.q.Verb)\n','				p.o.sees("a %s is told to wait", p.c.q.Verb)\n				if p.c.q.Verb == native.RoleCallVerbClaim {\n					p.o.claimWaitsAt = time.Now()\n				}\n')
r('				p.o.hearsName(p.c)\n','				p.o.hearsName(p.c)\n				if p.c.q.Verb == native.RoleCallVerbRead && namedWait(p.c.raw) == 0 && p.o.known.holder == nobodyKnown {\n					p.o.saysFree = time.Now()\n				}\n')
r('''	restoredAt time.Time
''','''	restoredAt time.Time
	// saysFree is when a read last said that nobody has the role, and claimWaitsAt when a claim was last told to wait.
	saysFree, claimWaitsAt time.Time
''')
open(D+'late_orders_test.go','w').write(t)
