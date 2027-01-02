import re,subprocess,os,sys
C='/legion/scratch/tmp/impl9/clone'; X='/legion/scratch/tmp/impl9/mx2/'; T=open('/legion/scratch/tmp/impl9/w2mt.out').readline().strip()
S='packages/envoy/internal/dispatch/store/'
pat=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def res(p,fn,after=lambda t:t):
    t=subprocess.run(['git','-C',C,'show',f'{T}:{p}'],capture_output=True,text=True,check=True).stdout
    h=pat.findall(t); out=fn(h); assert len(out)==len(h),(p,len(h)); it=iter(out); t=after(pat.sub(lambda m:next(it),t)); assert '<<<<<<<' not in t
    os.makedirs(os.path.dirname(X+p),exist_ok=True); open(X+p,'w').write(t); print(p,len(h))
def without(t,*words):
    for w in words:
        assert t.count(w)==1,(w,t.count(w)); t=t.replace(w,'')
    return t
def dropline(t,*keys):
    ls=t.split('\n'); n=len(ls); ls=[l for l in ls if not any(k in l for k in keys)]; assert n-len(ls)==len(keys),(keys,n-len(ls)); return '\n'.join(ls)
res('packages/dispatch/e2e/reset.ts',lambda h:[dropline(h[0][1],'session_projects_filled')])
res(S+'content_surface_test.go',lambda h:[without(h[0][1],'"comment_fallback_copies", '),dropline(h[1][1],'"comment_fallback_copies"','"event_write_ids"'),dropline(h[2][1],'"comment_fallback_copies"')])
res(S+'row_security_agreements.go',lambda h:[h[0][1]])
res(S+'row_security_content.go',lambda h:[without(h[0][1],' "comment_fallback_copies",')])
res(S+'row_security_content_test.go',lambda h:[without(h[0][1],'comment_fallback_copies ','event_write_ids ')])
res(S+'row_security_late_parents_test.go',lambda h:[without(h[0][1],'"comment_fallback_copies", ')])
res(S+'row_security_materialize_test.go',lambda h:[h[0][1]+'\t\t"20270102060002_comments_pass_no_keys_to_fallback_copies": RowSecurityFallbackCopiesGoneSQL,\n'])
res(S+'row_security_reply_previews_migrations.go',lambda h:['\tclasses := beforeEventTypes(beforeCommentActs(withTablesDroppedLater(source)), milestoneRecordType)\n'])
res(S+'testdata/lock_form_migrations.txt',lambda h:[h[0][1]+h[0][0]])
def acts(t):
    a='beforeJoinedStage(beforeCommentActs(RowSecurityClasses))'; assert t.count(a)==1; t=t.replace(a,'beforeJoinedStage(beforeCommentActs(withTablesDroppedLater(RowSecurityClasses)))')
    a='\tclasses := contentNewestRegistry()\n\tchanged, err := changedStatements(contentBeforeCommentActs(), classes)\n'; assert t.count(a)==1; return t.replace(a,a.replace('contentNewestRegistry()','withTablesDroppedLater(contentNewestRegistry())'))
res(S+'row_security_comment_acts_migrations.go',lambda h:[],acts)
