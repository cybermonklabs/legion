D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_scripts_test.go').read()
i=t.index('	{"N8 a claim that cannot be sent'); 
t=t[:i]+'''	{"S7 the claim for new rights has to wait, and another session takes the role", "the reviewer on the lease part, second reading, 1", "held", 90, "claim@100-101 waits 1800", "100 rights, 101 B takes", 600},
	{"S8 a refusal crosses the release of its holder", "the reviewer on the lease part, second reading, 2", "none", 1, "claim@20 answers 24.5", "5 B takes, 10 narrow, 11 host claim, 20 full again, 21 free", 400},
	{"S9 a held comes after another session has had the role", "the reviewer on the lease part, third reading, 2", "none", 1, "claim@20 answers 24.5", "10 narrow, 11 host claim, 20 full again, 21 B takes, 22 free", 400},
	{"S10 a read from before the word by force names another session", "the reviewer on the lease part, third reading, 3", "none", 90, "read@90 answers 97, claim@95-96 waits 60", "1 B takes, 5 host claim, 91 gone, 95.5 host force", 400},
'''+t[i:]
open(D+'late_scripts_test.go','w').write(t)
