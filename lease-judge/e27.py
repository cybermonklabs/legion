D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:100]); t=t.replace(a,b)
r('''		k.over, k.holder, k.by = true, nobodyKnown, c.q.Verb
	case epoch == 0 && c.knew''','''		k.over, k.holder, k.by = true, nobodyKnown, c.q.Verb
	case epoch == 0 && c.knew == k.top && holder == nobodyKnown && k.holder == mineKnown && !k.over:
		k.over, k.holder, k.by = true, nobodyKnown, c.q.Verb
	case epoch == 0 && c.knew''')
r('''	case w == nativeclient.WordLost && o.known.isOther() &&''','''	case w == nativeclient.WordLost && o.known.holder == twinKnown && !o.known.either:
		o.early = "the host hears lost, and another process of the session has the role"
	case w == nativeclient.WordLost && o.known.isOther() &&''')
r('''	rightsAt, newsAt         time.Time
''','''	rightsAt, newsAt, twinAt time.Time
	twins                    bool
''')
r('''					o.turned = time.Now()
				}
''','''					if o.turned = time.Now(); o.known.holder == twinKnown {
						o.twinAt = time.Now()
					}
				}
''')
r('''	case byForce && !(o.wanted && o.wish.byForce):
''','''	case o.known.holder == twinKnown && !o.known.either && o.hurriesTwin(byForce):
		o.early = "a claim goes at once, and another process of the session has the role"
	case byForce && !(o.wanted && o.wish.byForce):
''')
r('''// judgesClaim judges a claim as it goes out.
''','''// hurriesTwin says whether a claim goes at the news that another process of the session has the role, or less than five
// seconds after that and after the claim before it (K2). The first claim for a word of the host may go at once.
func (o *lateOrder) hurriesTwin(byForce bool) bool {
	all := o.callsAt[native.RoleCallVerbClaim]
	if len(all) < 2 || o.wish.open && (!o.wish.served || o.wish.goes.IsZero() || byForce && !o.wish.byForce) {
		return false
	}
	before := all[len(all)-2]
	if news := latest(o.dialed, o.rightsAt); !news.Before(before) {
		return false
	}
	at := time.Since(o.twinAt)
	return at < 100*time.Millisecond || at < shortest && time.Since(before) < shortest
}

// judgesClaim judges a claim as it goes out.
''')
r('''		o.r.svc.with(func() { o.r.svc.grant(reviewer, lateOthers[o.rand.IntN(len(lateOthers))], "other") })
''','''		if o.twins && o.rand.IntN(3) > 0 {
			o.says("  it is another process of the session")
			o.r.svc.with(func() { o.r.svc.grant(reviewer, mySession, twinProcess) })
			return
		}
		o.r.svc.with(func() { o.r.svc.grant(reviewer, lateOthers[o.rand.IntN(len(lateOthers))], "other") })
''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"F1 a release waits'; assert s.count(a)==1
s=s.replace(a,'''	{"P1 a claim by force after another process", "19397a65, the implementer's search", "held", 90, "claim@10 lost", "10 twin takes, 10.5 host force", 14},
	{"P2 lost in place of pending", "19397a65, the implementer's search", "held", 90, "claim@10-60 lost", "10 twin takes, 10.5 host force", 80},
	{"P3 a refusal overtaken by another process", "19397a65, the implementer's search", "held", 90, "claim@10 answers 14", "10 B takes, 10 host claim, 12 twin takes, 12 push", 200},
	{"K3 no lease, asked before a renewal", "the third reading of the list", "held", 90, "read@90 answers 93, claim@90 answers 92", "90.02 host claim, 90.06 gone", 300},
'''+a)
open(D+'late_scripts_test.go','w').write(s)
