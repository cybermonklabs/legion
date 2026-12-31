import sys; sys.path.insert(0,'/legion/scratch/tmp/t9024'); import edlib
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
def ed(p,*rs): edlib.ed(D+p,*rs)
ed('service_test.go',('''		switch {
		case !s.sees(r.Authority, r.Role):
			return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
''','''		switch own := l != nil && !l.free && l.session == mySession; {
		case !s.sees(r.Authority, r.Role) && !own:
			return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
'''))
ed('late_orders_test.go',('''	case !wants, how == programEnds, o.narrow:
		return ""
''','''	case o.narrow && how == flowsLong && mine && !releases && o.namedMine[l.epoch].After(o.rightsAt) && o.letGo[l.epoch].Before(o.namedMine[l.epoch]) && time.Since(o.namedMine[l.epoch]) > mostPause:
		return "the rights do not reach the role, a read has named the session as its holder, and no release goes for it"
	case !wants, how == programEnds, o.narrow:
		return ""
'''))
s=open(D+'late_scripts_test.go').read()
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S51 a claim wins, its answer is lost, and the rights go", "version 86, A8", "none", 90, "claim@1-1.9 unheard", "1 host claim, 2.5 narrow", 400},
	{"S52 as S51, and the rights come back", "version 86, A8", "none", 90, "claim@1-1.9 unheard", "1 host claim, 2.5 narrow, 200 full again", 700},
	{"S53 the host has handed the role back, and claims it under rights that do not reach it", "version 86, A12", "held", 90, "", "20 host back, 40 narrow, 50 host claim", 400},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
