import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
def cut(F,start,end):
    s=open(P+F).read(); a=s.index(start); b=s.index(end,a)+len(end); x=s[a:b]; open(P+F,'w').write(s[:a]+s[b:]); return x
def after(F,text,test):
    s=open(P+F).read(); t=s.index('func '+test+'('); e=s.index('\n}\n',t)+3
    open(P+F,'w').write(s[:e]+'\n'+text.strip('\n')+'\n'+s[e:])
F='manifest_test.go'
after(F,cut(F,'func calloutWithoutKindAndTitle(','\n}\n\n'),'TestATypedBlockMissingADefaultedAttributeReadsAsItsDefault')
s=open(P+F).read()
s=s.replace('''// the plain integer back (TestAPlanTaskWritesItsSizeInMarkdownAsWholeMinutes). The round trips
// through JSON and Yjs keep the size. A build
// before the raise writes a size as that release does (TestAStoredPlanTaskSizeIsKeptBeforeTheRaise
// and TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt hold its writes).
''','''// the plain integer back (TestAPlanTaskWritesItsSizeInMarkdownAsWholeMinutes). The round trips
// through JSON and Yjs keep the size. A build before the raise writes a size as that release does
// (TestAStoredPlanTaskSizeIsKeptBeforeTheRaise and
// TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt hold its writes).
''')
open(P+F,'w').write(s)
F='manifest_hooks_test.go'
c=cut(F,'const heldSizeRule = ','\n\n')
after(F,c,'TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt')
ed(F,('func TestAnEditBeforeTheRaiseHoldsASizeThatTheReleaseBeforeWrites(','//nolint:paralleltest // it installs the process-wide manifest of the build before the raise, as TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt does.\nfunc TestAnEditBeforeTheRaiseHoldsASizeThatTheReleaseBeforeWrites('))
F='pointers_hooks_test.go'
c=cut(F,'const (\n	pointerToRequirement','\n)\n\n'); d=cut(F,'func claimServing(','\n}\n\n')
after(F,c+d,'TestABlockPointerAttributeRoundTripsThroughMarkdownAndYjs')
ed(F,('		tree := recorded(t, markdown)\n		return tree\n','		return recorded(t, markdown)\n'))
ed('pointers_test.go',('	tree := recorded(t, lineending.ToLF(markdown))\n	return tree\n','	return recorded(t, lineending.ToLF(markdown))\n'))
