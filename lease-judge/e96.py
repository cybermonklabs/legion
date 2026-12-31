D='/legion/scratch/tmp/t9024/plan360/endings/late/'
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S18 a refusal names the other process after a look has named another session", "version 84, K13.20", "none", 2, "claim@5 lost, claim@9-11 answers 14", "1 twin takes, 5 host claim, 11 C takes", 300},
	{"S19 the host claims beside a hold that is over, and has to wait", "version 84, K21.9, second play", "held", 90, "claim@102-103 waits 1800", "100 B takes, 101 free, 102 host claim", 2400},
	{"S20 the look before a claim by force finds nobody, and the claim has to wait", "version 84, K21.9, third play", "held", 90, "claim@102-103 waits 1800", "100 B takes, 101 free, 102 host force", 2400},
	{"S21 a soft claim is refused, and the look for the claim by force could not be sent", "version 84, K13.22", "none", 90, "claim@5 answers 8, read@6 unsent", "0 B takes, 5 host claim, 6 host force, 8.5 free", 300},
	{"S22 the host claims by force beside a hold that is over", "version 84, K21.9, first play", "held", 90, "", "100 B takes, 101 free, 102 host force", 300},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
