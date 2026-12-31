D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''			o.wish.open, o.wish.held = false, stands || o.known.isMine()
		}
''','''			o.wish.open, o.wish.held = false, stands || o.known.isMine()
			if o.mustName = ""; !won && refusedFor(a.Holder) == o.known.holder && o.known.isOther() && o.known.holder != unseenKnown {
				o.mustName = o.known.holder
			}
		}
''')
r('	case how == flowsOn && o.known.either:\n','	case o.known.either && (how == flowsOn || o.known.both):\n')
r('''	case how == flowsLong && mine && !o.brought && !waits:
''','''	case !waits && o.mustName != "" && o.mustName == o.known.holder && last == nativeclient.WordLost && lost[len(lost)-1].Holder == nil:
		return "the host's claim is refused in the name of another session, and the last word it hears is lost without a name"
	case how == flowsLong && mine && !o.brought && !waits:
''')
r('	besideHold               time.Time\n','''	besideHold               time.Time
	// mustName is who the refusal named that ended the host's wish: the host hears of the loss with that name (K14).
	mustName string
''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	{"F1 a release waits, and the program ends"'; assert s.count(a)==1
s=s.replace(a,'	{"W4 lost without a name, and then the claim is refused", "both architects, 30 December; version 82, section 2", "held", 0, "read@10-30 lost, claim@12 lost, claim@15 answers 22", "10 B takes, 10 push, 12 host claim", 60},\n'+a)
open(D+'late_scripts_test.go','w').write(s)
