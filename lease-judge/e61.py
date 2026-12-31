import re
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	switch {
	case k.lowers(c, epoch):
''','''	if holder == nobodyKnown && epoch != 0 && epoch < k.top && !k.lowers(c, epoch) {
		k.lowGone, k.lowGoneAt = epoch, k.turn
	}
	switch {
	case k.lowers(c, epoch) && holder != nobodyKnown && epoch == k.lowGone && c.went < k.lowGoneAt, k.lowers(c, epoch) && holder == nobodyKnown && epoch == k.at && c.went < k.asked && k.holder != nobodyKnown:
		k.both = true
	case k.lowers(c, epoch):
''')
r('	goneFirst int\n','	goneFirst int\n	// lowGone is an epoch below the highest that an answer has shown as released which did not count for the holder, and\n	// lowGoneAt when: an older question that names a holder under it may count or not.\n	lowGone   uint64\n	lowGoneAt int\n')
open(D+'late_orders_test.go','w').write(t)
