set -uo pipefail
ROOT=$(pwd); BASE="$RT_SECOND_ROOT"
echo "TESTED HEAD $(git rev-parse HEAD)"
echo "MERGE BASE TREE $(git -C "$BASE" rev-parse HEAD)"
git diff --quiet HEAD || { echo "DIRTY TREE"; exit 3; }
failures=0
(cd packages/envoy && go run ./cmd/architecture-check ../../.dispatch/architecture); a=$?
echo "ARCHCHECK-EXIT $a"; [ $a -eq 0 ] || failures=$((failures+1))
cat > /work/tmp/reader.py <<'PY'
import os, re, subprocess, sys
root, base, notes_dir = sys.argv[1], sys.argv[2], sys.argv[3]
def notes(d):
    out = {}
    for name in os.listdir(d):
        if not name.endswith(".md"):
            continue
        text = open(os.path.join(d, name)).read()
        m = re.match(r"---\n(.*?)\n---", text, re.S)
        if not m:
            continue
        fm, key = {}, None
        for line in m.group(1).splitlines():
            item = re.match(r"^\s+-\s*(.+)$", line)
            if item and key:
                fm.setdefault(key, []).append(item.group(1).strip().strip("'\""))
                continue
            k, _, v = line.partition(":")
            key, v = k.strip(), v.strip()
            fm[key] = [x.strip() for x in v.strip("[]").split(",") if x.strip()] if v.startswith("[") else (v if v else [])
        out[name[:-3]] = fm
    return out
N = notes(notes_dir)
def owner(path):
    best, length = None, -1
    for note, fm in N.items():
        for p in fm.get("paths", []):
            if (path == p or path.startswith(p + "/")) and len(p) > length:
                best, length = note, len(p)
    return best
def ancestors(note):
    seen = []
    while note and note not in seen:
        seen.append(note)
        note = N.get(note, {}).get("parent") or None
    return seen
def go_dirs(tree):
    out = subprocess.run(["git", "-C", tree, "ls-files", "*.go"], capture_output=True, text=True).stdout.split()
    return {os.path.dirname(f) for f in out}
added_dirs = sorted(go_dirs(root) - go_dirs(base))
print("ADDED PACKAGE DIRS", added_dirs)
bad = []
for d in added_dirs:
    o = owner(d)
    print("  ", d, "->", o)
    if o in (None, "envoy"):
        bad.append(("package", d))
MOD = "github.com/sjawhar/envoy/"
def imports(path):
    try:
        text = open(path).read()
    except FileNotFoundError:
        return set()
    m = re.search(r"^import \((.*?)^\)", text, re.S | re.M)
    block = m.group(1) if m else "\n".join(re.findall(r'^import (".*?")', text, re.M))
    return {s for s in re.findall(r'"([^"]+)"', block) if s.startswith(MOD)}
changed = subprocess.run(["git", "-C", root, "ls-files", "packages/envoy/*.go"], capture_output=True, text=True).stdout.split()
components = {}
for f in changed:
    if f.endswith("_test.go") or "/testdata/" in f:
        continue
    new = imports(os.path.join(root, f)) - imports(os.path.join(base, f))
    gone = imports(os.path.join(base, f)) - imports(os.path.join(root, f))
    if new:
        print("ADDED IMPORTS", f, sorted(i[len(MOD):] for i in new))
        components.setdefault(owner(os.path.dirname(f)), set()).add(os.path.dirname(f))
    if gone:
        print("REMOVED IMPORTS", f, sorted(i[len(MOD):] for i in gone))
for comp, dirs in sorted(components.items(), key=lambda x: str(x[0])):
    allowed = set(N.get(comp, {}).get("depends_on", []))
    missing = []
    for f in changed:
        d = os.path.dirname(f)
        if f.endswith("_test.go") or owner(d) != comp:
            continue
        for imp in imports(os.path.join(root, f)):
            target = owner("packages/envoy/" + imp[len(MOD):])
            if target in (None, "envoy") or target == comp or target in allowed or any(t in allowed for t in ancestors(target)):
                continue
            missing.append((f, imp[len(MOD):], target))
    print("READER", comp, "pass" if not missing else "fail", missing)
    bad += missing
sys.exit(1 if bad else 0)
PY
python3 /work/tmp/reader.py "$ROOT" "$BASE" "$ROOT/.dispatch/architecture"; r=$?
echo "READER-EXIT $r"; [ $r -eq 0 ] || failures=$((failures+1))
echo "=== CONTROL: dispatch-graph deleted from dispatch-refs' depends_on"
sed -i 's/^depends_on: \[\(.*\)dispatch-graph, /depends_on: [\1/' .dispatch/architecture/dispatch-refs.md
grep '^depends_on' .dispatch/architecture/dispatch-refs.md
python3 /work/tmp/reader.py "$ROOT" "$BASE" "$ROOT/.dispatch/architecture" | grep -E '^READER'; c=${PIPESTATUS[0]}
echo "CONTROL EXIT $c"; [ $c -ne 0 ] || { echo "CONTROL DID NOT FAIL"; failures=$((failures+1)); }
git checkout -q -- .dispatch && git diff --quiet HEAD && echo "CONTROL REVERTED"
echo "FAILURES $failures"
[ "$failures" -eq 0 ]
