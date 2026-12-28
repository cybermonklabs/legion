from pathlib import Path
import os
import re
import subprocess
from textwrap import dedent

root=Path(__file__).parent
repo='/work/src/legion'
main='7a2ab6a57357e8ab3cd229889a93718950ebc7fd'
arms=[
    ('model-mergebase', '45df7ee44dcac84ed95cdea7641fe92711d70247', '6ac1341446a047250606ddaf6729e42c0ccca2f7'),
    ('model-mergebase-c', '5c72f869aafd6c2a035118f2d5a090e1b33788a4', '410f53415b4891da5bf2889eb1c5c0f8f35a3017'),
]
source=Path('/work/infra9347/phase2/job-measure-model.yaml').read_text().split('\n---\n',1)[0]
model='packages/envoy/internal/dispatch/model/model.go'
docs=[]
for label,head,pin in arms:
    base=subprocess.check_output(['git','merge-base',main,head],cwd=repo,text=True).strip()
    assert base==pin,(label,base,pin)
    subprocess.run(['git','cat-file','-e',f'{base}:{model}'],cwd=repo,check=True)
    replacements={main:base,'reach-model-20261223t020142z-a-':f'reach-model-20261223t020142z-{label.removeprefix("model-")}-','model-a':label}
    new=source
    for old,value in replacements.items():
        assert source.count(old)==(2 if old=='model-a' else 1),old
        new=new.replace(old,value)
    restore=new
    for old,value in replacements.items(): restore=restore.replace(value,old)
    assert restore==source
    assert 'reach-model-20261223t020142z-38f4b2d4' in new
    script=dedent(re.search(r'(?s)^          args:\n            - \|\n(.*?)^          resources:',new,re.M)[1])
    subprocess.run(['bash','-n'],input=script,text=True,check=True)
    command_env={**os.environ,'COMMITS':f'{label}={base}','EDIT_LIST':''}
    failed=subprocess.run(['bash'],input=script,env=command_env,text=True,capture_output=True)
    assert failed.returncode==2 and failed.stderr.strip()==f'Invalid edit list for {label}', failed
    guard,separator,_=script.partition('export SCRATCH=')
    assert separator
    passed=subprocess.run(['bash'],input=guard+'\nprintf "validated\\n"\n',env={**command_env,'EDIT_LIST':model+'\n'},text=True,capture_output=True)
    assert passed.returncode==0 and passed.stdout=='validated\n',passed
    docs.append(new)
    print(f'{label}: {base}; bash -n passes; omission refused before checkout (exit 2); intact edit accepted by guard')
path=root/'job-model-exact-mergebase.yaml'
path.write_text('\n---\n'.join(docs)+'\n')
print(path)
