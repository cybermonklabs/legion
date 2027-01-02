"""usage: busy.py <git dir> <tree> <out dir>; the trace holds the busy table, which only the tagged file can work out"""
import subprocess,sys,os
G,C,W=sys.argv[1:]; S='packages/envoy/internal/dispatch/store/'; os.makedirs(W,exist_ok=True)
run=lambda *a: subprocess.run(['git','--git-dir='+G,*a],check=True,capture_output=True).stdout.decode()
def rep(t,a,b):
    assert t.count(a)==1,(t.count(a),a); return t.replace(a,b)
a,b=S+'migration_lock_forms_generator_test.go',S+'migration_lock_forms_test.go'; ta,tb=run('show',f'{C}:{a}'),run('show',f'{C}:{b}')
ta=rep(ta,'several, busy := l.several(standing), l.busyBesideDrops(standing)\n','several, busy := l.several(standing), l.busy\n')
ta=rep(ta,'\ttrace := p.trace(t, sql, standing)\n\tfailures := trace.alone(standing)\n','\ttrace := p.trace(t, sql, standing)\n\ttrace.busy = trace.busyBesideDrops(standing)\n\tfailures := trace.alone(standing)\n')
tb=rep(tb,'name != trace.busyBesideDrops(standing); {','name != trace.busy; {')
tb=rep(tb,'\tidle    []string\n\tdropped map[string]bool\n','\tidle    []string\n\tdropped map[string]bool\n\tbusy    string\n')
open(W+'/a.go','w').write(ta); open(W+'/b.go','w').write(tb); open(W+'/edits.tsv','w').write(f'{a}\t{W}/a.go\n{b}\t{W}/b.go\n')
