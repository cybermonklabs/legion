import os,re,subprocess,sys
T,M,H=sys.argv[1:4]; R='mg8/r/'; p='packages/envoy/internal/dispatch/api/tests/checks/source_github_unanswered_test.go'
s=subprocess.run(['git','show',T+':'+p],check=True,capture_output=True,text=True).stdout
for v in ('v1','v2'):
    a=f', "/api/{v}/projects/CORE/spec-sources/legion/arch",\n'; assert s.count(a)==1; s=s.replace(a,',\n')
a='`select (select count(*) from architecture_sources) + (select count(*) from spec_sources)`'; assert s.count(a)==1
s=s.replace(a,'`select count(*) from architecture_sources`'); assert not re.search('spec.sources',s)
os.makedirs(os.path.dirname(R+p),exist_ok=True); open(R+p,'w').write(s)
