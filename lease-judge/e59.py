D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	switch {
	case isTwin && !wasTwin && !o.twinLast.IsZero() && time.Since(o.twinLast) < time.Minute:
''','''	if o.known.isMine() || o.known.isOther() {
		o.twinOn = false
	}
	switch {
	case isTwin && !wasTwin && (o.twinOn || !o.twinLast.IsZero() && time.Since(o.twinLast) < time.Minute):
''')
r('''	case !isTwin && wasTwin:
		o.twinLast = time.Now()
''','''	case !isTwin && wasTwin:
		o.twinOn, o.twinLast = c.q.Verb == native.RoleCallVerbRead && o.known.holder == nobodyKnown, time.Now()
''')
r('// the other process, or if the role is pending again within a minute. A new wish of the host begins them anew.\n','// the other process, or if the role is pending again within a minute. A new wish of the host begins them anew, and a read that\n// says "nobody" does not.\n')
r('	o.twinRow, o.twinAsked, o.twinLast = 0, 0, time.Time{}\n','	o.twinRow, o.twinAsked, o.twinLast, o.twinOn = 0, 0, time.Time{}, false\n')
r('	// when the role was last pending.\n','	// when the role was last pending. twinOn says that only a read has said "nobody" since: it is pending still.\n	twinOn bool\n')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"N8 a claim that cannot be sent'; assert s.count(a)==1
s=s.replace(a,'''	{"X1 each look finds nobody, and each claim is refused by the other process", "both architects, 30 December; version 83, K2", "twin", 90, "claim@0-1200 blocked", "5 twin takes, 6 seem free, 6 old looks", 1200},
'''+a)
a='		case "anew":\n'; assert s.count(a)==1
s=s.replace(a,'		case "blocked":\n			c.blocked = true\n'+a)
a='	case "old looks":\n'; assert s.count(a)==1
s=s.replace(a,'''	case "seem free":
		var raw []byte
		svc.with(func() {
			was := svc.leases[reviewer].free
			svc.leases[reviewer].free = true
			raw = svc.serve(request{Verb: native.RoleCallVerbRead, Role: reviewer, Authority: "full"})
			svc.leases[reviewer].free = was
		})
		o.with(func() { o.oldLook = raw })
'''+a)
a='//	stolen '; assert s.count(a)==1
s=s.replace(a,'//	blocked      a claim is refused in the name of another process of the session\n'+a)
open(D+'late_scripts_test.go','w').write(s)
t=open(D+'late_orders_test.go').read()
r('	case c.q.Verb == native.RoleCallVerbClaim && now.Before(o.ownNameTill):\n','''	case c.blocked:
		c.raw = claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: twinProcess, HolderState: native.HolderLive}})
	case c.q.Verb == native.RoleCallVerbClaim && now.Before(o.ownNameTill):
''')
r('	anew, stolen bool\n','	anew, stolen, blocked bool\n')
open(D+'late_orders_test.go','w').write(t)
