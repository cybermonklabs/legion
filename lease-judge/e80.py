D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
# a try after another of the same call is no hurry
r('o.twinRow < 1 || !o.callFrom[native.RoleCallVerbClaim].IsZero() ||','o.twinRow < 1 || o.callFrom[native.RoleCallVerbClaim].Before(time.Now()) ||')
# what is known: three causes of the comparison with the text
r('	c.went, c.knew, c.holder, c.overThen = k.turn, k.top, k.holder, k.over\n','	c.went, c.knew, c.holder, c.heldAt, c.overThen = k.turn, k.top, k.holder, k.at, k.over\n')
r('''	holder string
	raw    []byte
''','''	holder string
	// heldAt is the epoch under which the library knew the holder when the call went out, or 0.
	heldAt uint64
	raw    []byte
''')
r('holder == c.holder && k.holder == nobodyKnown && k.at != 0 && k.goneOf(k.at).since > c.went {','holder == c.holder && k.holder == nobodyKnown && k.at != 0 && k.at == c.heldAt && k.goneOf(k.at).since > c.went {')
r('''} else if c.knew == k.top && (holder != c.holder || k.at != 0 && k.at < k.top) && holder != nobodyKnown && c.went >= k.refusal {
				k.holder''','''} else if c.knew == k.top && holder != c.holder && holder != nobodyKnown && c.went >= k.refusal {
				if k.lowHeld != 0 && k.holder == nobodyKnown && k.asked > c.went {
					k.doubt = k.turn
				}
				k.holder''')
r('''				k.names(c, 0, holder)
			}
''','''				if k.names(c, 0, holder); c.knew == k.top && holder == c.holder && k.holder == holder && k.at == 0 {
					k.at = c.heldAt
				}
			}
''')
r('''			if a.HolderEpoch < k.top && c.knew == k.top && k.isMine() {
''','''			if a.HolderEpoch < k.top && c.knew == k.top {
				k.lowHeld = k.turn
			}
			if a.HolderEpoch < k.top && c.knew == k.top && k.isMine() {
''')
r('''	lowInHold bool
''','''	lowInHold bool
	// lowHeld is when a claim was answered held under a lower epoch than the library knew, as after a restore.
	lowHeld int
''')
r('''		default:
			k.names(c, a.HolderEpoch, lateHolder(a.Holder))
''','''		default:
			if a.HolderEpoch == 0 && c.knew == k.top && k.over && k.holder == "" && c.went < k.asked {
				k.doubt = k.turn
			}
			k.names(c, a.HolderEpoch, lateHolder(a.Holder))
''')
# rule 2 of version 84: a refusal that a newer epoch has overtaken asks once
i=t.index("		overtaken := !won && isLast && lateHolder(a.Holder) == twinKnown"); j=t.index('\n',i)
t=t[:i]+'''		overtaken := !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && lateHolder(a.Holder) != mineKnown && c.knew < o.known.top && o.known.holder != refusedFor(a.Holder)
		if overtaken && o.known.isOther() {
			o.sees("a refusal for the wish names another holder than the newer one that the library has learned since")
			o.wish.byForce, o.wish.asks, o.wish.asksTill, o.newsAt = false, true, time.Now().Add(6*time.Second), time.Now()
			return
		}'''+t[j:]
r('(lateHolder(a.Holder) != twinKnown || overtaken && o.known.isOther()) &&','lateHolder(a.Holder) != twinKnown &&')
# the end of the run falls beside a claim
r('''	case !waits && !releases && !o.releasing && o.waits(native.RoleCallVerbClaim) <= 0 && o.unheard():
''','''	case !waits && !releases && !o.releasing && o.waits(native.RoleCallVerbClaim) <= 0 && o.unheard() && (o.claimHeard || time.Since(o.claimedAt) > 5*time.Second):
''')
r('&& mine && !releases && time.Since(o.claimedAt) < 14*time.Minute:','&& mine && !releases && time.Since(o.claimedAt) < 14*time.Minute && !o.restoredAt.After(latest(o.lookAt, o.claimedAt)):')
r('''		o.sees("a restore brings a lease back, the session's own %t", o.saved.session == mySession)
''','''		o.sees("a restore brings a lease back, the session's own %t", o.saved.session == mySession)
		o.restoredAt = time.Now()
''')
r('''	stillSeen time.Time
''','''	stillSeen time.Time
	// restoredAt is when a restore last brought a lease back.
	restoredAt time.Time
''')
# a claim that goes in the moment of the answer goes after it
r('c.knew == was.top) && c.q.At.After(was.since):','c.knew == was.top) && !c.q.At.Before(was.since):')
r('a.HolderEpoch < was.top && c.knew == was.top) && c.q.At.After(was.since) {','a.HolderEpoch < was.top && c.knew == was.top) && !c.q.At.Before(was.since) {')
# a read that says not_allowed may count for the row of rule 10 or not
i=t.index('	case o.known.over && !was.over && (o.known.holder == againKnown ||'); j=t.index('		o.owesClaim()\n',i)+len('		o.owesClaim()\n')
t=t[:j]+'''		o.mayNotCount = o.mayNotCount || strings.Contains(string(c.raw), `"`+string(native.LeaseResultNotAllowed)+`"`)
'''+t[j:]
r('!(o.known.isOther() && o.known.top > o.wish.looked) &&','!((o.known.isOther() || o.known.holder == twinKnown) && o.known.top > o.wish.looked) &&')
r('''			o.checkBy = time.Now().Add(max(pauses[min(max(o.again, len(o.counted))+1,''','''			o.checkBy = time.Now().Add(max(pauses[min(max(o.again, len(slices.DeleteFunc(slices.Clone(o.callsAt[native.RoleCallVerbClaim]), func(at time.Time) bool { return time.Since(at) > time.Minute })))+1,''')
r('''	case w == nativeclient.WordLost && k.released &&''','''	case w == nativeclient.WordLost && k.holder == nobodyKnown && k.at != 0 && !k.released && !k.either && o.wish.open && !o.wish.goes.IsZero() && !o.claimHeard:
		return "the host hears lost while its claim is out, and nobody has the role"
	case w == nativeclient.WordLost && k.released &&''')
open(D+'late_orders_test.go','w').write(t)
