import os,re,subprocess,sys
M=sys.argv[1]; U=sys.argv[2]
one=open(M+'/20270103000000_drop_delivery_record.up.sql').read()
seed='''insert into projects (key,name,default_assignee) values ('CTL','Ctl','alice') on conflict do nothing;
insert into issues (key,project_key,number,title,status,created_by,rank) values ('CTL-1','CTL',1,'x','todo','{"kind":"user","id":"alice"}','1');
insert into delivery_pull_requests (repo,number,title,url,author,issue_key,merged_at) values ('acme/ctl',1,'t','u','octocat','CTL-1',now());
'''
# the control keeps the triggers of delivery_pull_requests and their functions
ctl=re.sub(r'^drop trigger \w+ on public\.delivery_pull_requests;\n','',one,flags=re.M)
ctl=re.sub(r'^drop function public\.(delivery_\w+)\(\);\n','',ctl,flags=re.M)
for name,m in (('migration',one),('control',ctl)):
    sql='begin;\n'+seed+m+"\ndelete from issues where key='CTL-1';\nselect 'deleted; rows left '||count(*)||', credited '||count(issue_key) from delivery_pull_requests where repo='acme/ctl';\nrollback;\n"
    r=subprocess.run(['psql',U,'-v','ON_ERROR_STOP=1','-Atq'],input=sql,capture_output=True,text=True)
    print(name,r.returncode,r.stdout.strip()[-200:],r.stderr.strip()[:500])
