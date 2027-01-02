"""scripts.py <root> <routecalls.json>: the lines outside Go and outside the browser tests that hold an address of an old route, per file."""
import collections, json, os, re, sys
root, inputs = sys.argv[1:]
routes = sorted({r.split()[1] for r in json.load(open(inputs))["routes"]}, key=len, reverse=True)
HOLE = r"(?:\$\{[^}]*(?:\{[^}]*\}[^}]*)*\}|\$\w+|\$\([^)]*\)|\{\w+\}|%[sd]|\(\[\^/\]\+\)|[\w:.-]+|\"\s*\+[^+]*\+\s*\")"
one = re.compile(r"(?:" + "|".join(re.sub(r"\\\{\w+\\\}", lambda m: HOLE, re.escape(r)) for r in routes) + r")(?![\w/-])")
found = collections.defaultdict(list)
for folder, dirs, names in os.walk(root):
    dirs[:] = [d for d in dirs if d not in ("node_modules", "__recordings__", "__screenshots__")]
    for name in names:
        path = os.path.join(folder, name)
        try: text = open(path, encoding="utf-8").read()
        except (UnicodeDecodeError, OSError): continue
        for at, line in enumerate(text.replace("\\/", "/").split("\n"), 1):
            for m in one.finditer(line): found[os.path.relpath(path, root)].append((at, m[0]))
json.dump(found, sys.stdout)
