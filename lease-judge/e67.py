D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	// refusedAt is when the last refusal''','''	// lowAt is when a read last named a lower epoch than the library knew, as after a restore, and doubt is when such an answer
	// and another crossed: each holder that one of them names may count, or nobody, until a read that went out after that.
	lowAt, doubt int
	// lowInHold says that such a read came while this session held the role.
	lowInHold bool
	// refusedAt is when the last refusal''')
r('''	case epoch == 0 && c.knew == k.top && holder == nobodyKnown && k.holder == mineKnown && !k.over:
		k.over, k.holder, k.by = true, nobodyKnown, c.q.Verb
''','''	case epoch == 0 && c.knew == k.top && holder == nobodyKnown && k.holder == mineKnown && !k.over:
		k.over, k.holder, k.by, k.asked = true, nobodyKnown, c.q.Verb, max(k.asked, c.went)
''')
r('''func (k *known) takes(t *testing.T, c *lateCall, isLast bool) {
	k.turn++
''','''func (k *known) takes(t *testing.T, c *lateCall, isLast bool) {
	k.turn++
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && isLast && c.went > k.doubt && a.Result != native.LeaseResultUnavailable {
		k.doubt = 0
	}
	before := *k
	k.learns(t, c, isLast)
	k.crosses(c, before)
}

// crosses notes where an answer that names a lower epoch and another one speak of the holder, and neither was asked after the other
// had come: after a restore either may count (rule 2).
func (k *known) crosses(c *lateCall, before known) {
	var low bool
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil {
		low = k.lowers(c, a.HolderEpoch)
	}
	switch {
	case k.top != before.top:
		k.doubt, k.lowAt, k.lowInHold = 0, 0, false
		return
	case low && c.went < before.heardAt, before.lowAt != 0 && c.went < before.lowAt, before.lowInHold && before.isMine() && !k.isMine():
		k.doubt = k.turn
	}
	if low {
		k.lowAt, k.lowInHold = k.turn, k.isMine()
	}
	k.heardAt = k.turn
	if k.doubt != 0 {
		k.either = true
	}
}

func (k *known) learns(t *testing.T, c *lateCall, isLast bool) {
''')
r('''	lowAt, doubt int
''','''	lowAt, doubt, heardAt int
''')
r('''			if holder := refusedFor(a.Holder); c.knew == k.top &&''','''			if holder := refusedFor(a.Holder); holder == c.holder && k.holder == nobodyKnown && k.at != 0 && k.goneOf(k.at).since > c.went {
				k.refusal = max(k.refusal, c.went)
			} else if c.knew == k.top &&''')
r('''c.q.Epoch <= k.top && k.holder != mineKnown {
				k.holder, k.by = nobodyKnown, c.q.Verb
''','''c.q.Epoch <= k.top && k.holder != mineKnown && c.went > k.asked {
				k.holder, k.by, k.asked = nobodyKnown, c.q.Verb, c.went
''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"K13 a slow read names a holder whose release is known"'); j=s.index('\n',i); print(s[i:j])
