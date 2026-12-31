D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''			if o.claimBy = (time.Time{}); !first && !o.mayNotCount {
				o.againAt, o.again = time.Now(), o.again+1
			}
		}
''','''			if o.claimBy = (time.Time{}); !first && !o.mayNotCount {
				o.againAt, o.again = time.Now(), o.again+1
				o.counts = true
			} else {
				o.counts = false
			}
		} else if o.repeats && o.counts {
			o.againAt = time.Now()
		} else {
			o.counts = false
		}
''')
r('		o.judgesClaim(q)\n','		o.judgesClaim(q)\n		o.repeats, o.claimHeard = !o.claimHeard && o.count[q.Verb] > 1, false\n')
r('	mayNotCount bool\n','	mayNotCount bool\n	// counts says that the claim which has no answer yet stands in the row of rule 10, and repeats that the last one that went\n	// is a try of it: the row goes by the last try.\n	counts, repeats, claimHeard bool\n')
r('			p.o.says("  %s is answered: %s", p.c.name, p.c.raw)\n','			p.o.says("  %s is answered: %s", p.c.name, p.c.raw)\n			p.o.claimHeard = p.o.claimHeard || p.c.q.Verb == native.RoleCallVerbClaim\n')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='		case "nameless":\n'; assert s.count(a)==1
s=s.replace(a,'		case "firsts":\n			if i++; o.repeats {\n				return o.waitsFor(c)\n			}\n			answers = at("+" + what[i])\n'+a)
a='	{"N8 a claim that cannot be sent'; assert s.count(a)==1
s=s.replace(a,'	{"W6 each first try is answered after a minute, and no repeat", "both architects, 30 December; version 82, K10", "held", 90, "claim@10-2000 firsts 61", "5 save, 10 gone, 10 push, 10.12 restored", 900},\n'+a)
import re
m=re.search(r'// (unheard [^\n]*)\n',s); print(m and m[0])
s=s.replace(m[0],m[0]+'// firsts N    the first try of a claim is answered after N seconds, and no repeat of it is\n') if m else s
open(D+'late_scripts_test.go','w').write(s)
