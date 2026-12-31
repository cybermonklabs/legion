D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('		case a.Result == native.RoleClaimResultRefused && lateHolder(a.Holder) == mineKnown:\n','		case a.Result == native.RoleClaimResultRefused && (a.Reason == native.RoleClaimRefusalNotAllowed || lateHolder(a.Holder) == mineKnown):\n')
r('''		won := a.Result == native.RoleClaimResultHeld
		stands := won''','''		if a.Reason == native.RoleClaimRefusalNotAllowed {
			return
		}
		won := a.Result == native.RoleClaimResultHeld
		stands := won''')
r('		case a.Result == native.RoleClaimResultRefused:\n			if lateHolder(a.Holder) == mineKnown {','		case a.Reason == native.RoleClaimRefusalNotAllowed:\n			o.sees("a claim is refused for the rights%s", late)\n		case a.Result == native.RoleClaimResultRefused:\n			if lateHolder(a.Holder) == mineKnown {')
r('''		return time.Since(at)
	}
	told := o.known.top''','''		return time.Since(latest(at, o.rightsAt))
	}
	if o.narrow {
		return
	}
	told := o.known.top''')
r('	last := nativeclient.WordKind("nothing")\n	for _, w := range o.words[from:] {\n		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves {','	last := nativeclient.WordKind("nothing")\n	for _, w := range o.words[from:] {\n		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves && w.kind != nativeclient.WordNotAllowed {')
r('		if w != nativeclient.WordStill && w != nativeclient.WordMoves {\n			last = w','		if w != nativeclient.WordStill && w != nativeclient.WordMoves && w != nativeclient.WordNotAllowed {\n			last = w')
r('		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves {\n			last, told','		if w.kind != nativeclient.WordStill && w.kind != nativeclient.WordMoves && w.kind != nativeclient.WordNotAllowed {\n			last, told')
r('	if w == nativeclient.WordHeld || w == nativeclient.WordPending || w == nativeclient.WordLost {\n		last, lastHolder','	if w == nativeclient.WordNotAllowed {\n		o.lastSaid = wordAt{}\n		return\n	}\n	if w == nativeclient.WordHeld || w == nativeclient.WordPending || w == nativeclient.WordLost {\n		last, lastHolder')
open(D+'late_orders_test.go','w').write(t)
