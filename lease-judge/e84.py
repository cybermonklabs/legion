D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''		case !mine && (o.wish.blind || !o.wish.nobody.IsZero() && waited) && lateHolder(a.Holder) != twinKnown:
''','''		case o.wish.epoch != 0 && a.HolderEpoch > o.wish.epoch && o.known.isOther() && o.waits(native.RoleCallVerbClaim) > 0:
			o.sees("a read names another session with a higher epoch while a claim by force waits for a named time")
			o.wish.open, o.wish.held = false, false
		case !mine && (o.wish.blind || !o.wish.nobody.IsZero() && waited) && lateHolder(a.Holder) != twinKnown:
''')
r('o.named != o.known.holder || o.wish.byForce ||','o.named != o.known.holder || o.wish.byForce && !(o.wish.epoch != 0 && o.known.top > o.wish.epoch) ||')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S12 the host's claim has to wait, and a look names another session", "INFRA-9025's play of S11; version 84, section 2", "none", 90, "claim@5-6 waits 1800", "5 host claim, 6 B takes", 600},
	{"S13 a claim by force has to wait, and its holder has a newer epoch", "both architects, 30 December; version 84, section 2", "none", 90, "claim@5-6 waits 1800", "1 B takes, 5 host force, 6 C takes", 600},
	{"S14 a claim by force has to wait, and its holder stays", "both architects, 30 December; version 84, section 2", "none", 90, "claim@5-6 waits 300", "1 B takes, 5 host force", 600},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
s=open(D+'late_scripts_test.go').read()
def q(a,b):
    global s
    assert s.count(a)==1,a; s=s.replace(a,b)
q('"none", 1, "claim@20 answers 24.5", "5 B takes, 10 narrow, 11 host claim, 20 full again, 21 free", 400}','"none", 10, "claim@10-14 lost, claim@14.5 answers 24.5", "0 B takes, 0 narrow, 1 host claim, 10 full again, 18 free", 900}')
q('"none", 1, "claim@20 answers 24.5", "10 narrow, 11 host claim, 20 full again, 21 B takes, 22 free", 400}','"none", 10, "claim@10-14 lost, claim@14.5 answers 24.5", "0 narrow, 1 host claim, 10 full again, 17.5 B takes, 18 free", 900}')
q('"none", 90, "read@90 answers 97, claim@95-96 waits 60", "1 B takes, 5 host claim, 91 gone, 95.5 host force", 400}','"none", 90, "read@0 arrives 12 answers 14.5, claim@5 waits 36", "0 host force, 3 host force, 6.6 B takes, 27 gone", 400}')
open(D+'late_scripts_test.go','w').write(s)
