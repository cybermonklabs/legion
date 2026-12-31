D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('	lastRead                 int\n','	lastRead                 int\n	mostAt                   map[string]time.Time\n	still                    uint64\n	stillAt                  time.Time\n')
r('heldAt: map[string]time.Time{},','heldAt: map[string]time.Time{}, mostAt: map[string]time.Time{},')
# known: a release of an ended epoch that is done
r('''			k.ends(c, nobodyKnown)
		}''','''			if k.ends(c, nobodyKnown); k.over && c.q.Epoch < k.top && k.holder != mineKnown {
				k.holder, k.by = nobodyKnown, c.q.Verb
			}
		}''')
r('''	if q.Verb == native.RoleCallVerbRelease {
		o.lets, o.releasing = q.Epoch, true
	}''','''	if q.Verb == native.RoleCallVerbRelease {
		if o.lets, o.releasing = q.Epoch, true; q.Epoch == o.still {
			o.still = 0
		}
	}''')
# named waits
r('''					p.o.heldAt[p.c.q.Verb] = till
''','''					p.o.heldAt[p.c.q.Verb], p.o.mostAt[p.c.q.Verb] = till, time.Now().Add(wait*5/4)
''')
r('[]time.Time{o.heldAt[native.RoleCallVerbClaim], o.heldAt[native.RoleCallVerbRead], o.heldAt[native.RoleCallVerbRelease], o.dialed}','[]time.Time{o.mostAt[native.RoleCallVerbClaim], o.mostAt[native.RoleCallVerbRead], o.mostAt[native.RoleCallVerbRelease], o.dialed}')
r('	last, since := o.lastWord(), func(','	last, since := o.lastWord(o.saidBefore), func(')
r('func (o *lateOrder) lastWord() nativeclient.WordKind {','func (o *lateOrder) lastWord(from int) nativeclient.WordKind {')
r('''	last := nativeclient.WordKind("nothing")
	for _, w := range o.words {
		if w.kind''','''	last := nativeclient.WordKind("nothing")
	for _, w := range o.words[from:] {
		if w.kind''')
t=t.replace('o.lastWord()','o.lastWord(0)')
r('''	case last == nativeclient.WordHeld && told''','''	case o.still != 0 && since(o.stillAt) > mostDoubt:
		o.early = fmt.Sprintf("the service still names the session with %d, which is over, and the library does not release it", o.still)
	case last == nativeclient.WordHeld && told''')
r('	case o.early != "" || o.ended || !o.wanted || o.releasing:\n','	case o.early != "" || o.ended || !o.wanted && o.still == 0 || o.releasing:\n')
# still held, by a claim or a read
r('''				o.sees("a held of an epoch that was over when its claim went out")
				return
''','''				o.sees("a held of an epoch that was over when its claim went out")
				o.still, o.stillAt = a.HolderEpoch, time.Now()
				return
''')
r('''				p.o.notes(p.c, isLast, was)
''','''				p.o.notes(p.c, isLast, was)
				p.o.findsStill(p.c, was)
''')
r('func namedWait(raw []byte)','''// findsStill takes in a read that names this session and process with an epoch that was over when it went out (rule 8).
func (o *lateOrder) findsStill(c *lateCall, was known) {
	if c.q.Verb != native.RoleCallVerbRead {
		return
	}
	a, _ := native.DecodeRoleLeaseRead(c.raw)
	if a.Holder == nil || a.Holder.HandedBack || lateHolder(a.Holder) != mineKnown || a.HolderEpoch > was.top || !was.over || !c.q.At.After(was.since) {
		return
	}
	o.sees("a read names the session with an epoch that was over when it went out")
	o.still, o.stillAt = a.HolderEpoch, time.Now()
}

func namedWait(raw []byte)''')
# refusals: what the library knows decides
r('''		counts := c.knew == was.top || a.Reason != native.RoleClaimRefusalHeldByOther || o.known.holder != nobodyKnown && o.known.holder != againKnown && o.known.holder != ""
''','')
r('''		if won || a.Result == native.RoleClaimResultRefused && isLast && counts && lateHolder(a.Holder) != twinKnown && lateHolder(a.Holder) != mineKnown {
''','''		if !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && lateHolder(a.Holder) != mineKnown && lateHolder(a.Holder) != twinKnown && o.known.holder != lateHolder(a.Holder) {
			o.sees("a refusal for the wish does not say who holds the role, and the holder is %q", o.known.holder)
			switch o.known.holder {
			case nobodyKnown, againKnown, twinKnown:
				o.wish.byForce = false
				return
			case "":
				o.wish.byForce, o.wish.asks, o.wish.asksTill = false, true, time.Now().Add(6*time.Second)
				return
			}
		}
		if won || a.Result == native.RoleClaimResultRefused && isLast && lateHolder(a.Holder) != twinKnown && lateHolder(a.Holder) != mineKnown {
''')
# the end
r('''	switch {
	case !wants && slices.ContainsFunc(since''','''	releases := time.Now().Before(o.mostAt[native.RoleCallVerbRelease])
	switch {
	case !wants && slices.ContainsFunc(since''')
r('	case !wants && how != flowsOn && mine:','	case !wants && how != flowsOn && mine && !releases:')
r('	case !wants && mine && knows && l.epoch == o.known.top:','	case !wants && mine && knows && l.epoch == o.known.top && !releases:')
r('	case !waits && o.wish.open && !o.wish.served:','	case !waits && !releases && !o.releasing && o.wish.open && !o.wish.served:')
r('	case !waits && o.unheard():','	case !waits && !releases && !o.releasing && o.unheard():')
open(D+'late_orders_test.go','w').write(t)
t=open(D+'late_scripts_test.go').read()
r('"claim@0 unheard, claim@1-1799 lost, read@1-1799 lost, claim@1799.5 arrives +8", "0 host claim, 1799.5 host claim, 1801','"claim@0 unheard, read@1-1799 lost, claim@1799 arrives +8", "0 host claim, 3 host release, 1799.5 host claim, 1801')
r('	{"T1 five','''	{"V14 a restore brings an old lease back", "version 81, K3.6", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored", 200},
	{"V15 a restore, and then a claim by force", "version 81, K3.7", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored, 85 host force", 200},
	{"V16 old answers after a claim by force", "version 81, K10.2", "held", 90, "", "5 remember, 10 B takes, 10 push, 20 old looks, 30 host force, 130 right again", 330},
	{"V17 a refusal behind a holder that has gone", "version 81, K13.14", "none", 90, "claim@88 answers 92", "5 B takes, 88 host claim, 89 free", 330},
	{"T1 five''')
open(D+'late_scripts_test.go','w').write(t)
