D='/legion/scratch/tmp/t9024/plan360/endings/late/'
def ed(p,*rs):
    t=open(D+p).read()
    for a,b,*n in rs:
        n=n[0] if n else 1
        assert t.count(a)==n,(p,t.count(a),a[:160]); t=t.replace(a,b)
    open(D+p,'w').write(t)
# the service as claim.go, held.go and act.go of the role service have it
ed('service_test.go',
('	handedBack, free            bool\n}\n','''	handedBack, free            bool
	// at is when the holder handed the role back, and state how it counts: live where nothing is named.
	at    time.Time
	state native.HolderState
}

// noneHolds says whether nobody holds the role: it was released, or handed back 300 seconds ago.
func (l *lease) noneHolds() bool {
	return l == nil || l.free || l.handedBack && time.Since(l.at) >= 300*time.Second
}

func (l *lease) isLive() bool { return l.state == "" || l.state == native.HolderLive }
'''),
('''	if l.free {
		return nil
	}
	return &native.RoleLeaseHolder{Session: l.session, ClientInstanceID: l.process, HolderState: native.HolderLive, HandedBack: l.handedBack}
''','''	if l.noneHolds() {
		return nil
	}
	state := native.HolderLive
	if !l.isLive() {
		state = l.state
	}
	return &native.RoleLeaseHolder{Session: l.session, ClientInstanceID: l.process, HolderState: state, HandedBack: l.handedBack}
'''),
('''		case mine && !l.handedBack:
			l.authority = r.Authority
		case l != nil && !l.free && !l.handedBack && c.Mode == native.RoleClaimModeSoft && l.session != c.PreviousSessionID,
			l != nil && !l.free && c.IfEpoch != nil && *c.IfEpoch != l.epoch && !(mine && l.handedBack):
			return claimAnswer(''','''		case !l.noneHolds() && mine && !l.handedBack:
			l.authority = r.Authority
		case !l.noneHolds() && !mine && c.Mode == native.RoleClaimModeSoft && l.isLive() && !(l.session == c.PreviousSessionID && l.session != mySession && l.process == c.ClientInstanceID),
			!l.noneHolds() && !mine && c.Mode == native.RoleClaimModeHard && c.IfEpoch != nil && *c.IfEpoch != l.epoch:
			return claimAnswer('''),
('		case !s.sees(r.Authority, r.Role) && !mine:\n','		case !s.sees(r.Authority, r.Role):\n'),
('	case !mine || l.epoch != r.Epoch:\n','	case l.free || l.session != mySession || l.epoch != r.Epoch:\n'),
('''			l.free, l.handedBack = r.release.Mode == native.RoleReleaseModeRelease, r.release.Mode == native.RoleReleaseModeHandBack
''','''			if l.free = r.release.Mode == native.RoleReleaseModeRelease; !l.free && !l.handedBack {
				l.handedBack, l.at = true, time.Now()
			}
'''),
)
ed('late_orders_test.go',
# who can still lose the role to a soft claim
('func (o *lateOrder) endsWish(c *lateCall, isLast bool, was known) {\n','''// yields says whether a soft claim still wins against this holder: he is not live, has handed the role back, or is the last
// session of this program (version 85, section 2).
func yields(h *native.RoleLeaseHolder) bool {
	return h != nil && (h.HolderState != native.HolderLive || h.HandedBack || h.Session == lastSession)
}

// holderOf is the holder that an answer names.
func holderOf(c *lateCall) *native.RoleLeaseHolder {
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil {
		return a.Holder
	}
	if a, err := native.DecodeRoleClaimAnswer(c.raw); c.q.Verb == native.RoleCallVerbClaim && err == nil {
		return a.Holder
	}
	return nil
}

func (o *lateOrder) endsWish(c *lateCall, isLast bool, was known) {
'''),
('(!o.wish.byForce || c.q.claim.Mode == native.RoleClaimModeHard || strings.Contains(string(c.raw), `"`+native.RoleClaimResultHeld+`"`)):\n','(!o.wish.byForce || c.q.claim.Mode == native.RoleClaimModeHard || !o.wish.goes.IsZero() && !c.q.At.Before(o.wish.goes) && strings.Contains(string(c.raw), `"`+native.RoleClaimResultHeld+`"`)):\n'),
('''			o.wish.looks = false
			if o.known.isOther() {
				o.wish.open = false
				return
			}
''','''			o.wish.looks = false
			if o.known.isOther() && !yields(a.Holder) {
				o.wish.open = false
				return
			}
'''),
('''		if err == nil && o.known.isOther() && lateHolder(a.Holder) == o.known.holder && o.waits(native.RoleCallVerbClaim) > 0 {
''','''		if err == nil && o.known.isOther() && lateHolder(a.Holder) == o.known.holder && yields(a.Holder) {
			o.sees("a read names a holder against whom the host's soft claim still wins")
			return
		}
		if err == nil && o.known.isOther() && lateHolder(a.Holder) == o.known.holder && o.waits(native.RoleCallVerbClaim) > 0 {
'''),
('		switch waited := o.wish.goes.IsZero() || o.waits(native.RoleCallVerbClaim) > 0 || o.wish.blind; {\n','''		switch waited := o.wish.goes.IsZero() || o.waits(native.RoleCallVerbClaim) > 0 || o.wish.blind; {
		case o.known.isOther() && yields(a.Holder) && (o.wish.epoch != 0 && a.HolderEpoch > o.wish.epoch || o.wish.epoch == 0 && (o.wish.blind || !o.wish.nobody.IsZero() && waited)):
			o.sees("a read names a holder against whom a soft claim still wins, and the claim by force does not")
			o.wish.byForce = false
'''),
# the word lost while the claim still wins
('	case w == nativeclient.WordPending && k.holder != twinKnown:\n','''	case w == nativeclient.WordLost && o.wish.open && k.isOther() && !k.either && holder == k.holder && yields(o.lastNamed):
		return "the host hears lost, and its claim still wins against that holder"
	case w == nativeclient.WordPending && k.holder != twinKnown:
'''),
('				p.o.hearsName(p.c)\n','''				if h := holderOf(p.c); h != nil && lateHolder(h) == p.o.known.holder {
					p.o.lastNamed = h
				}
				p.o.hearsName(p.c)
'''),
('	superAt, againHeard, claimWent time.Time','	// lastNamed is the holder as the last answer named him that says who the library knows.\n	lastNamed *native.RoleLeaseHolder\n	superAt, againHeard, claimWent time.Time'),
('	case !o.known.isOther() || o.known.either || o.known.holder == unseenKnown:\n		o.named','	case !o.known.isOther() || o.known.either || o.known.holder == unseenKnown || yields(holderOf(c)):\n		o.named'),
('&& o.wish.byForce && (o.wish.blind || !o.wish.nobody.IsZero()) && o.known.isOther() && !o.known.either {\n','&& o.wish.byForce && (o.wish.blind || !o.wish.nobody.IsZero()) && o.known.isOther() && !o.known.either && !yields(o.lastNamed) {\n'),
('&& (o.known.holder != was.holder || o.known.top != was.top) {\n					o.wish.mayEnd = true\n','&& (o.known.holder != was.holder || o.known.top != was.top) && !yields(o.lastNamed) {\n					o.wish.mayEnd = true\n'),
# rule 8: "nobody" asks whether a wish is open
(' && !k.either && o.wish.open && (o.wish.goes.IsZero() || !o.claimHeard) && o.waits(native.RoleCallVerbClaim) <= 0:\n',' && !k.either && o.wish.open && o.waits(native.RoleCallVerbClaim) <= 0:\n'),
(' && !o.known.isMine() && (l.session == "" || l.free):\n		return "the host wants',' && !o.known.isMine() && (l.session == "" || (&l).noneHolds() || !(&l).isLive()):\n		return "the host wants'),
# the holder goes, or hands the role back
('	{2, false, "another process of the session takes the role", always,','''	{1, false, "the holder goes", otherHolds, func(o *lateOrder) { o.r.svc.with(func() { o.r.svc.leases[reviewer].state = native.HolderGone }) }},
	{1, false, "the holder hands the role back", otherHolds, func(o *lateOrder) {
		o.r.svc.with(func() { l := o.r.svc.leases[reviewer]; l.handedBack, l.at = true, time.Now() })
	}},
	{2, false, "another process of the session takes the role", always,'''),
('	return l.session != "" && (l.session != mySession || l.process != myProcess) && !l.free\n','	return l.session != "" && (l.session != mySession || l.process != myProcess) && !(&l).noneHolds()\n'),
)
ed('late_scripts_test.go',
('	case "B back":\n		svc.with(func() { svc.leases[reviewer].handedBack = true })\n','''	case "B back", "C back":
		svc.with(func() { l := svc.leases[reviewer]; l.handedBack, l.at = true, time.Now() })
	case "B goes", "C goes":
		svc.with(func() { svc.leases[reviewer].state = native.HolderGone })
'''),
('	o.r.start(t)\n	runs := func','''	if s.starts == "last" {
		o.r.config.PreviousSession = lastSession
		o.r.svc.with(func() { o.r.svc.grant(reviewer, lastSession, myProcess) })
	}
	o.r.start(t)
	runs := func'''),
)
s=open(D+'late_scripts_test.go').read()
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S32 the host's claim has to wait, and a look names a holder that has gone", "version 85, K22.6", "none", 90, "claim@5-6 waits 1800", "5 host claim, 6 B takes, 7 B goes", 2400},
	{"S33 as S32, and the holder hands the role back", "version 85, K22.6", "none", 90, "claim@5-6 waits 1800", "5 host claim, 6 B takes, 80 B back", 2400},
	{"S34 the claim of a new session has to wait, and its last session has the role", "version 85, K22.6 and K8", "last", 90, "claim@0-1 waits 200", "1 push", 700},
	{"S35 a claim by force has to wait, and a newer holder has gone", "version 85, K22.6, by force", "none", 90, "claim@5-6 waits 1800", "1 B takes, 5 host force, 6 C takes, 7 C goes", 2400},
	{"S36 as S35, and the holder hands the role back", "version 85, K22.6, by force", "none", 90, "claim@5-6 waits 1800", "1 B takes, 5 host force, 6 C takes, 80 C back", 2400},
	{"S37 a claim by force without an epoch has to wait, and the holder has gone", "version 85, K4.4", "none", 90, "claim@5-6 waits 1800", "5 host force, 6 B takes, 7 B goes", 2400},
	{"S38 as S37, and the holder hands the role back", "version 85, K4.4", "none", 90, "claim@5-6 waits 1800", "5 host force, 6 B takes, 80 B back", 2400},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)

p=D+'late_orders_test.go'; t=open(p).read()
a='	twinProcess = "process-0"\n'; assert t.count(a)==1; t=t.replace(a,a+'	lastSession = "01a2a80a-e8ad-7241-9081-1218b905fe00"\n'); open(p,'w').write(t)
