#!/usr/bin/env bash
# Harness for .github/scripts/shellcheck-changed.sh in a scratch git repository holding a copy of
# the script, the image pin it reads and a few shell files. A stand-in docker runs the container's
# command on this machine as a container would see it (stdin only with -i, the checkout only where
# it is mounted at the working directory), logs each call, and keeps the file list it was handed;
# a stand-in for ShellCheck logs each file it reads, reports an error in a file holding the word
# PLANTED, and exits 2 on one holding CRASH. Cases: a changed shell file with a planted error fails,
# naming it; an unchanged one with an error is not read; a change with no shell file, that deletes
# one, or that adds a submodule at a shell-class path starts no container; a .gitattributes change,
# at the root or in a directory, reads the files it brings into the class and the files the change
# edits, each once, and no other; one that brings none in starts no container; a change to the pin
# or to the script reads every file of the class, the largest first; ShellCheck exiting otherwise
# fails, naming the file; no BASE, a BASE that names no commit, an empty shell class and an
# unreadable pin each exit 2 and start no container. Every run that reads files starts one
# container, and ShellCheck reads each file it was handed once.
#
# Run from anywhere: bash .github/scripts/shellcheck-changed.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo=$work/repo
pin=tools/quality/internal/tools/shellcheck.go
mkdir -p "$repo/.github/scripts" "$repo/${pin%/*}" "$repo/sub" "$work/bin"
cp "$script_dir/shellcheck-changed.sh" "$repo/.github/scripts/"

