"""usage: tests.py <commit>; the tests that expected keys in the four tables that leave the key fill; prints rows for edits.tsv"""
import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; D='/legion/scratch/tmp/fd/jg/lv/t/'; C=sys.argv[1]
S='packages/envoy/internal/dispatch/store/'
def show(p): return subprocess.run(['git','--git-dir='+G,'show',C+':'+p],capture_output=True,text=True,check=True).stdout
def put(f,pairs):
    p=S+f; s=show(p)
    for old,new in pairs:
        n=s.count(old); assert n==1,(f,n,old[:90]); s=s.replace(old,new)
    q=D+'n.'+f; open(q,'w').write(s); print(p+'\t'+q)
W='embedding_window_states'
s=show(S+'content_surface_test.go')
line=next(l for l in s.split('\n') if l.startswith('\t\t{"live-conversation-document-parents"'))
new=line.replace('"doc_conditional_edit_queue", ','').replace('"embedding_window_states", ','')
assert len(line)-len(new)==len('"doc_conditional_edit_queue", "embedding_window_states", ')
put('content_surface_test.go',[(line,new+'\n\t\t{"tables-that-left-the-key-fill", []string{"doc_conditional_edit_queue", "embedding_window_states"}, contentSeedOverrides, nil, "No change of a document writes the keys of these rows again: a later release drops both tables.", ""},')])
put('migrations_written_once_test.go',[('"document_block_versions", "embedding_window_states", "embeddings", "events", "search_items", "write_suggestions",','"document_block_versions", "embeddings", "events", "search_items", "write_suggestions",')])
s=show(S+'row_security_lost_copies_test.go')
m=re.search(r'\t"embedding_window_states": \{standing: [^\n]*\n[^\n]*\n',s)
put('row_security_lost_copies_test.go',[(m.group(0),''),
 ('if len(entry.ownMarkers()) != 0 && !entry.EveryProjectReader && ','if len(entry.ownMarkers()) != 0 && entry.Leaving == "" && !entry.EveryProjectReader && ')])
s=show(S+'row_security_below_comment_test.go')
a=s.index('var belowAComment'); b=s.index('\n}\n',a); blk=s[a:b]; nb=re.sub(r'\t"comment_fallback_copies":[^\n]*\n','',blk)
assert nb!=blk
nb=re.sub(r'^(\t"\w+":)( +)\{',lambda g:g.group(1)+g.group(2)[:-1]+'{',nb,flags=re.M)
put('row_security_below_comment_test.go',[(blk,nb)])
s=show(S+'row_security_message_closure_test.go')
m=re.search(r'(\t\t\{"embedding_window_states", "window state",[^\n]*\n\t\t\t`where[^\n]*`, alpha, )widened(, \[\]any\{closureMessage\}\},\n)',s)
put('row_security_message_closure_test.go',[(m.group(0),m.group(1)+'alpha'+m.group(2)),
 ('[]string{"delivery_intents", "events", "message_deliveries", "post_body_history", "request_keys"}','[]string{"delivery_intents", "embedding_window_states", "events", "message_deliveries", "post_body_history", "request_keys"}')])
s=show(S+'key_fill_timing_test.go')
a=s.index('var keyFillOwnRoots'); b=s.index('\n}\n',a); blk=s[a:b]
nb=re.sub(r'\t"embedding_window_states":[^\n]*\n','',blk)
w=max(len(k) for k in re.findall(r'^\t("\w+":)',nb,flags=re.M))
nb=re.sub(r'^\t("\w+":) +',lambda g:'\t'+g.group(1).ljust(w)+' ',nb,flags=re.M)
put('key_fill_timing_test.go',[(blk,nb),('\t\tTestKeyFillsFinishBlocksAndDearestRowsEmbeddingWindowStates,\n',''),
 ("//nolint:paralleltest // it measures wall-clock spans against the server's bound.\nfunc TestKeyFillsFinishBlocksAndDearestRowsEmbeddingWindowStates(t *testing.T) { proveKeyFills(t) }\n\n",'')])
s=show(S+'key_fill_fixtures_test.go')
m=re.search(r'\tcase "embedding_window_states":\n[^\n]*\n',s)
put('key_fill_fixtures_test.go',[(m.group(0),''),
 ('\tcase "issues_never_appended":\n','\tcase "issues":\n\t\tfixture.cleanup = `delete from public.issues_never_appended where project_key is null`\n\tcase "issues_never_appended":\n')])
s=show(S+'row_security_lock_order_test.go')
m=re.search(r'`insert into embedding_window_states \(kind, owner_key, block_state\)\n\t+values \(\'comment_block\', \'comment/\' \|\| \$1::text, \'state\'\)`',s)
put('row_security_lock_order_test.go',[(m.group(0),"`insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id)\n\t\t\t\tvalues ('fixed', 'reviewer', 'comment', $1::uuid)`"),
 ('"broadcasts", "embedding_window_states")','"broadcasts", "kept_delivery_expiries")'),('from embedding_window_states t`','from kept_delivery_expiries t`')])
