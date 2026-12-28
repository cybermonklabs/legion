# links_cost.py <url of the server> <database>...: what 1,000 links cost to write with the stamps of each database, in the
# stamp's trigger and in all, least and median of 5 runs
import subprocess,re,sys,statistics as st
from urllib.parse import urlsplit,urlunsplit
BASE=urlsplit(sys.argv[1])
def url(db): return urlunsplit(BASE._replace(path="/"+db))
SEED="""
begin; set local statement_timeout=0;
insert into projects (key,name,default_assignee,owner,visibility) values ('LC','c','c','c','public'),('LH','h','c','c','private');
insert into issues (key,project_key,number,title,created_by,rank) select 'LC-'||n,'LC',n,'t','{"kind":"user","id":"c"}','a'||n from generate_series(1,1000) n;
insert into artifacts (id,issue_key,project_key,slug,name,kind,created_by) values (md5('lc-doc')::uuid,'LC-1','LC','doc','doc','doc','{"kind":"user","id":"c"}');
insert into comments (id,issue_key,author,body) values (md5('lc-com')::uuid,'LC-1','{"kind":"user","id":"c"}','b');
insert into messages (id,issue_key,author,body) select md5('lc-m'||n)::uuid,'LC-'||n,'{"kind":"user","id":"c"}','b' from generate_series(1,1000) n;
insert into document_blocks (artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at) select md5('lc-doc')::uuid,'b'||n,a.ref_key||'#b'||n,'paragraph','s','e',1,now() from generate_series(1,1000) n, artifacts a where a.id=md5('lc-doc')::uuid;
insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at) select md5('lc-com')::uuid,'b'||n,'comment/'||md5('lc-com')::uuid||'#b'||n,n,'paragraph','s','e',1,now() from generate_series(1,1000) n;
insert into message_blocks (message_id,block_id,node_id,position,type,text_sha256,excerpt,made_at,changed_at) select md5('lc-m1')::uuid,'b'||n,'message/'||md5('lc-m1')::uuid||'#b'||n,n,'paragraph','s','e',now(),now() from generate_series(1,1000) n;
insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event) select 'block',a.ref_key||'#b'||n,'paragraph','project','live','{}',now(),'{"kind":"user","id":"c"}',0 from generate_series(1,1000) n, artifacts a where a.id=md5('lc-doc')::uuid;
commit; analyze;
"""
MSG="md5('lc-m'||n)::uuid::text"
W={
 "document's block links to issues":f"insert into block_refs (artifact_id,block_id,from_node,to_kind,to_id,kind,created_version) select md5('lc-doc')::uuid,'b'||n,a.ref_key||'#b'||n,'issue','LC-'||n,'mentions',1 from generate_series(1,1000) n, artifacts a where a.id=md5('lc-doc')::uuid",
 "document's block links to messages":f"insert into block_refs (artifact_id,block_id,from_node,to_kind,to_id,kind,created_version) select md5('lc-doc')::uuid,'b'||n,a.ref_key||'#b'||n,'message',{MSG},'mentions',1 from generate_series(1,1000) n, artifacts a where a.id=md5('lc-doc')::uuid",
 "document's references to issues":"insert into refs (from_kind,from_id,to_kind,to_id) select 'artifact',md5('lc-doc')::uuid::text,'issue','LC-'||n from generate_series(1,1000) n",
 "comment's block links to issues":"insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind) select md5('lc-com')::uuid,'b'||n,'comment/'||md5('lc-com')::uuid||'#b'||n,'issue','LC-'||n,'mentions' from generate_series(1,1000) n",
 "message's block links to issues":"insert into message_block_refs (message_id,block_id,from_node,to_kind,to_id,kind) select md5('lc-m1')::uuid,'b'||n,'message/'||md5('lc-m1')::uuid||'#b'||n,'issue','LC-'||n,'mentions' from generate_series(1,1000) n",
 "tuples of the document's blocks":"insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted) select 'block',a.ref_key||'#b'||n,'mentions','issue','LC-'||n,now(),'{\"kind\":\"user\",\"id\":\"c\"}',0,true from generate_series(1,1000) n, artifacts a where a.id=md5('lc-doc')::uuid",
}
def psql(db,sql): 
    r=subprocess.run(["psql",url(db),"-qAtX","-v","ON_ERROR_STOP=1"],input=sql,capture_output=True,text=True)
    if r.returncode: print(db,r.stderr[:600]); sys.exit(1)
    return r.stdout
dbs=sys.argv[2:]
for db in dbs:
    if psql(db,"select count(*) from projects where key='LC'").strip()=="0": psql(db,SEED)
for name,w in W.items():
    for db in dbs:
        body="set statement_timeout=0;"+"".join(f"begin; explain (analyze,buffers,costs off,summary) {w}; rollback;\n" for _ in range(6))
        out=psql(db,body)
        stamp=[float(x) for x in re.findall(r"Trigger zz_row_security_stamp: time=([\d.]+)",out)][1:]
        all_=[float(x) for x in re.findall(r"Execution Time: ([\d.]+)",out)][1:]
        print(f"{name:36} {db:24} stamp least {min(stamp):7.1f} median {st.median(stamp):7.1f} ms; statement least {min(all_):7.1f} median {st.median(all_):7.1f} ms")
