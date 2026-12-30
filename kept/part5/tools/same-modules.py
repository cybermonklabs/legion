"""same-modules.py <file> <other file> <prefix>: the modules whose names start with the prefix have the same text in both files."""
import re, sys
def of(path):
    text = open(path).read()
    return {m[1]: m[0] for m in re.finditer(r"(?ms)^module (\w+) \{.*?^\}", text) if m[1].startswith(sys.argv[3])}
a, b = of(sys.argv[1]), of(sys.argv[2])
if not a or a != b:
    sys.exit(f"the modules {sys.argv[3]}* differ: {sorted(n for n in set(a) | set(b) if a.get(n) != b.get(n))}")
print(f"{len(a)} modules {sys.argv[3]}* are the same in both files")
