D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''		if w == nativeclient.WordHeld && o.wish.open && (o.wish.readMine || o.wish.mayEnd || !o.wish.byForce) && o.known.isMine() {
			o.wish.open, o.wish.held = false, true
		}
''','''		if w == nativeclient.WordHeld && o.wish.open && o.known.isMine() {
			if o.wish.told = !o.wish.byForce; o.wish.readMine || o.wish.mayEnd {
				o.wish.open, o.wish.held = false, true
			}
		}
''')
r('	held, served  bool\n	open, byForce bool\n','	held, served  bool\n	open, byForce bool\n	// told says that the host has heard held since its word, by the answer to a call from before it: the wish still waits for its\n	// own answer, and a library may let it rest.\n	told bool\n')
r('	case o.wish.open && since(o.movedAt) > mostPause:','	case o.wish.open && !o.wish.told && since(o.movedAt) > mostPause:')
r('!releases && !o.releasing && o.wish.open && !o.known.isMine() && (l.session','!releases && !o.releasing && o.wish.open && !o.wish.told && !o.known.isMine() && (l.session')
r('	case !waits && !releases && !o.releasing && o.wish.open && !o.wish.served:','	case !waits && !releases && !o.releasing && o.wish.open && !o.wish.told && !o.wish.served:')
r('last != nativeclient.WordPending && (o.wish.open || !told)','last != nativeclient.WordPending && (o.wish.open && !o.wish.told || !told)')
r('c.number >= o.wish.first && (!o.wish.byForce || c.q.claim.Mode == native.RoleClaimModeHard):','c.number >= o.wish.first && (!o.wish.byForce || c.q.claim.Mode == native.RoleClaimModeHard || strings.Contains(string(c.raw), `"`+native.RoleClaimResultHeld+`"`)):')
r('''		if won || a.Result == native.RoleClaimResultRefused && isLast && lateHolder(a.Holder) != twinKnown''','''		o.wish.mayEnd = o.wish.mayEnd || !won && isLast && lateHolder(a.Holder) == twinKnown
		if won || a.Result == native.RoleClaimResultRefused && isLast && lateHolder(a.Holder) != twinKnown''')
r('o.wanted && o.barredUnder != o.rights+1 && ','o.wanted && o.barredUnder != o.rights+1 && q.Epoch != o.givesUp && ')
r('''	if q.Verb == native.RoleCallVerbRelease {
		o.letsOut = append(''','''	if q.Verb == native.RoleCallVerbRelease {
		if o.barredUnder == o.rights+1 {
			o.givesUp = q.Epoch
		}
		o.letsOut = append(''')
r('	narrow      bool\n','	narrow      bool\n	// givesUp is the epoch that the library releases because the rights no longer reach the role: that release goes on.\n	givesUp uint64\n')
r('	o.claimBy = time.Now().Add(pause*5/4 + 1500*time.Millisecond)\n','	if !o.wish.goes.IsZero() && time.Since(o.wish.goes) < time.Minute {\n		pause = max(pause, pauses[min(o.again+1, len(pauses)-1)])\n	}\n	o.claimBy = time.Now().Add(pause*5/4 + 1500*time.Millisecond)\n')
open(D+'late_orders_test.go','w').write(t)
