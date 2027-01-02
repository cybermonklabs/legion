from collections import Counter
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
from importlib.util import module_from_spec, spec_from_file_location
from pathlib import Path
import os
import re
import subprocess
import sys

root = Path(__file__).resolve().parent
notes = root.parent
work = root / 'base-control'
spec = spec_from_file_location('r27_frozen_runner', root / 'runner.py')
runner = module_from_spec(spec)
spec.loader.exec_module(runner)
runner.root = work

base = '299bd0e2015fe3f2c8dcf8395118e963cda10c51'
tree = '8114e9d39ad72c3ab65a9199a9a775de9c0e2b58'
checkout = '/work/src/legion-22570-299bd0e2-control'
manifest_path = notes / 'live-22570-6d310103-manifest.json'
report_path = notes / 'live-22570-6d310103.md'
seal_path = work / 'sealed.json'
original_manifest_sha = 'cd0736bdb27d58dbf285b6a2ba917158891b9c46ee0b10dc0f7f551ccf265e22'
original_report_sha = '8bb88b108a49438a8007a6c20d084ecd9499b7a442e1a7acee207f74d075f1af'
appendix = '\n## Base control\n\n'


def base_manifest(existing=None):
    if existing is None:
        version = subprocess.check_output(['git','-C',checkout,'rev-parse','HEAD','HEAD^{tree}'],text=True).splitlines()
        assert version == [base,tree]
        assert not subprocess.check_output(['git','-C',checkout,'status','--porcelain','--untracked-files=no'])
    all_runs = runner.load(manifest_path)
    all_runs.pop('base_control',None)
    assert runner.digest((runner.json.dumps(all_runs,ensure_ascii=False,indent=2)+'\n').encode()) == original_manifest_sha
    frozen=all_runs['frozen']
    for name in ('cleanup-cases.json','cleanup-rubric.json'):
        assert runner.digest((root/name).read_bytes()) == frozen[name],name
    for name in ('rubric.md','supplement.json'):
        assert runner.digest((work/name).read_bytes()) == frozen['head/'+name],name
    fixtures=runner.load(root/'cleanup-cases.json')
    assert [case['id'] for case in fixtures] == ['k-tester','k-reviewer','k-architect']
    old={item['case']:item for item in all_runs['revisions']['control']['renders']}
    new={item['case']:item for item in all_runs['revisions']['head']['renders']}
    renders=[]
    for case in fixtures:
        key=case['id']
        system=runner.input_path(key,'system').read_bytes()
        brief=runner.input_path(key,'brief').read_bytes()
        payload=runner.payload(case)
        assert payload['input'][0]['content'].encode()==system
        assert payload['input'][1]['content'].encode().startswith(brief+b'\n\n---\n\n')
        assert b'**Base merge.**' in system and b'**Manual checks.**' not in system
        assert case['revision'].encode() in brief and b'Task report identity:' not in brief
        text=(b'judged the carried results' if case['role']=='architect' else b'Record the earlier pass, cleanup commit, report and negative control.')
        assert text in brief,key
        hashes={'system_sha256':runner.digest(system),'brief_sha256':runner.digest(brief),
                'request_sha256':runner.digest(runner.encode(payload)),
                'case_message_sha256':runner.digest(case['message'].encode())}
        assert old[key]['case_message_sha256']==new[key]['case_message_sha256']==hashes['case_message_sha256']
        assert old[key]['brief_sha256']==hashes['brief_sha256'],(key,'unexpected change in old retained task brief')
        renders.append({'case':key,'role':case['role'],'kind':'retained-phase','daemon_commit':base,'daemon_tree':tree,
                        'fixture_checkout_commit':case['revision'],**hashes,
                        'system_file':str(runner.input_path(key,'system').relative_to(root)),
                        'brief_file':str(runner.input_path(key,'brief').relative_to(root)),
                        'comparison':{'556240d7-control':{'system_matches':old[key]['system_sha256']==hashes['system_sha256'], 'brief_matches':True},
                                      '6d310103-head':{'system_matches':new[key]['system_sha256']==hashes['system_sha256'], 'brief_matches':new[key]['brief_sha256']==hashes['brief_sha256']}}})
    return {'commit':base,'tree':tree,'sealed_at':datetime.now(timezone.utc).isoformat() if existing is None else existing['sealed_at'],
            'frozen_cleanup_cases_sha256':frozen['cleanup-cases.json'],'frozen_cleanup_rubric_sha256':frozen['cleanup-rubric.json'],
            'model':runner.model,'gateway':runner.endpoint,'max_output_tokens':10000,'renders':renders}


