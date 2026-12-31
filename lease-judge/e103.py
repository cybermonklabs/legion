import sys; sys.path.insert(0,'/legion/scratch/tmp/t9024'); import edlib
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
def ed(p,*rs): edlib.ed(D+p,*rs)
ed('late_orders_test.go',
('holder == k.holder && yields(o.lastNamed) && !o.wish.givenUp && !o.heldBefore:\n','holder == k.holder && yields(o.lastNamed) && !o.heldBefore:\n'),
('o.wish.open && (o.wish.givenUp || (o.wish.mayEnd || o.wish.denied) && !yields(o.lastNamed)) &&','o.wish.open && (o.wish.mayEnd || o.wish.denied) && !yields(o.lastNamed) &&'),
('	// givenUp says that the claim was refused while its holder gives the role up: the host may hear pending or lost (version 86).\n	givenUp bool\n','	// givenUp is when the claim was refused while its holder gives the role up: the host hears pending (version 86).\n	givenUp time.Time\n'),
('				o.wish.givenUp = true\n','				if o.wish.givenUp.IsZero() {\n					o.wish.givenUp = time.Now()\n				}\n'),
('!(o.wish.open && o.wish.givenUp):\n','!(o.wish.open && !o.wish.givenUp.IsZero()):\n'),
('	case last == nativeclient.WordPending && !(o.wish.open && o.wish.byForce) && since','	case o.wish.open && !o.wish.givenUp.IsZero() && last != nativeclient.WordPending && !o.wish.byForce && time.Since(o.wish.givenUp) > 10*time.Second && time.Since(o.lastSaid.at) > 10*time.Second:\n		o.early = "a claim was refused while its holder gives the role up, and the host has not heard that it is pending"\n	case last == nativeclient.WordPending && !(o.wish.open && o.wish.byForce) && since'),
('	case last == nativeclient.WordPending && (o.known.holder == twinKnown || o.twinOn):\n','	case last == nativeclient.WordPending && (o.known.holder == twinKnown || o.twinOn || o.wish.open && !o.wish.givenUp.IsZero()):\n'),
# a refusal of a claim by force that names nobody
('&& a.Reason == native.RoleClaimRefusalHeldByOther && yields(a.Holder) && lateHolder(a.Holder) != twinKnown {\n','&& a.Reason == native.RoleClaimRefusalHeldByOther && (yields(a.Holder) || byForce && a.Holder == nil) && refusedFor(a.Holder) != twinKnown {\n'),
)
s=open(D+'late_scripts_test.go').read()
a='	case "B is suspended":\n'; assert s.count(a)==1
s=s.replace(a,'	case "B suspends":\n		svc.with(func() { svc.leases[reviewer].suspended = true })\n'+a)
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S44 a session has handed the role back a minute before the host claims it", "version 86, K2.5", "none", 90, "", "1 B takes, 5 B back, 65 host claim", 700},
	{"S45 as S44, and that session takes the role again", "version 86, K2.5", "none", 90, "", "1 B takes, 5 B back, 65 host claim, 185 B takes", 700},
	{"S46 as S44, and that session is suspended", "version 86, K2.5", "none", 90, "", "1 B takes, 5 B back, 6 B suspends, 65 host claim, 400 B goes", 900},
	{"S47 a held comes after another session has had the role and handed it back", "version 86, K13.23", "none", 5, "claim@5 answers 12, claim@9-11.9 lost", "5 host claim, 6 C takes, 7 C back", 700},
	{"S48 as S47, and that session has gone by then", "version 86, K13.23", "none", 90, "claim@5 answers 9.5, claim@9.9-10.5 lost, read@5-9 quick", "5 host claim, 6 C takes, 7 C goes, 8 push", 400},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
