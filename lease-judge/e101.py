D='/legion/scratch/tmp/t9024/plan360/endings/late/'
def ed(p,*rs):
    t=open(D+p).read()
    for a,b,*n in rs:
        n=n[0] if n else 1
        assert t.count(a)==n,(p,t.count(a),a[:160]); t=t.replace(a,b)
    open(D+p,'w').write(t)
ed('service_test.go',
('	at    time.Time\n	state native.HolderState\n}\n','	at    time.Time\n	state native.HolderState\n	// suspended says that the holder keeps the role against every soft claim, whatever state he is in.\n	suspended bool\n}\n'),
('l.handedBack && time.Since(l.at) >= 300*time.Second\n','l.handedBack && !l.suspended && time.Since(l.at) >= 300*time.Second\n'),
('	if !l.isLive() {\n		state = l.state\n	}\n','	if !l.isLive() {\n		state = l.state\n	}\n	if l.suspended && state == native.HolderGone {\n		state = native.HolderUnresponsive\n	}\n'),
('c.Mode == native.RoleClaimModeSoft && l.isLive() && !(','c.Mode == native.RoleClaimModeSoft && (l.suspended || l.isLive() && !('),
('l.process == c.ClientInstanceID),\n','l.process == c.ClientInstanceID)),\n'),
)
ed('late_orders_test.go',
# version 86, rule 2: an overtaken answer ends no wish where a soft claim still wins
('''			o.sees("a held for the wish is overtaken, and another session holds the role")
		}
''','''			if yields(o.lastNamed) {
				o.sees("a held for the wish is overtaken, and a soft claim still wins against the holder")
				o.wish.byForce = false
				return
			}
			o.sees("a held for the wish is overtaken, and another session holds the role")
		}
'''),
('''		overtaken := !won && isLast &&''','''		if byForce := c.q.claim.Mode == native.RoleClaimModeHard; !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && yields(a.Holder) && lateHolder(a.Holder) != twinKnown {
			switch {
			case byForce:
				o.sees("a claim by force is refused in the name of a holder against whom a soft claim still wins")
				o.wish.byForce = false
				return
			case a.Holder.HandedBack && a.Holder.HolderState == native.HolderLive:
				o.sees("a soft claim is refused while its holder gives the role up")
				o.wish.givenUp = true
				return
			}
		}
		overtaken := !won && isLast &&'''),
('''		if overtaken && o.known.isOther() {
''','''		if overtaken && o.known.isOther() && yields(o.lastNamed) {
			o.wish.byForce = false
			return
		}
		if overtaken && o.known.isOther() {
'''),
('	looks bool\n','	looks bool\n	// givenUp says that the claim was refused while its holder gives the role up: the host may hear pending or lost (version 86).\n	givenUp bool\n'),
('	lastNamed *native.RoleLeaseHolder\n','	lastNamed *native.RoleLeaseHolder\n	// heldBefore says that the last word before this one was held: the host may hear of the loss of that hold.\n	heldBefore bool\n'),
('		last, lastHolder, open := o.lastSaid, o.lastHolder, o.lastOpen\n','		last, lastHolder, open := o.lastSaid, o.lastHolder, o.lastOpen\n		o.heldBefore = last.kind == nativeclient.WordHeld\n'),
('holder == k.holder && yields(o.lastNamed):\n','holder == k.holder && yields(o.lastNamed) && !o.wish.givenUp && !o.heldBefore:\n'),
('	case w == nativeclient.WordPending && k.holder != twinKnown:\n','	case w == nativeclient.WordPending && k.holder != twinKnown && !(o.wish.open && o.wish.givenUp):\n'),
('''		if w == nativeclient.WordLost && o.wish.open && (o.wish.mayEnd || o.wish.denied) && o.known.isOther() && holder == o.known.holder {
''','''		if w == nativeclient.WordLost && o.wish.open && (o.wish.givenUp || (o.wish.mayEnd || o.wish.denied) && !yields(o.lastNamed)) && o.known.isOther() && holder == o.known.holder {
'''),
('	{1, false, "the holder hands the role back", otherHolds,','''	{1, false, "the holder is suspended, and has gone", otherHolds, func(o *lateOrder) {
		o.r.svc.with(func() { l := o.r.svc.leases[reviewer]; l.suspended, l.state = true, native.HolderGone })
	}},
	{1, false, "the holder hands the role back", otherHolds,'''),
)
s=open(D+'late_scripts_test.go').read()
s=s.replace('''	case "B goes", "C goes":
''','''	case "B is suspended":
		svc.with(func() { l := svc.leases[reviewer]; l.suspended, l.state = true, native.HolderGone })
	case "B goes", "C goes":
''')
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S39 a claim by force is refused in the name of a holder that has gone", "version 86, section 2", "none", 90, "claim@5-6 arrives 8", "1 B takes, 5 host force, 6 C takes, 7 C goes", 300},
	{"S40 the holder of a role that the host held goes before the host hears of him", "version 86, section 2", "held", 90, "claim@101-102 waits 300", "95 B takes, 96 B goes, 100 push, 101 host claim", 700},
	{"S41 a held comes after another session has had the role, and it has gone", "version 86, rule 2", "none", 90, "claim@5 answers 12, read@5-8 quick", "5 host claim, 6 B takes, 7 B goes, 8 push", 400},
	{"S42 the holder hands the role back before the host claims it", "version 86, section 2", "none", 90, "", "1 B takes, 4 B back, 5 host claim", 700},
	{"S43 a suspended holder that has gone keeps the role", "claim.go, row 6", "none", 90, "claim@5-6 waits 200", "1 B takes, 2 B is suspended, 5 host claim", 600},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
ed('late_orders_test.go',('		return unseenKnown\n	}\n	return lateHolder(h)\n','		return unseenKnown\n	}\n	if h.Session == mySession && h.ClientInstanceID != myProcess {\n		return twinKnown\n	}\n	return lateHolder(h)\n'))
