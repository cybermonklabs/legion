import json, subprocess
meta = json.loads(subprocess.check_output(['go','list','-json','.'], text=True))
files = meta['GoFiles'] + meta.get('CgoFiles', [])
assert meta['ImportPath'] == 'github.com/sjawhar/envoy/internal/dispatch/api' and len(files) > 50
print(f'go vet -p 2: {len(files)} Go production files from {meta["ImportPath"]}', flush=True)
subprocess.run(['go','vet','-p','2',*files],check=True)
