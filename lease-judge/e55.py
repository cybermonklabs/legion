D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
# rule 10: a claim for a hold in doubt stands in the row of claim_again
r('	checkBy                  time.Time\n','''	checkBy                  time.Time
	// doubtAt is when a read has put the hold in doubt since the last claim: the claim for it has the pauses of rule 10.
	doubtAt time.Time
	// twinRow counts for how long another process of the session has had the role: once for each refusal in its name, and
	// once for each time that the role is pending again less than a minute after twinLast (K2).
	twinRow  int
	twinLast time.Time
''')
r('''		if o.checkBy.IsZero() {
			o.checkBy = time.Now().Add(8 * time.Second)
		}
''','''		if o.checkBy.IsZero() {
			o.doubtAt = time.Now()
			o.checkBy = time.Now().Add(max(o.rowPause()*5/4+1500*time.Millisecond, mostDoubt))
		}
''')
a='''	count := 0
	if !o.wanted {
		return
	}
	if time.Since(o.againAt) >= time.Minute {
		o.again = 0
	}
	for _, at := range o.counted {
		if time.Since(at) < time.Minute {
			count++
		}
	}
	pause := pauses[min(max(o.again, count), len(pauses)-1)]
	if o.lastWord'''
r(a,'''	if !o.wanted {
		return
	}
	pause := o.rowPause()
	if o.lastWord''')
r('''// owesClaim begins the pause of rule 10. It runs''','''// rowPause is the longest pause of rule 10 that the next claim after such an answer may have. A quiet minute ends the row.
func (o *lateOrder) rowPause() time.Duration {
	if time.Since(o.againAt) >= time.Minute {
		o.again = 0
	}
	count := 0
	for _, at := range o.counted {
		if time.Since(at) < time.Minute {
			count++
		}
	}
	return pauses[min(max(o.again, count), len(pauses)-1)]
}

// owesClaim begins the pause of rule 10. It runs''')
r('''		o.checkBy = time.Time{}
		if !first {
''','''		doubted := !o.checkBy.IsZero()
		o.checkBy = time.Time{}
		if !first {
''')
r('''time.Now(), time.Now(); !o.claimBy.IsZero() {
			if o.claimBy = (time.Time{}); !first && !o.mayNotCount {
''','''time.Now(), time.Now(); !o.claimBy.IsZero() || doubted {
			if o.claimBy = (time.Time{}); !first && (!o.mayNotCount || doubted) {
''')
r('''	case !o.besideHold.IsZero() && !o.wish.open && o.known.isMine()''','''	case o.again > 0 && !o.checkBy.IsZero() && o.known.isMine() && time.Since(o.doubtAt) < pauses[min(o.again, len(pauses)-1)]*98/100 && !(o.wish.open && o.wish.goes.IsZero()) && latest(o.dialed, o.rightsAt).Before(o.doubtAt):
		o.early = fmt.Sprintf("a claim for a hold in doubt goes before its pause, and %d claims stand in the row of rule 10", o.again)
	case !o.besideHold.IsZero() && !o.wish.open && o.known.isMine()''')
# K2
r('''func (o *lateOrder) spokeNow() bool {
''','''// hurriesAgain says whether a claim goes before the wait of K2 that grows while the role is pending, or pending again within
// a minute. It runs from the claim before, once that one has an answer: its repeats have rule 5's pauses.
func (o *lateOrder) hurriesAgain(byForce bool) bool {
	all := o.callsAt[native.RoleCallVerbClaim]
	if len(all) < 2 || !o.claimHeard || o.twinRow < 2 || o.wish.open && (!o.wish.served || o.wish.goes.IsZero() || byForce && !o.wish.byForce) {
		return false
	}
	before := all[len(all)-2]
	return latest(o.dialed, o.rightsAt).Before(before) && time.Since(before) < pauses[min(o.twinRow, len(pauses)-1)]*98/100
}

// hearsTwin counts for K2's waits.
func (o *lateOrder) hearsTwin(c *lateCall, isLast bool, was known) {
	isTwin, wasTwin := o.known.holder == twinKnown && !o.known.either, was.holder == twinKnown && !was.either
	a, err := native.DecodeRoleClaimAnswer(c.raw)
	switch {
	case isTwin && !wasTwin && !o.twinLast.IsZero() && time.Since(o.twinLast) < time.Minute:
		o.twinRow++
	case isTwin && !wasTwin:
		o.twinRow = 1
	case !isTwin && wasTwin:
		o.twinLast = time.Now()
	case isTwin && isLast && c.q.Verb == native.RoleCallVerbClaim && err == nil && a.Result == native.RoleClaimResultRefused:
		o.twinRow++
	}
}

func (o *lateOrder) spokeNow() bool {
''')
r('''	case byForce && !(o.wanted && o.wish.byForce):
''','''	case o.known.holder == twinKnown && !o.known.either && o.hurriesAgain(byForce):
		o.early = fmt.Sprintf("a claim for a pending role goes before its wait, which has grown %d times", o.twinRow)
	case byForce && !(o.wanted && o.wish.byForce):
''')
r('				p.o.endsWish(p.c, isLast, was)\n','				p.o.endsWish(p.c, isLast, was)\n				p.o.hearsTwin(p.c, isLast, was)\n')
r('	o.movedAt, o.claimedAt, o.claimBy, o.owesLoss = time.Now(), time.Now(), time.Time{}, false\n','	o.movedAt, o.claimedAt, o.claimBy, o.owesLoss = time.Now(), time.Now(), time.Time{}, false\n	o.twinRow, o.twinLast = 0, time.Time{}\n')
r('	default:\n		o.r.svc.with(func() { c.raw = o.r.svc.serve(c.q) })\n	}\n','''	default:
		o.r.svc.with(func() {
			if c.anew {
				delete(o.r.svc.leases, c.q.Role)
			}
			if c.raw = o.r.svc.serve(c.q); c.stolen {
				o.r.svc.grant(c.q.Role, mySession, twinProcess)
			}
		})
	}
''')
r('	nameless bool\n','	nameless bool\n	// anew gives a claim a new epoch, and stolen gives the role to another process of the session right after it.\n	anew, stolen bool\n')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='		case "nameless":\n'; assert s.count(a)==1
s=s.replace(a,'		case "anew":\n			c.anew = true\n		case "stolen":\n			c.anew, c.stolen = true, true\n'+a)
import re
m=re.search(r'//\s+firsts N [^\n]*\n',s); assert m,'doc'
s=s.replace(m[0],m[0]+'//	anew         a claim gets a new epoch, whoever holds the role\n//	stolen       as anew, and another process of the session takes the role right after it\n')
a='	{"N8 a claim that cannot be sent'; assert s.count(a)==1
s=s.replace(a,'''	{"W7 each hold is put in doubt by an old lease", "both architects, 30 December; version 82, K10", "held", 90, "claim@9-900 anew", "5 remember, 6 old looks, 10 gone, 10 push", 900},
	{"W8 each hold is put in doubt by an old free lease", "both architects, 30 December; version 82, K10", "held", 90, "claim@9-900 anew", "5 free, 5.02 remember, 5.04 host claim, 8 old looks, 10 gone, 10 push", 900},
	{"W9 the role is pending again after each hold", "both architects, 30 December; version 82, K2", "none", 90, "claim@1-900 stolen", "5 host claim", 900},
'''+a)
open(D+'late_scripts_test.go','w').write(s)
