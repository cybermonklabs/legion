#!/bin/sh
# Exercise the carry shipped on PATH, not just its presence. The fixture follows the move
# authoring protocol: commit each map, apply it, then commit only the generated tree.
set -eu

fail() {
    printf 'legion-carry-check: FAIL: %s\n' "$*" >&2
    exit 1
}

# A local acceptance run may name its freshly built binary. The image sets no override.
expected=${LEGION_CARRY_CHECK_BINARY:-/opt/legion/bin/legion-carry}
found=$(command -v legion-carry) || fail 'legion-carry is not on PATH'
[ "$found" = "$expected" ] || fail "command -v legion-carry is $found, expected $expected"
printf 'legion-carry-check: command -v legion-carry: %s\n' "$found"

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
trap 'exit 1' HUP INT TERM
export HOME="$scratch/home" TMPDIR="$scratch/tmp" GOCACHE="$scratch/go-build"
export XDG_CACHE_HOME="$HOME/.cache" XDG_CONFIG_HOME="$HOME/.config" GOPATH="$scratch/go"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Carry image check' GIT_AUTHOR_EMAIL='carry-check@example.invalid'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
mkdir -p "$HOME" "$TMPDIR" "$XDG_CACHE_HOME" "$XDG_CONFIG_HOME"
git init -q -b main "$scratch/repo"
cd "$scratch/repo"

cat > shared.md <<'EOF'
# Carry fixture

## Edited
base section

## Untouched
main section
EOF
printf 'base text\n' > old.txt
git add .
git commit -qm base
base=$(git rev-parse HEAD)

split_id=20261208000000-split
split_dir="tools/moves/registry/$split_id"
mkdir -p "$split_dir"
cat > "$split_dir/manifest.json" <<EOF
{
  "id": "$split_id",
  "kind": "file_split",
  "sources": ["shared.md"],
  "destinations": ["entries"],
  "splitter": ["go", "run", "split.go", "shared.md", "entries"],
  "reads": ["shared.md"],
  "writes": ["shared.md", "entries"]
}
EOF
# The splitter stays in the shell fixture so no Go source enters the daemon's module.
cat > "$split_dir/split.go" <<'GO'
package main

import (
    "fmt"
    "io"
    "os"
    "regexp"
    "strings"
)

func main() {
    if len(os.Args) != 3 {
        panic("usage: split.go <shared path> <entry directory>")
    }
    input, err := io.ReadAll(os.Stdin)
    if err != nil {
        panic(err)
    }
    lines := strings.SplitAfter(string(input), "\n")
    var starts []int
    for i, line := range lines {
        if strings.HasPrefix(line, "## ") {
            starts = append(starts, i)
        }
    }
    var skeleton strings.Builder
    next := 0
    seen := map[string]bool{}
    nonSlug := regexp.MustCompile("[^a-z0-9]+")
    for n, start := range starts {
        end := len(lines)
        if n+1 < len(starts) {
            end = starts[n+1]
        }
        skeleton.WriteString(strings.Join(lines[next:start], ""))
        name := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(lines[start]), "-"), "-")
        if name == "" || seen[name] {
            panic("empty or duplicate entry slug")
        }
        seen[name] = true
        path := os.Args[2] + "/" + name
        fmt.Printf("%s\x00%s\x00", path, strings.Join(lines[start:end], ""))
        fmt.Fprintf(&skeleton, "@entry %s\n", path)
        next = end
    }
    skeleton.WriteString(strings.Join(lines[next:], ""))
    fmt.Printf("%s\x00%s\x00", os.Args[1], skeleton.String())
}
GO
git add "$split_dir"
git commit -qm 'record split map'
legion-carry apply "$split_id" || fail 'file_split apply exited non-zero'
[ -f entries/edited ] || fail 'file_split apply did not create entries/edited'
git add .
git commit -qm 'apply split map'

rename_id=20261208000001-rename
rename_dir="tools/moves/registry/$rename_id"
mkdir -p "$rename_dir"
cat > "$rename_dir/manifest.json" <<EOF
{
  "id": "$rename_id",
  "kind": "file_rename",
  "sources": ["old.txt"],
  "destinations": ["renamed.txt"],
  "reads": ["old.txt"],
  "writes": ["old.txt", "renamed.txt"]
}
EOF
git add "$rename_dir"
git commit -qm 'record rename map'
legion-carry apply "$rename_id" || fail 'file_rename apply exited non-zero'
[ -f renamed.txt ] || fail 'file_rename apply did not create renamed.txt'
git add .
git commit -qm 'apply rename map'
main=$(git rev-parse HEAD)

git checkout -qb branch "$base"
cat > shared.md <<'EOF'
# Carry fixture

## Edited
branch section

## Untouched
main section
EOF
printf 'branch text\n' > old.txt
git add .
git commit -qm 'edit both sources on branch'
branch=$(git rev-parse HEAD)

legion-carry main || fail 'legion-carry main exited non-zero'
printf 'legion-carry-check: legion-carry main exited 0\n'
first=$(git rev-parse HEAD^1) || fail 'carry made no first parent'
second=$(git rev-parse HEAD^2) || fail 'carry made no second parent'
[ "$first" = "$branch" ] || fail 'HEAD^1 is not the branch head'
[ "$second" = "$main" ] || fail 'HEAD^2 is not main'
if git rev-parse --verify HEAD^3 > /dev/null 2>&1; then
    fail 'HEAD has a third parent'
fi
printf 'legion-carry-check: merge parents are branch then main, with no third parent\n'

printf '## Edited\nbranch section\n\n' > "$scratch/expected-entry"
cmp -s "$scratch/expected-entry" entries/edited || fail 'branch edit is missing or changed at entries/edited'
printf 'branch text\n' > "$scratch/expected-text"
cmp -s "$scratch/expected-text" renamed.txt || fail 'branch edit is missing or changed at renamed.txt'
[ ! -e old.txt ] && [ ! -L old.txt ] || fail 'old.txt remains after its rename'
printf 'legion-carry-check: branch edits match at entries/edited and renamed.txt; old.txt is absent\n'

# file_split keeps a skeleton at the shared path. It, the unedited entry, and the maps must
# match main exactly; the two edited files above are the only permitted differences.
git diff --exit-code --no-ext-diff main HEAD -- . ':!entries/edited' ':!renamed.txt' ||
    fail 'a path other than the two branch edits differs from main'
[ -z "$(git status --porcelain)" ] || fail 'carry left a dirty worktree or untracked files'
printf 'legion-carry-check: every other path matches main byte for byte, including shared.md skeleton; worktree clean\n'
printf 'legion-carry-check: PASS (file_split and file_rename)\n'
