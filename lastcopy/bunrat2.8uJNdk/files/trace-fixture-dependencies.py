import collections
import sys
from casecap.bun_timeouts import Tree, tree_objects, git_files

base = sys.argv[1]
objects = tree_objects(base)
read = lambda paths: git_files(base, set(paths) & objects.keys(), objects)
selected = {p for p in objects if p.endswith('/package.json') or p == 'package.json' or p.endswith(('.ts', '.tsx', '.js', '.cjs', '.mjs', '.json'))}
files = read(selected)
tree = Tree(set(objects), read, files)
owner = 'packages/test-fixtures/src/host-tools.ts'
for source in sys.argv[2:]:
    direct = tree.imports({source})[source]
    for first in sorted(direct - {owner}):
        if owner not in tree.closure({first}):
            continue
        queue = collections.deque([(first,)])
        seen = {first}
        while queue:
            path = queue.popleft()
            if path[-1] == owner:
                print(source, '->', ' -> '.join(path), flush=True)
                break
            for node in tree.imports({path[-1]})[path[-1]] - seen:
                seen.add(node)
                queue.append((*path, node))
