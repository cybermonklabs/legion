D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''		if overtaken && o.known.isOther() {
			o.sees("a refusal for the wish names another holder than the newer one that the library has learned since")
			o.wish.byForce, o.wish.asks, o.wish.asksTill, o.newsAt = false, true, time.Now().Add(6*time.Second), time.Now()
			return
		}''','''		if overtaken && o.known.isOther() {
			o.sees("a refusal for the wish names another holder than the newer one that the library has learned since, another process %t", lateHolder(a.Holder) == twinKnown)
			if o.newsAt = time.Now(); lateHolder(a.Holder) == twinKnown {
				o.wish.byForce, o.wish.looks = false, true
				return
			}
			o.mayName, o.mayNameAt = refusedFor(a.Holder), o.known.top
		}''')
r('''		if err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			o.sees("a read after the host's soft claim''','''		if err == nil && a.Result != native.LeaseResultUnavailable && o.wish.looks {
			o.wish.looks = false
			if o.known.isOther() {
				o.wish.open = false
				return
			}
		}
		if err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			o.sees("a read after the host's soft claim''')
r('''	goesOn bool
	after  int
''','''	goesOn bool
	// looks says that a refusal in the name of another process of the session came after the library had learned of a newer
	// holder: one read decides, or the next claim.
	looks bool
	after int
''')
r('''	restoredAt time.Time
''','''	restoredAt time.Time
	// mayName is a holder that a refusal named after the library had learned of the epoch mayNameAt: the host may hear either.
	mayName   string
	mayNameAt uint64
''')
r('''k.isOther() && k.holder != unseenKnown && !k.either && holder != k.holder:''','''k.isOther() && k.holder != unseenKnown && !k.either && holder != k.holder && !(holder == o.mayName && k.top == o.mayNameAt):''')
open(D+'late_orders_test.go','w').write(t)
