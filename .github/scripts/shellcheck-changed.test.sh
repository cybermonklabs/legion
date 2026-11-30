#!/usr/bin/env bash
# Tests of shellcheck-changed.sh, the lint job's ShellCheck error gate, with a stand-in docker: it
# records each container it is asked for and runs that container's loop here, over a stand-in for
# ShellCheck that finds an error in a file holding PLANT-ERROR and is killed (status 137) on one
# holding PLANT-KILL. No case reaches a registry or a daemon.
#
# Run from anywhere: .github/scripts/shellcheck-changed.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=shellcheck-test GIT_AUTHOR_EMAIL=shellcheck-test@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL

# The stand-ins: docker logs its arguments, one container a line, and runs the container's command
# (`-c <loop> sh <files>`, after `--entrypoint sh <image>`) here; nproc answers 2.
bin="$work/bin"
mkdir -p "$bin"
cat > "$bin/docker" << 'STANDIN'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$DOCKER_LOG"
while [ "$#" -gt 0 ] && [ "$1" != --entrypoint ]; do shift; done
shift 3
exec sh "$@"
STANDIN
cat > "$bin/shellcheck" << 'STANDIN'
#!/usr/bin/env bash
file=${!#}
if grep -q PLANT-KILL "$file"; then exit 137; fi
if grep -q PLANT-ERROR "$file"; then
  echo "$file:2:1: error: a planted error [SC1087]"
  exit 1
fi
STANDIN
printf '#!/bin/sh\necho 2\n' > "$bin/nproc"
chmod +x "$bin"/*
export PATH="$bin:$PATH"
export DOCKER_LOG="$work/docker.log"
# 16 GiB available: 4 containers of 4 GiB, and a cap of 15 GiB for a file that runs alone.
printf 'MemTotal: 33554432 kB\nMemAvailable: 16777216 kB\n' > "$work/meminfo"
export MEMINFO="$work/meminfo"

repo="$work/repo"
mkdir -p "$repo/.github/scripts" "$repo/.github/workflows" "$repo/bin"
cd "$repo"
git init -q -b main
printf '*.sh quality-class=shell\n**/bin/* quality-class=shell\n*.txt quality-class=text\n.gitattributes quality-class=config\n*.yaml quality-class=yaml\n' > .gitattributes
printf '#!/bin/sh\necho clean\n' > clean.sh
printf '#!/bin/sh\necho old\n' > old.sh
printf '#!/bin/sh\necho gone\n' > gone.sh
printf 'notes\n' > notes.txt
printf '#!/bin/sh\necho copy\n' > .github/scripts/shellcheck-changed.sh
printf 'name: lint\n' > .github/workflows/ci-job-lint.yaml
git add -A
git commit -qm base
base=$(git rev-parse HEAD)

# run <description>: commits the work tree, runs the gate from base to HEAD, and keeps its output,
# its status and the containers it asked for.
run() {
  git add -A
  git commit -qm "$1"
  : > "$DOCKER_LOG"
  status=0
  out=$(BASE=$base "$script_dir/shellcheck-changed.sh" 2>&1) || status=$?
  printf '%s\n' "$out" | sed 's/^/  | /'
  containers=$(grep -c . "$DOCKER_LOG" || true)
}
reset() {
  git reset -q --hard "$base"
  git clean -qfd
}

printf 'notes 2\n' > notes.txt
run 'a change of no shell file'
check 'no shell file: it reads 0 files' "$(contains "$out" '^ShellCheck reads 0 shell-class files$')"
check 'no shell file: it starts no container' "$(is "$containers" 0)"
check 'no shell file: it exits 0' "$(is "$status" 0)"
reset

printf '#!/bin/sh\nPLANT-ERROR\n' > old.sh
mkdir -p bin
printf '#!/bin/sh\necho new\n' > bin/run
git rm -q gone.sh
run 'an edit, an added file and a deletion'
check 'edit: it reads the edited and the added file, not the deleted one' "$(contains "$out" '^ShellCheck reads 2 shell-class files$')"
check 'edit: it prints the finding in gcc form' "$(contains "$out" '^old.sh:2:1: error: a planted error \[SC1087\]$')"
check 'edit: one container of 4 GiB holds both files' "$(contains "$(cat "$DOCKER_LOG")" '--memory 4g --memory-swap 4g .* sh bin/run old.sh$')"
check 'edit: the container runs the pinned image' "$(contains "$(cat "$DOCKER_LOG")" 'ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5')"
check 'edit: a finding fails the gate' "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check 'edit: a finding is no killed file' "$(is "$(contains "$out" 'ShellCheck exited')" false)"
reset

printf '#!/bin/sh\nPLANT-KILL\n' > old.sh
run 'a file whose ShellCheck is killed'
check 'killed: the error names the file and the status' "$(contains "$out" '^::error file=old.sh::ShellCheck exited 137 on this file$')"
check 'killed: the gate fails' "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
reset

# big.sh is exactly 409,600 bytes, the least that runs alone; edge.sh is one byte fewer.
{
  printf '#!/bin/sh\n'
  head -c 409589 /dev/zero | tr '\0' '#'
  printf '\n'
} > big.sh
head -c 409599 big.sh > edge.sh
run 'a file of 400 KiB beside one a byte smaller'
check 'large: two containers, one each' "$(is "$containers" 2)"
check 'large: the file of 400 KiB runs alone under the available memory less 1 GiB' "$(contains "$(cat "$DOCKER_LOG")" '--memory 15g --memory-swap 15g .* sh big.sh$')"
check 'large: the file a byte smaller runs under 4 GiB' "$(contains "$(cat "$DOCKER_LOG")" '--memory 4g --memory-swap 4g .* sh edge.sh$')"
check 'large: a clean change exits 0' "$(is "$status" 0)"
reset

for i in $(seq -w 1 33); do
  printf '#!/bin/sh\necho %s\n' "$i" > "many-$i.sh"
done
run 'thirty-three added files'
check 'many: they run 32 to a container' "$(is "$containers" 2)"
check 'many: the second container holds the thirty-third file alone' "$(contains "$(cat "$DOCKER_LOG")" ' sh many-33.sh$')"
reset

for edit in .gitattributes .github/scripts/shellcheck-changed.sh .github/workflows/ci-job-lint.yaml; do
  printf '# edited\n' >> "$edit"
  run "an edit of $edit"
  check "sweep: an edit of $edit reads every shell-class file" "$(contains "$out" '^ShellCheck reads 4 shell-class files$')"
  reset
done

printf '*.txt quality-class=text\n.gitattributes quality-class=config\n* quality-class=text\n' > .gitattributes
run 'a census whose shell class is empty'
check 'empty class: it prints UNKNOWN' "$(contains "$out" 'UNKNOWN: the shell class lists no tracked file')"
check 'empty class: it exits 1 and starts no container' "$(is "$status/$containers" 1/0)"
reset

printf 'MemTotal: 1 kB\n' > "$work/meminfo"
printf '#!/bin/sh\necho edited\n' > clean.sh
run 'a meminfo with no MemAvailable line'
check 'no MemAvailable: it names the file and exits 1' "$(is "$(contains "$out" 'holds no MemAvailable line')/$status" true/1)"
summary 'the ShellCheck error gate'
