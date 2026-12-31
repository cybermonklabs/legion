D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('	o.sees("a read names the session with an epoch that was over when it went out")\n	o.still, o.stillAt = a.HolderEpoch, time.Now()\n','	o.sees("a read names the session with an epoch that was over when it went out")\n	if o.still, o.stillAt = a.HolderEpoch, time.Now(); o.ownOverAt.IsZero() {\n		o.ownOverAt = time.Now()\n	}\n')
r('	doubtAt time.Time\n','	doubtAt time.Time\n	// ownOverAt is when a read has named this session and process with an epoch that is over, since the last claim: the next\n	// one counts in the row of rule 10, and none has to go for it.\n	ownOverAt time.Time\n')
r('''	case o.again > 0 && !o.checkBy.IsZero() && o.known.isMine()''','''	case o.again > 0 && o.claimBy.IsZero() && !o.ownOverAt.IsZero() && time.Since(o.againAt) < time.Minute && time.Since(o.ownOverAt) < pauses[min(o.again, len(pauses)-1)]*98/100 && !(o.wish.open && o.wish.goes.IsZero()) && latest(o.dialed, o.rightsAt).Before(o.ownOverAt):
		o.early = fmt.Sprintf("a claim goes before its pause after a read of an epoch that is over, and %d claims stand in the row of rule 10", o.again)
	case o.again > 0 && !o.checkBy.IsZero() && o.known.isMine()''')
r('		doubted := !o.checkBy.IsZero()\n		o.checkBy = time.Time{}\n','		doubted := !o.checkBy.IsZero() || !o.ownOverAt.IsZero() && time.Since(o.againAt) < time.Minute\n		o.checkBy, o.ownOverAt = time.Time{}, time.Time{}\n')
open(D+'late_orders_test.go','w').write(t)
