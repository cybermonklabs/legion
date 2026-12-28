from pathlib import Path
import os, re, subprocess, tempfile

repo=Path.cwd()
directory=Path(__file__).parent
source=repo/'packages/envoy/internal/dispatch/api/node_state_enums_test.go'
text=source.read_text()
case=re.search(r'(?ms)^func TestTheStructuralEdgeKindsNameEveryKindTheStoreAloneStates\(t \*testing.T\) \{.*?^\}',text)
assert case and 'if !slices.Contains(blockwire.GraphEdgeKinds, kind)' in case[0]
imports=re.search(r'(?ms)^import \(.*?^\)',text)
assert imports
# The neighboring OpenAPI inventory case, not this test, uses these two imports.
package='package reachprobe\n\n'+imports[0].replace('\t"encoding/json"\n','').replace('\t"strings"\n','')+'\n\n'+case[0]+'\n'
with tempfile.TemporaryDirectory(dir=directory) as tmp:
    tmp=Path(tmp)
    work=(repo/'go.work').read_text()
    version=re.search(r'^go ([0-9.]+)$',work,re.M)[1]
    (tmp/'go.mod').write_text(f'module github.com/sjawhar/envoy/reachprobe\n\ngo {version}\n')
    work=re.sub(r'^\t(\./\S+)$',lambda m:'\t'+str(repo/m[1]),work,flags=re.M).replace('use (\n','use (\n\t'+str(tmp)+'\n',1)
    (tmp/'go.work').write_text(work)
    sums=repo/'go.work.sum'
    if sums.exists(): (tmp/'go.work.sum').write_bytes(sums.read_bytes())
    (tmp/'structural_test.go').write_text(package)
    print(f'Running the exact structural edge test body from {source.relative_to(repo)} in isolation',flush=True)
    subprocess.run(['go','test','-p','2','-count=1','-v','.'],cwd=tmp,env={**os.environ,'GOWORK':str(tmp/'go.work')},check=True)
