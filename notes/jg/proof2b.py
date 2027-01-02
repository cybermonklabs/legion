p='/legion/scratch/tmp/fd/out/fill_proof.md'
s=open(p).read()
old="**So the table can go only once the rollback floor is a release without these reads.**"
assert s.count(old)==1
s=s.replace(old,old+" The plan does that: `unused-writes` (#23112) removes the reads, and `final-drops` drops the table with that release as its floor. The test here dropped it earlier than the plan does.")
open(p,'w').write(s)
