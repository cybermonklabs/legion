#!/bin/sh
set -eu

# Use the named Git for both the client and its local upload-pack subprocess.
git=$1
export PATH="${git%/*}:$PATH"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_DEFAULT_HASH=sha1
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
export LC_ALL=C

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cd "$scratch"

"$git" init -q source
"$git" -C source config uploadpack.allowFilter true
"$git" -C source config uploadpack.allowAnySHA1InWant true
for file in edit first second third; do
    printf 'original %s\n' "$file" > "source/$file"
done
"$git" -C source add .
"$git" -C source commit -qm base

"$git" clone -q --filter=blob:none --no-checkout "file://$scratch/source" partial
# A virtual workspace already has the files even though Git has no blobs.
"$git" -C partial read-tree HEAD
cp source/edit source/first source/second source/third partial/
"$git" -C partial update-index --refresh
printf 'edited\n' > partial/edit
"$git" -C partial add edit

count_blobs() {
    "$git" -C partial --no-lazy-fetch cat-file --batch-all-objects --batch-check='%(objecttype)' > objects
    awk '$0 == "blob" { n++ } END { print n+0 }' objects
}

before=$(count_blobs)
if [ "$before" -ne 1 ]; then
    echo "expected only the staged blob before commit, found $before" >&2
    exit 1
fi
: > packets
GIT_TRACE_PACKET="$scratch/packets" "$git" -C partial commit -qm edit
after=$(count_blobs)
fetched=$((after - before))
requested=$(awk '/packet:.*> want / { n++ } END { print n+0 }' packets)
printf '%s: commit requested %s blobs and fetched %s\n' "$git" "$requested" "$fetched"
if [ "$requested" -ne 0 ] || [ "$fetched" -ne 0 ]; then
    exit 1
fi
"$git" -C partial --no-lazy-fetch show HEAD:edit > actual
cmp partial/edit actual
for file in first second third; do
    test "$("$git" -C partial rev-parse "HEAD:$file")" = "$("$git" -C source rev-parse "HEAD:$file")"
done

"$git" clone -q "file://$scratch/source" full
missing=$(printf 'blob never written to an object store\n' | "$git" hash-object --stdin)
for clone in partial full; do
    head=$("$git" -C "$clone" rev-parse HEAD)
    "$git" -C "$clone" update-index --add --cacheinfo "100644,$missing,missing"
    if "$git" -C "$clone" commit -qm missing > commit.log 2>&1; then
        echo "$clone clone committed an unpromised missing blob" >&2
        exit 1
    fi
    if ! grep -F "invalid object 100644 $missing for 'missing'" commit.log; then
        cat commit.log >&2
        exit 1
    fi
    test "$("$git" -C "$clone" rev-parse HEAD)" = "$head"
    printf '%s: %s clone rejected an unpromised missing blob\n' "$git" "$clone"
done