# The stand-in docker: `docker run <option>... --entrypoint <program> <image> <argument>...`.
cat > "$work/bin/docker" << 'EOF'
#!/usr/bin/env bash
echo "$*" >> "$DOCKERS"
[ "${1:-}" = run ] || { echo "stand-in docker: only run, not '${1:-}'" >&2; exit 2; }
shift
entrypoint= stdin=false mount= workdir=
while [ "$#" -gt 0 ]; do
  case $1 in
    --rm) shift ;;
    -i) stdin=true; shift ;;
    --memory | --memory-swap) shift 2 ;;
    --mount) mount=$2; shift 2 ;;
    -w) workdir=$2; shift 2 ;;
    --entrypoint) entrypoint=$2; shift 2 ;;
    ghcr.io/*) shift; break ;;
    *) echo "stand-in docker: no option $1 here" >&2; exit 2 ;;
  esac
done
[ -n "$workdir" ] && [ "$mount" = "type=bind,src=$PWD,dst=$workdir" ] || { echo "stand-in docker: $PWD is not mounted at the working directory '$workdir' ($mount)" >&2; exit 125; }
if [ "$stdin" = true ]; then
  tee "$HANDED" | "$entrypoint" "$@"
else
  : > "$HANDED"
  "$entrypoint" "$@" < /dev/null
fi
EOF
# The stand-in for ShellCheck, its last argument the file.
cat > "$work/bin/shellcheck" << 'EOF'
#!/usr/bin/env bash
f=${!#}
echo "$f" >> "$CHECKED"
[ -r "$f" ] || { echo "stand-in shellcheck: cannot read $f" >&2; exit 2; }
if grep -q CRASH -- "$f"; then exit 2; fi
if grep -q PLANTED -- "$f"; then echo "$f:1:1: error: planted finding [SC1000]"; exit 1; fi
EOF
chmod +x "$work/bin/docker" "$work/bin/shellcheck"

g() { git -C "$repo" "$@"; }
commit() { g add -A && g -c user.name=T -c user.email=t@example.invalid commit -q -m "$1"; }

printf '*.sh quality-class=shell\n' > "$repo/.gitattributes"
printf 'package tools\n\nconst ShellCheckImage = "ghcr.io/cybermonklabs/legion/ci@sha256:%064d"\n' 0 > "$repo/$pin"
echo 'echo clean' > "$repo/clean.sh"
echo 'echo PLANTED' > "$repo/old-error.sh"
echo 'PLANTED, but no shell file' > "$repo/notes.txt"
echo 'echo PLANTED' > "$repo/sub/tool.bash"
echo 'echo extra' > "$repo/extra.ksh"
printf 'echo %020000d\n' 0 > "$repo/big.sh"
g init -q
commit base
base=$(g rev-parse HEAD)
# fresh: HEAD at base, for the case's edits and its commit.
fresh() { g checkout -q --detach "$base"; }

# run [<env assignment>...]: runs the script on HEAD with BASE=base, or with what is given, and
# reads what the stand-ins kept: the files the container was handed, in order (handed), the files
# ShellCheck read, sorted (checked), and the containers started.
run() {
  rm -f "$work/handed" "$work/dockers" "$work/checked"
  status=0
  out=$(cd "$repo" && env PATH="$work/bin:$PATH" HANDED="$work/handed" DOCKERS="$work/dockers" CHECKED="$work/checked" \
    BASE="$base" "$@" .github/scripts/shellcheck-changed.sh < /dev/null 2>&1) || status=$?
  if [ -e "$work/handed" ]; then handed=$(tr '\0' ' ' < "$work/handed"); else handed="no container"; fi
  checked=$(if [ -e "$work/checked" ]; then sort "$work/checked"; fi)
  containers=$(if [ -e "$work/dockers" ]; then wc -l < "$work/dockers"; else echo 0; fi)
}
# one_container: one container started, and ShellCheck read each file it was handed, once.
one_container() {
  [ "$containers" = 1 ] && [ "$checked" = "$(tr ' ' '\n' <<< "$handed" | sed '/^$/d' | sort)" ] && echo true || echo false
}
# no_container: no container started, and ShellCheck read nothing.
no_container() { [ "$containers" = 0 ] && [ -z "$checked" ] && echo true || echo false; }

echo "a changed shell file with a planted error"
fresh
echo 'echo PLANTED' > "$repo/new.sh"
commit "add new.sh"
run
check "it fails" "$(is "$status" 123)"
check "it names the file and the finding" "$(contains "$out" 'new.sh:1:1: error: planted finding')"
check "the container reads that file alone" "$(is "$handed" "new.sh ")"
check "one container reads it" "$(one_container)"

echo "an unchanged shell file's error"
fresh
echo 'echo clean, edited' > "$repo/clean.sh"
commit "edit clean.sh"
run
check "it passes" "$(is "$status" 0)"
check "the container reads the edited file alone" "$(is "$handed" "clean.sh ")"
check "one container reads it" "$(one_container)"
check "it counts the file" "$(contains "$out" 'ShellCheck reads 1 shell-class files')"

echo "a change with no shell file"
fresh
echo 'edited' >> "$repo/notes.txt"
commit "edit notes.txt"
run
check "it passes" "$(is "$status" 0)"
check "it starts no container" "$(no_container)"
check "it counts no file" "$(contains "$out" 'ShellCheck reads 0 shell-class files')"

echo "a change that deletes a shell file"
fresh
rm "$repo/clean.sh"
commit "delete clean.sh"
run
check "it passes" "$(is "$status" 0)"
check "it starts no container" "$(no_container)"

echo "a root .gitattributes change that brings a file into the class"
fresh
printf '*.bash quality-class=shell\n' >> "$repo/.gitattributes"
commit "class *.bash as shell"
run
check "it fails" "$(is "$status" 123)"
check "it names the file the change brought in" "$(contains "$out" 'sub/tool.bash:1:1: error: planted finding')"
check "the container reads that file alone, not the class's unchanged files" "$(is "$handed" "sub/tool.bash ")"
check "one container reads it" "$(one_container)"

echo "a .gitattributes change in a directory that brings a file into the class"
fresh
printf '*.bash quality-class=shell\n' > "$repo/sub/.gitattributes"
commit "class sub/*.bash as shell"
run
check "it fails" "$(is "$status" 123)"
check "it names the file the change brought in" "$(contains "$out" 'sub/tool.bash:1:1: error: planted finding')"
check "the container reads that file alone" "$(is "$handed" "sub/tool.bash ")"

echo "a .gitattributes change that brings in a file the change also edits"
fresh
printf '*.bash quality-class=shell\n' >> "$repo/.gitattributes"
echo 'echo PLANTED, edited' > "$repo/sub/tool.bash"
commit "class *.bash as shell, and edit sub/tool.bash"
run
check "it fails" "$(is "$status" 123)"
check "the container reads that file once" "$(is "$handed" "sub/tool.bash ")"
check "ShellCheck reads it once" "$(one_container)"

echo "a .gitattributes change that brings a clean file in, beside an edit of another shell file"
fresh
printf '*.ksh quality-class=shell\n' >> "$repo/.gitattributes"
echo 'echo PLANTED' > "$repo/clean.sh"
commit "class *.ksh as shell, and plant an error in clean.sh"
run
check "it fails" "$(is "$status" 123)"
check "it names the edited file" "$(contains "$out" 'clean.sh:1:1: error: planted finding')"
check "the container reads both files, the largest first" "$(is "$handed" "clean.sh extra.ksh ")"
check "one container reads them" "$(one_container)"

echo "a .gitattributes change that brings no file into the class"
fresh
printf '# a note\n' >> "$repo/.gitattributes"
commit "note in .gitattributes"
run
check "it passes" "$(is "$status" 0)"
check "it starts no container" "$(no_container)"

echo "a change to the pin"
fresh
printf '// edited\n' >> "$repo/$pin"
commit "edit the pin"
run
check "it fails on the unchanged file's error" "$(is "$status" 123)"
check "it names that file" "$(contains "$out" 'old-error.sh:1:1: error: planted finding')"
check "the container reads every file of the class, the largest first" \
  "$(is "$handed" "big.sh .github/scripts/shellcheck-changed.sh old-error.sh clean.sh ")"
check "one container reads them" "$(one_container)"

echo "a change to the script"
fresh
printf '# edited\n' >> "$repo/.github/scripts/shellcheck-changed.sh"
commit "edit the script"
run
check "it fails on the unchanged file's error" "$(is "$status" 123)"
check "the container reads every file of the class, the largest first" \
  "$(is "$handed" "big.sh .github/scripts/shellcheck-changed.sh old-error.sh clean.sh ")"

echo "a submodule of the class"
fresh
mkdir "$repo/vendored.sh"
g update-index --add --cacheinfo 160000,"$base",vendored.sh
commit "a submodule at vendored.sh"
run
check "it passes" "$(is "$status" 0)"
check "it starts no container" "$(no_container)"
check "it counts no file" "$(contains "$out" 'ShellCheck reads 0 shell-class files')"

echo "ShellCheck exiting otherwise"
fresh
echo 'echo CRASH' > "$repo/crash.sh"
commit "add crash.sh"
run
check "it fails" "$(is "$status" 123)"
check "it names the file and the exit" "$(contains "$out" '::error file=crash.sh::ShellCheck exited 2 on this file')"

echo "no BASE"
fresh
run BASE=
check "it exits 2" "$(is "$status" 2)"
check "it starts no container" "$(no_container)"
check "it names with-legion-base.sh" "$(contains "$out" 'run it through .github/scripts/with-legion-base.sh')"

echo "a BASE that names no commit"
fresh
run BASE=0123456789abcdef0123456789abcdef01234567
check "it exits 2" "$(is "$status" 2)"
check "it starts no container" "$(no_container)"
check "it names the base" "$(contains "$out" 'BASE (0123456789abcdef0123456789abcdef01234567) names no commit')"

echo "an empty shell class"
fresh
printf '*.none quality-class=shell\n' > "$repo/.gitattributes"
commit "class nothing as shell"
run
check "it exits 2" "$(is "$status" 2)"
check "it starts no container" "$(no_container)"
check "it says it would read nothing" "$(contains "$out" 'UNKNOWN: the shell class lists no tracked file')"

echo "a pin the script cannot read"
fresh
printf 'package tools\n\nconst ShellCheckImage = "koalaman/shellcheck:latest"\n' > "$repo/$pin"
commit "an image by tag"
run
check "it exits 2" "$(is "$status" 2)"
check "it starts no container" "$(no_container)"
check "it names the pin and what it found" "$(contains "$out" "found 'koalaman/shellcheck:latest'")"

summary "shellcheck-changed.sh reads the shell files a change adds, edits or brings into the class, or every one when the check changes"
