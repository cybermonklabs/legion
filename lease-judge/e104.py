import sys; sys.path.insert(0,'/legion/scratch/tmp/t9024'); import edlib
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
edlib.ed(D+'late_orders_test.go',
('''			o.early = "the host hears of the loss more than five seconds after superseded"
			return
		}
''','''			o.early = "the host hears of the loss more than five seconds after superseded"
			return
		case w == nativeclient.WordPending && last.kind == nativeclient.WordHeld && o.wish.open && !o.wish.givenUp.IsZero() && o.known.isOther() && !o.known.either:
			o.early = "the host hears pending for a hold that is over, and it has not heard first that the hold is lost"
			return
		}
'''))
s=open(D+'late_scripts_test.go').read()
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S49 the host claims beside a hold that is over, and its holder has handed the role back", "version 87, section 2", "held", 90, "", "100 B takes, 101 B back, 102 host claim", 700},
	{"S50 as S49, and the host claims nothing", "version 87, section 2", "held", 90, "", "100 B takes, 101 B back", 700},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