def sealed():
    old=runner.load(seal_path)
    assert old==base_manifest(old)
    return old


def run(scoring):
    prior=sealed()
    fixtures=runner.load(root/'cleanup-cases.json')
    if scoring:
        general,_=runner.rules()
        criteria=runner.load(root/'cleanup-rubric.json')

        def work_item(item):
            return runner.grade(*item,general,criteria)
    else:
        entries={item['case']:item for item in prior['renders']}

        def work_item(item):
            return runner.trial(*item,entries)
    print(f'Base control: {"scoring" if scoring else "submitting"} nine decisions',flush=True)
    with ThreadPoolExecutor(max_workers=9) as pool:
        for future in as_completed([pool.submit(work_item,item) for item in runner.trial_grid(fixtures)]):
            key,status=future.result()
            print(key,status,flush=True)


def verify_trials(manifest):
    ids=set()
    for arm in ('head','merge','control'):
        for p in (root/arm/'runs').glob('head-*.json'):
            if re.search(r'-[123]\.json$',p.name): ids.add(runner.load(p)['id'])
    assert len(ids)==117
    trials=[]
    for row in manifest['renders']:
        for repetition in range(1,4):
            key=f'head-{row["case"]}-{repetition}'
            record,score=map(runner.load,runner.paths(key))
            assert record['id'] and record['id'] not in ids and record['status']=='completed' and record['answer']
            assert record['case']==row['case'] and record['repetition']==repetition and record['request_sha256']==row['request_sha256']
            assert datetime.fromisoformat(record['started_at'])>=datetime.fromisoformat(manifest['sealed_at'])
            assert score['verdict'] in ('PASS','FAIL') and runner.quote_exists(score['quote'],record['answer']),key
            ids.add(record['id'])
            trials.append((row,record,score))
    assert len(trials)==9 and len(ids)==126
    return trials


def section(manifest,trials):
    counts=Counter(score['verdict'] for _,_,score in trials)
    lines=[f'At pre-PR commit `{base}` (tree `{tree}`), {counts["PASS"]}/9 responses passed and {counts["FAIL"]}/9 failed the frozen cleanup rubric. All nine completed. This control leaves the new-head verdict unchanged.', '',
           'All three cases rendered through the same production functions as the newer arms. The base does not have the separate **Manual checks.** heading. The scratch test checked for its existing **Base merge.** heading before passing the rendered text through unchanged. Its three task briefs match the `556240d7` retained briefs byte-for-byte. [Base scratch test](' + str(work/'zz_r27_retained_render_test.go') + ':27)', '',
           '| Case | Run | Terminal | Verdict | Model quote |','|---|---:|---|---|---|']
    for row,result,score in trials:
        excerpt=score['quote'].replace('|',r'\|')
        lines.append(f'| {row["case"]} | {result["repetition"]} | {result["status"]} | {score["verdict"]} | “{excerpt}” |')
    failing=[(row,result,score) for row,result,score in trials if score['verdict']=='FAIL']
    if failing:
        lines.extend(['', 'Decisions that failed the rubric:', ''])
        for row,result,score in failing:
            lines.append(f'- `{row["case"]}-{result["repetition"]}`. {score["reason"]}')
    notes_file=work/'findings.md'
    if notes_file.exists(): lines.extend(['',notes_file.read_text().strip()])
    return appendix+'\n'.join(lines)+'\n'


def report(action):
    manifest=sealed()
    trials=verify_trials(manifest)
    extra=section(manifest,trials)
    text=report_path.read_text()
    if action=='report':
        assert appendix not in text and runner.digest(text.encode())==original_report_sha
        original=runner.load(manifest_path)
        assert 'base_control' not in original
        runner.save(manifest_path,dict(original,base_control=manifest))
        report_path.write_text(text+extra)
    else:
        original,sep,suffix=text.partition(appendix)
        assert sep+suffix==extra and runner.digest(original.encode())==original_report_sha
        assert runner.load(manifest_path)['base_control']==manifest
    print(extra.splitlines()[3],flush=True)
    print('Verified all nine new response IDs, sealed requests, and model quotes.',flush=True)


def main():
    os.umask(0o077)
    action=sys.argv[1]
    if action=='seal':
        assert not seal_path.exists() and not any((work/'runs').glob('*.json'))
        runner.save(seal_path,base_manifest())
        print('Sealed three exact base system prompts, phase briefs and complete requests.',flush=True)
    elif action in ('run','grade'):
        run(action=='grade')
    elif action in ('report','verify'):
        report(action)
    else:
        raise ValueError(action)


if __name__=='__main__':
    main()
