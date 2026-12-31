D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('if c.knew == k.top && refusedFor(a.Holder) != nobodyKnown && refusedFor(a.Holder) != twinKnown {','if c.knew == k.top && refusedFor(a.Holder) != nobodyKnown {')
r('		if k.goneAt != epoch {\n			k.goneAt, k.goneSince = epoch, time.Now()\n		}\n','		k.goneAt, k.goneSince = epoch, time.Now()\n')
r('	// goneAt is the epoch that a read has shown as released, and goneSince when that was known: a read from before that names\n	// a holder under it may count or not.\n','	// goneAt is the epoch that a read has shown as released, and goneSince when that was heard last: a read from before that\n	// names a holder under it may count or not.\n')
r('	// refusedAt is when the last refusal in another session\'s name came.\n','	// refusedAt is when the last refusal in the name of another session, or of another process of this one, came.\n')
open(D+'late_orders_test.go','w').write(t)
D='/legion/scratch/tmp/t9024/session/tree/packages/envoy/internal/sessionmailruns/'
t=open(D+'service.go').read()
r('			p.Copies = append(p.Copies, s.written(c))\n','''			copied := s.written(c)
			if copied.ListSeq == 0 {
				copied.ListSeq = s.list.ListSeq
			}
			p.Copies = append(p.Copies, copied)
''')
open(D+'service.go','w').write(t)
