from pathlib import Path
import json, subprocess, sys

repo='cybermonklabs/legion'
gh='/work/infra9347/bin/ghx'
head,main=sys.argv[1:3]
assert len(head)==len(main)==40

def view():
    data=json.loads(subprocess.check_output([gh,'pr','view','12475','-R',repo,'--json','body,headRefOid,state']))
    assert data['headRefOid']==head and data['state']=='OPEN', (data['headRefOid'],data['state'])
    return data['body']

body=view()
old='The delta to the current head is prose only:'
new='The delta to [`a9f12596d05d`](https://github.com/cybermonklabs/legion/commit/a9f12596d05d69fc46e98fa36b1b0f5379d5efaf) is prose only:'
assert body.count(old)==1
body=body.replace(old,new,1)
section='\n\n## Merge order\n'
assert body.count(section)==1
note=f'\n\nCurrent head [`{head[:12]}`](https://github.com/cybermonklabs/legion/commit/{head}) merged `origin/main` at [`{main[:12]}`](https://github.com/cybermonklabs/legion/commit/{main}) once; the measured replay above remains on `45df7ee44dca`.'
body=body.replace(section,note+section,1)
path=Path(__file__).parent/'model-pr-merged-main.md'
path.write_text(body)
subprocess.run([gh,'pr','edit','12475','-R',repo,'--body-file',str(path)],check=True)
actual=view()
assert note in actual and 'Measured Bazel replay' in actual
print('Verified main merge note and measured replay at head',head)
