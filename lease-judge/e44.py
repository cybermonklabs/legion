D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''	// goneAt is the epoch that a read has shown as released. Nobody holds it again: a new hold has a higher one.
	goneAt uint64
''','''	// goneAt is the epoch that a read has shown as released, and goneSince when that was known: a read from before that names
	// a holder under it may count or not.
	goneAt    uint64
	goneSince time.Time
	// both says that two reads under one epoch crossed: a library may leave out the answer to the older question.
	both bool
''')
r('''			if holder == nobodyKnown {
				k.goneAt = epoch
			}
''','''			if holder == nobodyKnown {
				k.goneAt, k.goneSince = epoch, time.Now()
			}
''')
r(' && (holder == nobodyKnown || epoch != k.goneAt) {',' && (holder == nobodyKnown || epoch != k.goneAt || !c.q.At.Before(k.goneSince)) {')
r('''		k.goneAt = epoch
		if k.over && k.at != epoch && c.q.At.Before(k.asked) {
			return
		}
''','''		if k.goneAt != epoch {
			k.goneAt, k.goneSince = epoch, time.Now()
		}
		if k.over && k.at != epoch && c.q.At.Before(k.asked) {
			return
		}
		k.both = k.over && k.holder != nobodyKnown && c.q.At.Before(k.asked)
''')
r('''	case epoch != 0 && epoch == k.goneAt:
''','''	case epoch != 0 && epoch == k.goneAt && c.q.At.Before(k.goneSince):
		k.both = k.both || !c.q.At.Before(k.asked)
''')
r('''			k.either = !isLast && (before.either || changed) || isLast && before.either && !changed && a.HolderEpoch != k.top
''','''			k.either = !isLast && (before.either || changed) || isLast && before.either && !changed && a.HolderEpoch != k.top || k.both
''')
i=t.index('	case epoch == 0 && c.knew != k.top, epoch != 0 && epoch < k.top'); j=t.index('	}\n}\n',i)
print(t[i:j])
t=t[:i]+t[i:j].replace('	default:\n','	default:\n		k.both = false\n')+t[j:]
open(D+'late_orders_test.go','w').write(t)
