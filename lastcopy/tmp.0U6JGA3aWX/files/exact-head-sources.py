from pathlib import Path
import json, subprocess, sys
root=Path(__file__).parent
repo=Path('/work/src/legion')
base='6ac1341446a047250606ddaf6729e42c0ccca2f7'
head=sys.argv[1]
paths=subprocess.check_output(['git','diff','--diff-filter=AM','--name-only',base,head,'--','packages/envoy'],cwd=repo,text=True).splitlines()
patch={}
for source in paths:
    if not source.endswith('.go') or source.endswith('_test.go'): continue
    text=subprocess.check_output(['git','show',f'{head}:{source}'],cwd=repo)
    dest=root/'exact-head-sources'/head/source
    dest.parent.mkdir(parents=True,exist_ok=True)
    dest.write_bytes(text)
    patch[source.removeprefix('packages/envoy/')]=str(dest)
assert {'internal/dispatch/blockwire/blockwire.go','internal/dispatch/model/model.go','internal/dispatch/api/going_catalogue.go','internal/dispatch/api/references.go'} <= patch.keys()
(root/'exact-head-sources.json').write_text(json.dumps(patch))
print('Exact head production overlay:',head,len(patch),'files')
