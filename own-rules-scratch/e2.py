from ed import *
import re
f='carry_block_ids_test.go'
s=open(P+f).read()
# oneToken and single cases
pat=re.compile(r'''(\t+)parsed, err := Parse\((.*)\)
\t+if err != nil \{
\t+t\.Fatal\(err\)
\t+\}
\t+(\w+, \w+, live) := writeLiveDocument\(t, parsed\)
\t+markdown, err := Render\(live\)
\t+if err != nil \{
\t+t\.Fatal\(err\)
\t+\}
''')
def r(m): return f'{m[1]}{m[3]}, markdown := liveMarkdown(t, {m[2]})\n'
s,n=pat.subn(r,s); print('pairs',n)
open(P+f,'w').write(s)
