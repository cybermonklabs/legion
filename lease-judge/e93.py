D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
i=t.index('	case !wants && how != flowsOn && mine && !releases &&')
t=t[:i]+'''	case !wants && how == flowsLong && mine && !releases && !o.namedMine[l.epoch].IsZero() && o.letGo[l.epoch].Before(o.namedMine[l.epoch]) && time.Since(o.namedMine[l.epoch]) > mostPause:
		return "the host gave the role up, a read has named the session under an epoch that the service still has, and no release goes for it"
'''+t[i:]
r('''	if q.Verb == native.RoleCallVerbRelease {
''','''	if q.Verb == native.RoleCallVerbRelease {
		o.letGo[q.Epoch] = time.Now()
''')
r('				p.o.hearsName(p.c)\n','''				p.o.hearsName(p.c)
				if a, err := native.DecodeRoleLeaseRead(p.c.raw); p.c.q.Verb == native.RoleCallVerbRead && err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown {
					p.o.namedMine[a.HolderEpoch] = time.Now()
				}
''')
r('''	heldTop uint64
''','''	heldTop uint64
	// namedMine is when a read last named this session and process under an epoch, and letGo when a release last went for one.
	namedMine, letGo map[uint64]time.Time
''')
r('count: map[string]int{}, callsAt:','count: map[string]int{}, namedMine: map[uint64]time.Time{}, letGo: map[uint64]time.Time{}, callsAt:')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S16 a restore brings an older epoch back while a release waits", "the reviewer's order after a restore, 30 December; version 84, rule 2", "held", 90, "release@10 waits 1800", "0.5 save, 3 gone, 3.1 push, 10 host release, 24 restored", 2700},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
