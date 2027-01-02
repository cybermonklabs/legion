"""split.py <worktree> <main> count: the moved requests per folder.
split.py <worktree> <main> trees: writes the tree, the files and the count of each piece into piece-<n>.json.

Piece 1 stands on main and brings the helpers. Every other piece stands on piece 1 alone."""
import collections, glob, json, os, re, subprocess, sys, tempfile
work, main, what = sys.argv[1:]
here = os.path.dirname(os.path.abspath(__file__)); api = "packages/envoy/internal/dispatch/api/"
def git(*args, index=None, text=None):
    env = dict(os.environ, **({"GIT_INDEX_FILE": index} if index else {}))
    return subprocess.run(["git", "-C", work, *args], input=text, capture_output=True, text=True, check=True, env=env).stdout
calls = collections.Counter()
for name in sorted(glob.glob(here + "/moved-[1-5].txt")):
    for line in open(name):
        if line.startswith("moved "): calls["packages/envoy/" + line.split()[1].rsplit(":", 1)[0]] += 1
folder = lambda path: os.path.dirname(path).removeprefix(api)
if what == "count":
    table = collections.defaultdict(lambda: [0, 0])
    for path, n in calls.items(): table[folder(path)][0] += 1; table[folder(path)][1] += n
    for name, (files, n) in sorted(table.items(), key=lambda item: -item[1][1]): print(name, files, "files", n, "requests")
    print("all", sum(row[0] for row in table.values()), "files", sum(row[1] for row in table.values()), "requests")
    sys.exit()
cut = {int(line.split()[0]): line.split()[1:] for line in open(here + "/cut.txt") if line.strip()}
helpers = dict(line.split() for line in open(here + "/helpers.txt"))  # path -> the blob with the new helpers alone
changed = {path for path in git("diff", "--name-only", main).splitlines()}
assert changed == set(calls) | set(helpers), sorted(changed ^ (set(calls) | set(helpers)))[:5]
blob = dict(zip(sorted(calls), git("hash-object", "-w", "--stdin-paths", text="".join(path + "\n" for path in sorted(calls))).split()))
files = {n: sorted(path for path in calls if folder(path) in folders) for n, folders in cut.items()}
owner = collections.Counter(path for paths in files.values() for path in paths)
assert set(owner) == set(calls) and set(owner.values()) == {1}, [path for path in calls if owner[path] != 1][:5]
def tree(base, blobs):
    index = tempfile.mktemp(dir=here); git("read-tree", base, index=index)
    git("update-index", "--index-info", index=index, text="".join(f"100644 {sha}\t{path}\n" for path, sha in blobs.items()))
    made = git("write-tree", index=index).strip(); os.remove(index); return made
first = tree(main, {**helpers, **{path: blob[path] for path in files[1]}})
assert not set(files[1]) & set(helpers), "a helper file holds a moved request of piece 1"
for n, paths in files.items():
    made = first if n == 1 else tree(first, {path: blob[path] for path in paths})
    folders = [name for name in cut[n] if any(folder(path) == name for path in paths)]
    json.dump(dict(main=main, tree=made, before=git("rev-parse", main + "^{tree}").strip() if n == 1 else first, files=paths + (sorted(helpers) if n == 1 else []),
                   moved=sum(calls[path] for path in paths), moved_files=len(paths), folders=folders), open(f"{here}/piece-{n}.json", "w"), indent=1)
    print(n, made, len(paths), "files", sum(calls[path] for path in paths), "requests", *folders)
