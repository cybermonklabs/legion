D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('			o.checkBy = time.Now().Add(max(o.rowPause()*5/4+1500*time.Millisecond, mostDoubt))\n','''			o.rowPause()
			o.checkBy = time.Now().Add(max(pauses[min(max(o.again, len(o.counted))+1, len(pauses)-1)]*5/4+1500*time.Millisecond, mostDoubt))
''')
r('	case last == nativeclient.WordPending && since(latest(o.claimedAt, o.lastSaid.at)) > mostPause:\n','	case last == nativeclient.WordPending && !(o.wish.open && o.wish.byForce) && since(latest(o.claimedAt, o.lastSaid.at)) > mostPause:\n')
r('		o.wish.mayEnd = o.wish.mayEnd || !won && isLast && lateHolder(a.Holder) == twinKnown\n','		o.wish.mayEnd = o.wish.mayEnd || !won && lateHolder(a.Holder) == twinKnown\n')
r('''holder == o.known.holder {
			o.wish.open = false
''','''holder == o.known.holder {
			o.wish.open, o.wish.goesOn = false, o.wish.byForce
''')
r('	case byForce && !(o.wanted && o.wish.byForce):\n','	case byForce && o.wish.goesOn && o.wanted:\n	case byForce && !(o.wanted && o.wish.byForce):\n')
r('	denied bool\n','	denied bool\n	// goesOn says that the wish may have ended with a word on the holder, or goes on by force over that holder.\n	goesOn bool\n')
r('	case !o.wish.open && o.known.isOther():\n','	case !o.wish.open && o.known.isOther() && !(byForce && o.wish.goesOn):\n')
open(D+'late_orders_test.go','w').write(t)
