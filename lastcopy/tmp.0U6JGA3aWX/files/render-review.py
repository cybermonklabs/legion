from pathlib import Path
root=Path(__file__).parent
saved=(root/'model-pr-body.md').read_text()
log=Path('/work/infra9347/phase2/jobs/reach-after-20261222t205855z-m8ntl/log.txt').read_text()
def block(name):
    delim=f'==> main-after-{name}.count.txt <=='
    assert log.count(delim)==1
    return log.split(delim,1)[1].split('-- run, cacheable\n',1)[1].split('-- run, external\n',1)[0].splitlines()
cohort=block('e02')
assert len(cohort)==len(set(cohort))==344 and set(cohort)==set(block('r02'))
old=set((root/'baseline-file.txt').read_text().splitlines())
new=set((root/'head-file.txt').read_text().splitlines())
assert len(old)==341 and len(new)==261 and new < old
out=root/'model-pr-review-final.md'
out.write_text(saved+'\n'+(root/'graph-reproduction.md').read_text()+'\n<details>\n<summary>The exact 344-label replay cohort</summary>\n\n<!-- model-reach-cohort-begin -->\n```text\n'+'\n'.join(cohort)+'\n```\n\n</details>\n\n<details>\n<summary>The 80 replay labels that lost their model.go path</summary>\n\n```text\n'+'\n'.join(sorted(old-new))+'\n```\n\n</details>\n')
assert out.stat().st_size < 65_536, out.stat().st_size
print(out, out.stat().st_size)
