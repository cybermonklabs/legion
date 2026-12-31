D='/legion/scratch/tmp/t9024/plan360/endings/late/'
s=open(D+'late_scripts_test.go').read()
a='	{"N8 a claim that cannot be sent'; assert s.count(a)==1
s=s.replace(a,'''	{"S1 a loss that answered no wish, and then rights that do not reach the role", "version 83, K20.4; the reviewer on the lease part, 1", "held", 90, "read@10-16.9 lost, claim@10-16.9 lost", "10 B takes, 10 push, 11 host force, 17 narrow, 18 free, 3600 full again", 4000},
	{"S2 a loss that ended the wish, and then rights that do not reach the role", "version 83, K20.5", "held", 90, "", "10 B takes, 10 push, 20 narrow, 21 free, 3600 full again", 4000},
	{"S3 an older read names the session after a new word by force", "version 83, K21.8; the reviewer on the lease part, 3", "none", 90, "claim@0-1.5 unheard, read@2-6.9 answers 8", "1 host claim, 2 host release, 6.5 B takes, 7 host force", 200},
	{"S4 a new word under rights that do not reach the role", "the reviewer on the lease part, 9", "held", 90, "", "10 narrow, 12 host claim, 14 host claim", 400},
	{"S5 nobody between two refusals of the other process", "the reviewer on the lease part, 10; version 83, K2", "twin", 1, "claim@0-300 blocked", "5 twin takes, 6 seem free, 6 old looks", 300},
'''+a); open(D+'late_scripts_test.go','w').write(s)
