# take.sh <log>: takes the pieces out of the log of mover30-make, makes their trees here without a checkout, and writes the runs and the texts
. "$(dirname "$0")/names.sh"; cd $E; M=$(grep -am1 '^on [0-9a-f]\{40\}' $1 | cut -d' ' -f2); echo $M > main
rm -f piece-*.json touched-*.txt moved-*.txt earlier-*.patch piece-*.patch; sed -n '/^GENERATED-BEGIN made/,/^GENERATED-END made/p' $1 | grep -v '^GENERATED' | base64 -d | xz -d | tar -x -C $E || exit 1
git -C $W cat-file -e $M^{commit} || { echo "main $M is not here: fetch it"; exit 1; }
python3 -I - $W $M <<'P' || exit 1
import glob, json, os, subprocess, sys, tempfile
w, main = sys.argv[1:]; here = os.getcwd()
def git(*a, index, text=None):
    done = subprocess.run(["git", "-C", w, *a], input=text, capture_output=True, text=True, env=dict(os.environ, GIT_INDEX_FILE=index))
    if done.returncode: sys.exit(f"git {a[0]}: {done.stderr[:600]}")
    return done.stdout
index = here + "/take.index"
git("read-tree", main, index=index); git("apply", "--cached", "--whitespace=nowarn", here + "/all.patch", index=index)
blob = {line.split("\t")[1]: line.split()[1] for line in git("ls-files", "-s", "--", "packages/envoy/internal/dispatch/api", index=index).splitlines()}
helpers = dict(line.split() for line in open("helpers.txt")); trees = {}
git("read-tree", main, index=index); git("apply", "--cached", "--whitespace=nowarn", here + "/helpers.patch", index=index)
for path, sha in helpers.items(): assert git("ls-files", "-s", "--", path, index=index).split()[1] == sha, path
for name in sorted(glob.glob("piece-*.json")):
    piece = json.load(open(name)); n = name[6:-5]; git("read-tree", main if n == "1" else trees["1"], index=index)
    if n == "1": git("apply", "--cached", "--whitespace=nowarn", here + "/helpers.patch", index=index)
    mine = [path for path in piece["files"] if n != "1" or path not in helpers]
    git("update-index", "--index-info", index=index, text="".join(f"100644 {blob[path]}\t{path}\n" for path in mine)); trees[n] = git("write-tree", index=index).strip()
    assert trees[n] == piece["tree"], f"piece {n}: {trees[n]}, not {piece['tree']}"; print("piece", n, trees[n], "as on the runner,", piece["moved"], "requests in", piece["moved_files"], "files")
os.remove(index)
P
bash green.sh $(ls piece-*.json | tr -dc '0-9\n') && bash compare.sh && python3 -I texts.py
