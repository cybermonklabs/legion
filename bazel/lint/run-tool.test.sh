#!/usr/bin/env bash
set -euo pipefail

runner=$PWD/bazel/lint/run-tool.sh
cli=$1
if [[ $cli != /* ]]; then cli=${TEST_SRCDIR:?}/$cli; fi
scratch=$(mktemp -d "${TEST_TMPDIR:?}/runner.XXXXXXXX")
tree=$scratch/tree
mkdir -p "$scratch/bin" "$tree/module/a/"{b,c,nested/below,ignored} "$tree/docs"
export TEST_TMPDIR=$scratch PATH="$scratch/bin:$PATH"
cat > "$scratch/bin/ryl" <<'TOOL'
#!/usr/bin/env bash
printf '<%s>\n' "$@"
if [[ ${STAGED:-} == 1 ]]; then
  find . -type f | LC_ALL=C sort
fi
TOOL
cp "$scratch/bin/ryl" "$scratch/bin/golangci-lint"
cat > "$scratch/bin/bun" <<'TOOL'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == */node_modules/typescript/lib/tsc.js ]]
shift
if [[ " $* " == *" --showConfig "* ]]; then
  case ${!#} in
    composite.json) printf '%s\n' '{"compilerOptions":{"composite":true},"files":["docs/source.ts"]}' ;;
    solution.json) printf '%s\n' '{"compilerOptions":{},"files":[],"references":[{"path":"./composite.json"}]}' ;;
    empty.json) printf '%s\n' '{"compilerOptions":{},"files":[]}' ;;
    *) exit 42 ;;
  esac
  exit 0
fi
[[ $# == 5 && $1 == '--a flag with a space' && $2 == --tsBuildInfoFile &&
   $3 == "$TEST_TMPDIR/"* && $4 == -p && $5 == composite.json ]]
printf '%s\n' 'checked composite'
TOOL
chmod +x "$scratch/bin/"{ryl,golangci-lint,bun}
cd "$tree"
printf '*.yml quality-class=yaml\n*.md quality-class=markdown\n' > .gitattributes
printf '%s\n' '--a flag with a space' > flags.txt
touch config.json unrelated.txt docs/a.md docs/a.yml module/go.mod composite.json solution.json empty.json module/a/nested/go.mod
for subdir in a a/b a/c a/nested/below; do
  printf 'package fixture\n' > "module/$subdir/main.go"
done
printf '//go:build lintbaseline_never_enabled\n\npackage fixture\n' > module/a/ignored/main.go
git init -q
git add -- .

run() { bash "$runner" --root "$tree" --flags "$tree/flags.txt" "$@"; }
expect2() {
  local rc=0 out
  out=$(run "$@" 2>&1) || rc=$?
  if [[ $rc != 2 || $out != *'could not finish:'* ]]; then
    printf 'expected exit 2, got %s: %s\n' "$rc" "$out" >&2
    exit 1
  fi
}
assert() {
  if [[ $1 != "$2" ]]; then
    printf 'actual:\n%s\nexpected:\n%s\n' "$1" "$2" >&2
    exit 1
  fi
}
expect2 --tool ryl --files-class nonexistent
expect2 --tool ryl --unknown attribute
expect2 --tool unregistered
expect2 --tool ryl --flags "$tree/missing.flags"
assert "$(run --tool ryl --files-class yaml)" $'<--a flag with a space>\n<docs/a.yml>'
assert "$(run --tool golangci-lint --cli "$cli" --module module --package ./a/... --exclude ./a/b/...)" $'<--a flag with a space>\n<./a>\n<./a/c>'
assert "$(STAGED=1 run --tool ryl --files-class markdown --stage --config "$tree/config.json")" $'<--a flag with a space>\n<docs/a.md>\n./config.json\n./docs/a.md'

printf '%s\n' '["docs/a.yml","unrelated.txt"]' > "$scratch/paths.json"
assert "$(run --tool ryl --files-class yaml --tracked "$scratch/paths.json")" $'<--a flag with a space>\n<docs/a.yml>'
printf '%s\n' '["docs/a.yml","docs/missing.yml"]' > "$scratch/paths.json"
status=0
out=$(run --tool ryl --files-class yaml --tracked "$scratch/paths.json" 2>&1) || status=$?
[[ $status == 2 && $out == *'missing declared yaml file: docs/missing.yml'* ]]

assert "$(run --tool tsc --program composite.json)" 'checked composite'
for program in empty.json solution.json; do
  status=0
  out=$(run --tool tsc --program "$program" 2>&1) || status=$?
  [[ $status == 2 && $out == *"zero input files in $program"* ]]
done

expect2 --tool shellcheck --files-class yaml --per-file --results "$scratch/reports"
mkdir -p "$scratch/reports/docs"
printf '%s\n' '{"comments":[]}' 'exit 0' > "$scratch/reports/docs/a.yml"
assert "$(run --tool shellcheck --files-class yaml --per-file --results "$scratch/reports")" '{"comments":[]}'
printf '%s\n' '{"comments":[]}' 'exit 137' > "$scratch/reports/docs/a.yml"
expect2 --tool shellcheck --files-class yaml --per-file --results "$scratch/reports"
