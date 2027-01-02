"""usage: solve8.py ; k/*.{sh,py}: both changes, the block text store of main and the old queues of part (7), into k/s/"""
import os,re
K='/legion/scratch/tmp/fd/p7/k/'; os.makedirs(K+'s',exist_ok=True)
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def solve(f,rules,after=()):
    s=open(K+f).read(); left=list(rules)
    def one(m): return left.pop(0)(m[1],m[2])
    s=H.sub(one,s); assert not left,f
    for o,n in after: assert s.count(o)==1,(f,o); s=s.replace(o,n)
    open(K+'s/'+f,'w').write(s)
def sh(a,b):
    text=a[:a.index('    one_source=')]
    o='load-plan --corpus "$corpus" --old-queues $old_queues'; assert b.count(o)==1
    return text+b.replace(o,'load-plan --corpus "$corpus" --text-store "$text_store" --old-queues $old_queues')
solve('card-questions.sh',[sh])
def doc(a,b):
    at=a.index(" A block's text goes to"); tail=a[at:]
    o='    this build\'s database has none."""\n'; assert b.endswith(o)
    return b[:-len('"""\n')]+tail
def args(a,b): return a[:a.index('    loading.add_argument("--one-source-tables"')]+b
solve('card_questions.py',[doc,args])
def reads(a,b): return a[:a.index('ONE_SOURCE_READ')]+b
def launched(a,b):
    a=a.replace('text_store, one_source, accessor','text_store, old_queues, accessor')
    return a[:a.index('        self.assertEqual(one_source')]+b[b.index('        self.assertEqual(old_queues'):]
solve('card_questions_launcher_test.py',[reads,launched])
