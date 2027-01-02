import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; T=open('/legion/scratch/tmp/fd/j/mt').read().split()[0]; P='packages/envoy/internal/dispatch/store/migrations/'
gone=['embedding_window_states','comment_fallback_copies','doc_conditional_edit_queue']
git=lambda *a: subprocess.run(['git','--git-dir='+G,*a],capture_output=True,text=True,check=True).stdout
def last(fn):
    files=sorted(git('grep','-lE',r'function public\.'+fn+r'\(',T,'--',P).split())
    files=[f.split(':',1)[1] for f in files if f.endswith('.up.sql')]
    for f in reversed(files):
        s=git('show',T+':'+f); m=re.findall(r'create or replace function public\.'+fn+r'\(.*?\n\$\$;\n',s,re.S|re.I)
        if m: return f.split('/')[-1],m[-1]
    raise SystemExit('no '+fn)
def strip(s):
    L=s.split('\n'); out=[]; i=0
    while i<len(L):
        m=re.match(r"if .*'(\w+)' = any\(started\)\) then$",L[i])
        if m and m[1] in gone:
            d=0
            while True:
                w=L[i].strip()
                if re.match(r'if\b.*then$',w): d+=1
                if w=='end if;': d-=1
                i+=1
                if d==0: break
            continue
        m=re.match(r"\s*update public\.(\w+) ",L[i])
        if m and m[1] in gone:
            assert L[i+1].strip().startswith('get diagnostics') and L[i+4].strip()=='end if;',L[i:i+5]
            i+=5; continue
        out.append(L[i]); i+=1
    s='\n'.join(out)
    for g in gone: s=re.sub(r"'"+g+r"', |, '"+g+r"'",'',s)
    return s
if __name__=='__main__':
    res=[]
    for fn in ['artifacts','asks','comments','messages']:
        f,s=last(fn+'_row_security_propagate'); t=strip(s)
        left=[g for g in gone if g in t]
        print(fn,f,len(s.split('\n')),'->',len(t.split('\n')),'left',left); res.append(t)
    open('/legion/scratch/tmp/fd/j/functions.sql','w').write(''.join(res))
    proc=open('/legion/scratch/tmp/fd/j/process.20270102060015_keys_leave_window_states.sql').read()
    for fn,t in zip(['artifacts','asks','comments','messages'],res):
        m=re.search(r'create or replace function public\.'+fn+r'_row_security_propagate\(.*?\n\$\$;\n',proc,re.S); p=strip(m[0])
        print(fn,'same as the branch of small-rows with the same tables cut:',p==t, len(p),len(t))
