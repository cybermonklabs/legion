# counts_cost.py <url of the server> <database>=<folder of its count texts>...: planning and running of the counts, for the
# owner and for a request, least and median of 12 runs, over an issue that 1,000 comments and a message that 1,000 cite
import re,subprocess,statistics as st,sys
from urllib.parse import urlsplit,urlunsplit
BASE=urlsplit(sys.argv[1])
def url(db): return urlunsplit(BASE._replace(path="/"+db))
def psql(db,sql):
    r=subprocess.run(["psql",url(db),"-qAtX","-v","ON_ERROR_STOP=1"],input=sql,capture_output=True,text=True)
    if r.returncode: print("COUNT",db,r.stderr[:600]); sys.exit(1)
    return r.stdout
SEED="""set statement_timeout=0;
insert into comments (id,issue_key,author,body) select md5('lc-c'||n)::uuid,'LC-1','{"kind":"user","id":"c"}','cites' from generate_series(1,1000) n on conflict do nothing;
insert into refs (from_kind,from_id,to_kind,to_id) select 'comment',md5('lc-c'||n)::uuid::text,k,t from generate_series(1,1000) n, (values ('issue','LC-2'),('message',md5('lc-m2')::uuid::text),('ask',md5('lc-a')::uuid::text)) v(k,t) on conflict do nothing;
analyze;"""
TARGET={"issue":"'LC-2'","message":"md5('lc-m2')::uuid::text","ask":"md5('lc-a')::uuid::text"}
APP="set local role dispatch_app;select set_config('dispatch.viewer_sees','LC',true),set_config('dispatch.viewer_open','true',true),set_config('dispatch.viewer_person','a',true) \\g /dev/null\n"
pairs=[p.split("=",1) for p in sys.argv[2:]]
for db,_ in pairs:
    psql(db,"set statement_timeout=0;insert into asks (id,issue_key,author,question) values (md5('lc-a')::uuid,'LC-1','{\"kind\":\"user\",\"id\":\"c\"}','q') on conflict do nothing;"+SEED)
for kind,target in TARGET.items():
    for who in ("owner","request"):
        for db,texts in pairs:
            text=open(f"{texts}/{kind}.sql").read().strip().rstrip(";"); kinds=open(texts+"/kinds").read(); out=open(texts+"/exclusions").read()
            sql="begin;set local statement_timeout=0;"+(APP if who=="request" else "")+f"set local plan_cache_mode=force_custom_plan;prepare w as {text};\n"
            sql+=f"explain (analyze,buffers,timing off,summary) execute w({target},{kinds},null,{out});\n"*13+"rollback;"
            o=psql(db,sql)
            plan=[float(x) for x in re.findall(r"Planning Time: ([\d.]+)",o)][1:]; run=[float(x) for x in re.findall(r"Execution Time: ([\d.]+)",o)][1:]
            root=re.search(r"^  Buffers: shared hit=(\d+)",o.split("Execution Time:")[-2],re.M)
            print(f"COUNT {kind:8} {who:8} {db:12} {len(text):7} bytes; planning least {min(plan):6.1f} median {st.median(plan):6.1f} ms; running least {min(run):6.1f} median {st.median(run):6.1f} ms; buffers {root[1] if root else '?'}")
