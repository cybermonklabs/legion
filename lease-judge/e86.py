D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	if o.lastWord(o.saidBefore) == nativeclient.WordPending {
		pause = time.Minute
	}
''','''	if o.lastWord(o.saidBefore) == nativeclient.WordPending || o.known.holder == twinKnown {
		pause = time.Minute
	}
''')
r('(o.wish.open || last == nativeclient.WordHeld) && since(o.claimBy) > 0:','(o.wish.open || last == nativeclient.WordHeld) && since(latest(o.claimBy, o.rightsAt.Add(6500*time.Millisecond))) > 0:')
r('findsStill(p.c, was); p.o.known.isOther() {','findsStill(p.c, was); p.o.known.isOther() || p.o.known.isMine() {')
r('a.HolderEpoch > was.top || !was.over || !c.q.At.After(was.since) {','a.HolderEpoch > was.top || !was.over || c.q.At.Before(was.since) {')
i=t.index("	case !waits && !releases && !o.releasing && o.waits(native.RoleCallVerbClaim) <= 0 && o.unheard()")
t=t[:i]+'''	case how == flowsOn && o.known.over && !o.stillSeen.IsZero() && time.Since(o.stillSeen) < mostPause:
		return ""
'''+t[i:]
r('	case knows, how == flowsOn && o.known.over && !o.stillSeen.IsZero() && time.Since(o.stillSeen) < mostPause:\n','	case knows:\n')
# one order again, by its number
r('''	first := uint64(0)
	fmt.Sscan(os.Getenv("FIRST"), &first)
''','''	first := uint64(0)
	fmt.Sscan(os.Getenv("FIRST"), &first)
	if n := os.Getenv("ONE"); n != "" {
		var number uint64
		fmt.Sscan(n, &number)
		synctest.Test(t, func(t *testing.T) {
			wrong, how, o := playLateOrder(t, number)
			fmt.Printf("ONE %d | %s: %s\\n%s\\n", number, how, wrong, strings.Join(o.traced, "\\n"))
		})
		return
	}
''')
r('''					wrong, how, o := playLateOrder(t, (first+i)*shares+share)
''','''					number := (first+i)*shares + share
					wrong, how, o := playLateOrder(t, number)
''')
r('''shortest[wrong] = o.traced
''','''shortest[wrong] = append([]string{fmt.Sprintf("   0.00  order %d", number)}, o.traced...)
''')
open(D+'late_orders_test.go','w').write(t)
