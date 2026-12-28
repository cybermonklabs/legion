from pathlib import Path
import sys
root = Path(__file__).parent

def labels(name):
    found = (root / (name + '-file.txt')).read_text().splitlines()
    assert found and len(found) == len(set(found)), f'{name}: no labels or duplicate labels'
    return set(found)

before, after = labels('baseline'), labels(sys.argv[1])
keep = {'//packages/envoy/internal/dispatch/model:model_test', '//packages/envoy/internal/dispatch/api:api_test'}
freed = {'//packages/envoy/internal/dispatch/pmdoc:'+name for name in ('pmdoc_test','pmdoc_bench_test','pmdoc_counted_test','pmdoc_tables_noinline_test','pmdoc_web_fixture_test')}
assert keep <= before and keep <= after, f'model-reader control lost: {keep-after}'
assert freed <= before and not (freed & after), f'pmdoc still reaches model.go: {sorted(freed&after)}'
assert after <= before, f'new paths: {sorted(after-before)}'
print(f'Edited-file graph: {len(before)} -> {len(after)}; {len(before-after)} fewer; both model-reader controls retained')
for label in sorted(before-after): print(label)
