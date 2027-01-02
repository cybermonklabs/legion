D='/legion/scratch/tmp/fd/jg/'
s=open(D+'x.README.md').read()
old="That release moves the table's entry to `droppedTables` with the form"
assert s.count(old)==1
open(D+'x.README.md','w').write(s.replace(old,"The release that drops the table moves its entry to `droppedTables` with the form"))
