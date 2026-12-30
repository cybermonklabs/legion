import json, subprocess, sys, pathlib
q = pathlib.Path(sys.argv[1]); run = sys.argv[2]; launch = json.load(open(q / sys.argv[3]))
F = pathlib.Path('/legion/scratch/tmp/tester/cfinal') / f'run-{run}'
jobs = json.loads(subprocess.run(['gh','run','view',run,'-R','cybermonklabs/legion','--json','jobs'],capture_output=True,text=True,check=True).stdout)['jobs']
state = {j['name']: (j['status'], j['conclusion']) for j in jobs}
for r in launch['rows']:
    n = r['label']; st = state.get(n, ('?', ''))
    if st[0] != 'completed': print(f"{r['row']:>3} {n}: {st[0]}"); continue
    d = F / f'tester-{n}'
    if not list(d.rglob('report.json')):
        d.mkdir(parents=True, exist_ok=True)
        subprocess.run(['gh','run','download',run,'-R','cybermonklabs/legion','-n',f'tester-{n}','-D',str(d)],capture_output=True)
    for rep in sorted(d.rglob('report.json')):
        for res in json.load(open(rep))['results']:
            why = str(res.get('reason') or '').replace('\n', ' ')
            v = res['verdict']
            hit = any(e in why for e in r['expected'])
            tag = 'AS WRITTEN' if v == 'fail' and hit else ('GREEN' if v == 'pass' else 'OTHER')
            print(f"{r['row']:>3} {n} [{rep.parent.name}] {v} {tag}" + ('' if tag == 'AS WRITTEN' else f": {why[:330]}"))
