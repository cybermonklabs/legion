# usage: python3 -I programs.py <clone>: our operations name their programs as the kit's `Policy.Programs` does.
import re, subprocess, sys
root = sys.argv[1]
files = subprocess.run(['git', '-C', root, 'ls-files', 'packages/envoy/dispatchops'], capture_output=True, text=True, check=True).stdout.split()
for name in files:
    if not name.endswith('.go'): continue
    path = f'{root}/{name}'; old = open(path).read()
    new = re.sub(r'Internal:(\s*)calledBy\(([^)]*)\)', r'Programs:\1[]routing.Program{\2}', old)
    new = re.sub(r'Internal:(\s*)routing\.InternalAddress\{Programs: (\[\]routing\.Program\{[^}]*\})\}', r'Programs:\1\2', new)
    new = re.sub(r'func calledBy\(programs \.\.\.routing\.Program\) routing\.InternalAddress \{\n.*?\n\}\n\n', '', new, flags=re.S)
    if new != old: open(path, 'w').write(new); print(name)
