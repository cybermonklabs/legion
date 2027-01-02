import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
def after(F,name,test):
    s=open(P+F).read()
    a=s.index('func '+name+'('); b=s.index('\n}\n',a)+4
    fn=s[a:b]; s=s[:a]+s[b:]
    t=s.index('func '+test+'('); e=s.index('\n}\n',t)+3
    s=s[:e]+'\n'+fn.rstrip()+'\n'+s[e:]
    open(P+F,'w').write(s)
after('find_work_hooks_test.go','paragraphsOfMarkedText','TestAnEditFindsItsQuoteWithNoCopyOfTheText')
after('footnotes_test.go','paragraphInPieces','TestABlocksTextIsNotCopiedForEachPieceOfIt')
ed('find_plain_test.go',('		doc := recorded(t, markdown)\n		return doc\n','		return recorded(t, markdown)\n'))
