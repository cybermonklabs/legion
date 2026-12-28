from pathlib import Path
from casecap.bun_timeouts import Tree, tree_objects, git_files

base = '4533f287f8c8ab8272152fd05fb743c04167ea03'
objects = tree_objects(base)
read = lambda paths: git_files(base, set(paths) & objects.keys(), objects)
paths = dict(objects)
tree = Tree(set(paths), read, read({p for p in paths if p.endswith('/package.json') or p == 'package.json'}))
caller = 'packages/pi-legion/extensions/legion.test.ts'
provider = 'packages/test-fixtures/src/host-tools.ts'
loads = {270: '../../pi-envoy/extensions/envoy', 274: './legion', 4389: '../../pi-envoy/extensions/envoy.ts?profile', 7174: '../src/controller-session'}
text = Path(caller).read_text().splitlines()
for line, spec in loads.items():
    assert 'await import(' in text[line-1], text[line-1]
    assert spec in text[line-1] or (line == 4389 and spec in text[line-2]), spec
    target = tree.resolve(caller, spec.split('?', 1)[0])
    print(f'{line}: {spec} -> {target}', flush=True)
    assert target and target != provider
