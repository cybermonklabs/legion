import re
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''				k.goneAt, k.goneSince = epoch, k.turn
			}
''','''				k.gone(epoch)
			}
''')
r('''		k.goneAt, k.goneSince = epoch, k.turn
		if k.over && k.at != epoch''','''		k.gone(epoch)
		if k.over && k.at != epoch''')
r('''	case epoch != 0 && epoch == k.goneAt && c.went < k.goneSince:
		k.both = k.both || c.went >= k.asked
''','''	case epoch != 0 && epoch == k.goneAt && c.went < k.goneFirst:
	case epoch != 0 && epoch == k.goneAt && c.went < k.goneSince:
		k.both = k.both || c.went >= k.asked
''')
r('func (k *known) names(c *lateCall, epoch uint64, holder string) {\n','''// gone notes that an epoch was released. A read from before the library first knew that names no holder under it any more; one
// from between that and a later word of the same release may count or not (rule 2).
func (k *known) gone(epoch uint64) {
	if k.goneAt != epoch {
		k.goneAt, k.goneFirst = epoch, k.turn
	}
	k.goneSince = k.turn
}

func (k *known) names(c *lateCall, epoch uint64, holder string) {
''')
m=re.search(r'\n(\tgoneAt[^\n]*)\n(\tgoneSince[^\n]*\n)?',t); print(repr(m[0]))
t,n=re.subn(r'\n(\tgoneSince +int)\n',r'\n\1\n	goneFirst int\n',t,count=1)
if n==0:
    i=t.index('type known struct {\n')+len('type known struct {\n'); t=t[:i]+'	// goneFirst is when the library first knew that goneAt was released.\n	goneFirst int\n'+t[i:]
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"N8 a claim that cannot be sent'; assert s.count(a)==1
s=s.replace(a,'''	{"K13 a slow read names a holder whose release is known", "both architects, 30 December; version 82, K13.19", "none", 90, "read@4 answers 8.5, read@6-9 answers +0.1, claim@7-8.3 answers 9", "1 B takes, 4 push, 6 B back, 7 host claim", 200},
'''+a)
open(D+'late_scripts_test.go','w').write(s)
