D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
a='(a.Holder == nil || lateHolder(a.Holder) != mineKnown)) {\n		if o.overHeld = 0;'; assert t.count(a)==1
t=t.replace(a,'(a.Holder == nil || lateHolder(a.Holder) != mineKnown || a.HolderEpoch > o.overHeld)) {\n		if o.overHeld = 0;'); open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
def r(a,b):
    global s
    assert s.count(a)==1,a; s=s.replace(a,b)
r('{"W7 each hold is put in doubt by an old lease", "both architects, 30 December; version 82, K10", "held", 90, "claim@9-900 anew", "5 remember, 6 old looks, 10 gone, 10 push", 900}','{"W7 each hold is put in doubt by an old lease", "both architects, 30 December; version 82, K10", "held", 1, "claim@9-900 anew", "5 remember, 6 old looks, 10 gone, 10 push", 400}')
r('{"W8 each hold is put in doubt by an old free lease", "both architects, 30 December; version 82, K10", "held", 90, "claim@9-900 anew", "5 free, 5.02 remember, 5.04 host claim, 8 old looks, 10 gone, 10 push", 900}','{"W8 each hold is put in doubt by an old free lease", "both architects, 30 December; version 82, K10", "held", 1, "claim@9-900 anew", "5 free, 5.02 remember, 5.04 host claim, 8 old looks, 10 gone, 10 push", 400}')
a='	{"N8 a claim that cannot be sent'
r(a,'''	{"W11 a release has no answer for a minute, and the host claims", "both architects, 30 December; version 83, K5.5", "held", 20, "release@10-69 lost", "10 host release, 15 B takes, 45 host claim", 160},
	{"W12 as W11, and the other session lets it go", "both architects, 30 December; version 83, K5.5", "held", 20, "release@10-69 lost", "10 host release, 15 B takes, 45 host claim, 45.02 free", 160},
'''+a)
open(D+'late_scripts_test.go','w').write(s)
