from pathlib import Path
import json, re, subprocess

root=Path(__file__).parent
gh='/work/infra9347/bin/ghx'; repo='cybermonklabs/legion'; number='12475'
head='a9f12596d05d69fc46e98fa36b1b0f5379d5efaf'

def view():
    data=json.loads(subprocess.check_output([gh,'pr','view',number,'-R',repo,'--json','body,headRefOid,state']))
    assert data['headRefOid']==head and data['state']=='OPEN', (data['headRefOid'],data['state'])
    return data['body']

body=view()
pattern=r'^\*\*Replay measurement: pending a Job\.\*\* .*$'
assert len(re.findall(pattern,body,re.M))==1
measure=(root/'model-measured-runs.md').read_text().strip()
assert all(x in measure for x in ('6ac1341446a','45df7ee44dca','mergebase-5dtnm','b-zx2jg','414','315','415','UNKNOWN'))
body=re.sub(pattern,lambda _:measure,body,count=1,flags=re.M)
assert '### Prose-only update after the replay head' in body and '1 insertion(+), 11 deletions(-)' in body
where='\n## Reproduce the graph counts'
assert body.count(where)==1
merge_notes=(root/'model-measured-merge-notes.md').read_text()
assert '#6399' not in body
body=body.replace(where,'\n'+merge_notes+where,1)
pending=root/'model-pr-with-measured-results.md'
pending.write_text(body)
subprocess.run([gh,'pr','edit',number,'-R',repo,'--body-file',str(pending)],check=True)
actual=view()
assert measure in actual and merge_notes.strip() in actual and not re.search(pattern,actual,re.M)
print('Verified updated body (no pending line) and unchanged head',head)
