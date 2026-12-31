D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''	at uint64
}
''','''	at uint64
	// goneAt is the epoch that a read has shown as released. Nobody holds it again: a new hold has a higher one.
	goneAt uint64
	// refusedAt is when the last refusal in another session's name came.
	refusedAt time.Time
}
''')
r('''		if !k.isMine() && holder != mineKnown && !c.q.At.Before(k.asked) {
			k.holder, k.at, k.asked, k.by, k.released = holder, epoch, c.q.At, c.q.Verb, false
		}
''','''		if !k.isMine() && holder != mineKnown && !c.q.At.Before(k.asked) && !c.q.At.Before(k.refusedAt) && (holder == nobodyKnown || epoch != k.goneAt) {
			k.holder, k.at, k.asked, k.by, k.released = holder, epoch, c.q.At, c.q.Verb, false
			if holder == nobodyKnown {
				k.goneAt = epoch
			}
		}
''')
r('''	case epoch != 0 && epoch == k.top && holder == nobodyKnown:
		k.over, k.holder, k.by, k.released = true, nobodyKnown, c.q.Verb, !k.over || k.released
''','''	case epoch != 0 && epoch == k.top && holder == nobodyKnown:
		k.goneAt = epoch
		if k.over && k.at != epoch && c.q.At.Before(k.asked) {
			return
		}
		k.over, k.holder, k.by, k.released, k.at = true, nobodyKnown, c.q.Verb, !k.over || k.released, epoch
		if c.q.At.After(k.asked) {
			k.asked = c.q.At
		}
	case epoch != 0 && epoch == k.goneAt:
''')
r('''			mine := c.knew == k.top && k.holder == mineKnown && !k.over
''','''			mine := c.knew == k.top && k.holder == mineKnown && !k.over
			if refusedFor(a.Holder) != nobodyKnown && refusedFor(a.Holder) != twinKnown {
				k.refusedAt = time.Now()
			}
''')
r('c.wasOver && k.over && c.q.Epoch <= k.top && k.holder != mineKnown {','c.wasOver && c.knew == k.top && k.over && c.q.Epoch <= k.top && k.holder != mineKnown {')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"F1 a release waits, and the program ends"'; assert s.count(a)==1
s=s.replace(a,'''	{"W1 a look waits two minutes, and the host claims softly", "the implementer's judge; version 81, rule 11", "held", 0, "read@10 waits 120, claim@20 quick", "10 B takes, 10 push, 15 free, 20 host claim", 125},
	{"W2 a look says released, and a refusal from before comes later", "the third judge, T1", "none", 0, "claim@0 quick, claim@20 answers 22, read@20 answers 21", "0 B takes, 0.5 host claim, 19 save, 19.5 free, 19.6 restored, 20 host claim", 200},
'''+a)
open(D+'late_scripts_test.go','w').write(s)
