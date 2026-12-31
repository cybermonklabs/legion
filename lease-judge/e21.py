f='/legion/scratch/tmp/t9024/plan360/endings/late/late_orders_test.go'; t=open(f).read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('''	either bool
	by     string
}
''','''	either bool
	by     string
	since  time.Time
	refusal time.Time
}
''')
# refusal that names a new holder
r('''			mine := c.knew == k.top && k.holder == mineKnown && !k.over
			k.names(c, 0, lateHolder(a.Holder))
''','''			mine := c.knew == k.top && k.holder == mineKnown && !k.over
			if holder := lateHolder(a.Holder); c.knew == k.top && holder != c.holder && holder != nobodyKnown && !c.q.At.Before(k.refusal) {
				k.holder, k.over, k.by, k.asked, k.refusal = holder, true, c.q.Verb, time.Now(), c.q.At
			} else {
				k.names(c, 0, holder)
			}
''')
r('''	knew   uint64
''','''	knew   uint64
	holder string
''')
r('knew: o.known.top, conn: conn','knew: o.known.top, holder: o.known.holder, conn: conn')
# wish
r('''	nobody        bool
	asks          bool
''','''	nobody        time.Time
	asks          bool
	asksTill      time.Time
	epoch         uint64
	tries         int
''')
r('''	case o.wish.open && o.wish.asks && !byForce:''','''	case byForce && q.claim.IfEpoch == nil && (o.wish.nobody.IsZero() || time.Since(o.wish.nobody) > time.Second):
		o.early = "a claim by force without an epoch does not go at once after a read that found nobody"
	case byForce && q.claim.IfEpoch != nil && o.wish.epoch != 0 && *q.claim.IfEpoch != o.wish.epoch:
		o.early = "a claim by force names another epoch at its next try"
	case o.wish.open && o.wish.asks && !byForce:''')
r('''	if byForce {
		o.sees(''','''	if byForce {
		if q.claim.IfEpoch != nil {
			o.wish.epoch = *q.claim.IfEpoch
		}
		o.sees(''')
r('''		if won && !stands {
			switch o.known.holder {
			case nobodyKnown, againKnown, "":
				o.sees("a held for the wish is overtaken, and the holder is %q", o.known.holder)
				o.wish.byForce, o.wish.asks = false, o.known.holder == ""
				return
			}
			o.sees("a held for the wish is overtaken, and another session holds the role")
		}
''','''		if won && !stands {
			switch {
			case a.HolderEpoch == was.top && c.q.At.After(was.since):
				o.sees("a held of an epoch that was over when its claim went out")
				return
			case o.known.holder == nobodyKnown, o.known.holder == againKnown, o.known.holder == twinKnown, o.known.holder == "":
				o.sees("a held for the wish is overtaken, and the holder is %q", o.known.holder)
				if o.wish.byForce = false; o.known.holder == "" {
					o.wish.asks, o.wish.asksTill = true, time.Now().Add(6*time.Second)
				}
				return
			}
			o.sees("a held for the wish is overtaken, and another session holds the role")
		}
''')
r('''			o.wish.nobody = o.wish.nobody || o.wish.goes.IsZero()
			return
''','''			o.wish.nobody = time.Now()
			return
''')
r('''		case !mine && (o.wish.blind || o.wish.nobody && waited) &&''','''		case !mine && (o.wish.blind || !o.wish.nobody.IsZero() && waited) &&''')
r('''	case byForce && q.claim.IfEpoch == nil && o.known.top''','''	case byForce && q.claim.IfEpoch == nil && o.known.top''')
r('''				if o := p.o; o.known.top != was.top || o.known.over != was.over || o.known.holder != was.holder {
					o.turned = time.Now()
				}
''','''				if o := p.o; o.known.top != was.top || o.known.over != was.over || o.known.holder != was.holder {
					o.turned = time.Now()
				}
				if o := p.o; o.known.over && (!was.over || o.known.top != was.top) {
					o.known.since = time.Now()
				} else if o.known.since.IsZero() {
					o.known.since = was.since
				}
''')
r('''func (o *lateOrder) judgesDue() {
''','''func (o *lateOrder) judgesDue() {
	if o.wish.asks && time.Now().After(o.wish.asksTill) {
		o.wish.open, o.wish.asks = false, false
	}
''')
r('''	case last == nativeclient.WordHeld && told''','''	case o.known.holder == mineKnown && !o.known.over && last != nativeclient.WordHeld && since(o.turned) > mostDoubt:
		o.early = "the library was told by the answer to " + o.known.by + " that the session holds the role, and it neither says held nor gives it back"
	case last == nativeclient.WordHeld && told''')
r('''	o.judgesPace(q.Verb)
	o.judgesDue()
''','''	o.judgesDue()
	o.judgesPace(q.Verb)
''')
open(f,'w').write(t)
