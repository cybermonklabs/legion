#!/usr/bin/env bash
# Tests for `check-ts-filters.sh`: every file a gate's tsc program compiles must be selected by
# that gate's filter in the filters the changes job computed (CI_FILTERS_FILE), the files outside
# the repository and under node_modules dropped and a relative path resolved against the
# repository root, with a program that cannot be listed, a pair naming a filter the changes job
# does not have, a pair naming a path the repository does not hold, a `!` pattern of a covered
# filter read under the step's quantifier - refused when it excludes a file of the program, passed
# over when it excludes files outside it - and a refusal of the engine's, written to the log as the
# workflow command the engine writes for it, and a filters file that is absent, or that the
# changes job wrote to fail open, which ends the run saying which.
# The same holds for every module a bundle loads, with a bundle refused by its entry when it does
# not build, leaves no metafile, or leaves one naming no module of the repository, each refusal
# showing the scratch directory as <scratch>; and a listed block holds exactly the files its
# sources give, the union where it names two of them, a tsc program and a bundle, as the browser
# suite's block of the real ci_ts_programs.py does. The listing the changes job writes those
# blocks from (ci_ts_listing.listed_files) is run here too, over the same stand-ins.
#
# Each case builds a miniature repository under a temporary directory - a ci.yaml whose changes
# job hands its paths-filter step the computed filters, a computed filters file defining two
# filters through an anchor (filters.yaml beside the fixture, which CI_FILTERS_FILE names), a
# package and a library it compiles, and a gate file pairing them through PROGRAMS - and symlinks
# the real script, the listing it shares with the changes job (ci_ts_listing.py), the gate reader
# (ci_filter_sources.py), the engine it borrows the quantifier and block reader from
# (ci_filter_coverage.py), its script readings (audited_scripts.py), path model (workflow_paths.py)
# and Go build-tag module (go_build_tags.py) into it,
# so the code under test is the code CI runs. The programs are listed by a stand-in bunx on the
# fixture's PATH, which prints the list the fixture wrote for the project, and the bundles built by
# a stand-in bun beside it, which writes the metafile of the list the fixture wrote beside the
# entry: a case's input is then the file list itself, and the harness needs no Bun, no
# node_modules and no tsc. It needs a python3 with PyYAML.
#
# Run from anywhere: .github/scripts/check-ts-filters.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The interpreter python3 names, asked once in this harness's own environment. Each fixture's bin
# directory, first on the PATH a case runs the script under, holds a link to it as python3, so the
# script's `python3` is this interpreter and the bunx and bun its Python runs are the stand-ins
# beside that link. The first python3 on the caller's PATH can be a version manager's shim that
# starts the interpreter with a PATH of its own: mise 2026.10.11's python3 shim, in a
# mise-activated environment, put that environment's PATH in front of the entries the caller had
# put first, so the script's Python ran that environment's bunx and not the stand-in.
# disk_watch.test.sh links its interpreter the same way.
if ! python=$(python3 -I -c 'import sys; print(sys.executable)'); then
  echo "could not resolve the python3 interpreter" >&2
  exit 1
fi
if [[ "$python" != /* || ! -x "$python" ]]; then
  echo "python3 did not report an absolute executable path: $python" >&2
  exit 1
fi

# fixture <name>: a tree that passes. The app job is gated on the filter app, which names its own
# package and, through the shared anchor, the library it compiles; pkg/app/listed is what the
# stand-in bunx answers for that project, and it holds a file of each kind the script must drop
# or keep. Its computed filters are <root>.filters.yaml. Echoes the fixture root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/bin" "$root/pkg/app/src" "$root/pkg/lib" \
    "$root/other" "$root/.github/ci-gates"
  for linked in check-ts-filters.sh ci_ts_listing.py ci_filter_sources.py ci_filter_coverage.py audited_scripts.py workflow_paths.py go_build_tags.py; do
    ln -s "$script_dir/$linked" "$root/.github/scripts/$linked"
  done
  ln -s "$python" "$root/bin/python3"
  echo '{}' > "$root/pkg/app/tsconfig.json"
  printf 'export const app = 1;\n' > "$root/pkg/app/src/main.ts"
  printf 'export const lib = 1;\n' > "$root/pkg/lib/lib.ts"
  printf 'export const other = 1;\n' > "$root/other/thing.ts"
  # A file of the package, a file of the library, a path tsc printed relative to the repository
  # root, a file under node_modules and a file outside the repository: the last two are no part
  # of what a filter must select, and the three before them are.
  cat > "$root/pkg/app/listed" <<'LIST'
pkg/app/src/main.ts
pkg/lib/lib.ts
./pkg/app/src/generated.ts
node_modules/typescript/lib/lib.es5.d.ts
/usr/lib/node_modules/typescript/lib/lib.dom.d.ts
LIST
  cat > "$root/bin/bunx" <<'SH'
#!/usr/bin/env bash
# A stand-in bunx for the fixtures: `bunx --no-install tsc -p <project> --noEmit --listFilesOnly`
# prints the lines of <project>/listed, each made absolute against the fixture root unless it
# already starts with / or ./, as tsc prints absolute paths and the script must read either. With a
# <project>/fails file it prints that file and exits 2, as tsc does on a project it cannot read. It
# refuses any other argv, a listing without --no-install among them.
set -euo pipefail
if [ "$1" != --no-install ] || [ "$2" != tsc ] || [ "$3" != -p ]; then
  echo "stand-in bunx: unexpected argv: $*" >&2
  exit 64
fi
project=$4
if [ -f "$project/fails" ]; then
  cat "$project/fails" >&2
  exit 2
fi
while IFS= read -r line; do
  case $line in
    /* | ./*) echo "$line" ;;
    *) echo "$PWD/$line" ;;
  esac
done < "$project/listed"
SH
  chmod +x "$root/bin/bunx"
  cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
# A stand-in bun for the fixtures: `bun build <entry> --target bun --outdir <dir>
# --metafile=<dir>/meta.json` writes <dir>/meta.json with one `inputs` key per line of the file
# `bundled` beside <entry>, each a path relative to the directory it runs in, as Bun writes them,
# so a line may reach into node_modules or climb out of the fixture. It records <dir> in the file
# `outdir` beside <entry>, so a case can tell whether a refusal shows that directory. With a
# `fails` file beside <entry> it prints that file, each @outdir@ in it written as <dir>, and exits
# 1, as Bun does on an entry it cannot build; with a `nometa` file beside it, it exits 0 and
# writes no metafile.
set -euo pipefail
if [ "$#" -ne 7 ] || [ "$1" != build ] || [ "$3" != --target ] || [ "$4" != bun ] || [ "$5" != --outdir ] \
  || [ "$7" != "--metafile=$6/meta.json" ]; then
  echo "stand-in bun: unexpected argv: $*" >&2
  exit 64
fi
beside=$(dirname "$2")
printf '%s\n' "$6" > "$beside/outdir"
if [ -f "$beside/fails" ]; then
  while IFS= read -r line; do
    printf '%s\n' "${line//@outdir@/"$6"}"
  done < "$beside/fails" >&2
  exit 1
fi
if [ -f "$beside/nometa" ]; then
  exit 0
fi
mkdir -p "$6"
separator=
{
  printf '{"inputs": {'
  while IFS= read -r line; do
    printf '%s"%s": {"bytes": 0, "imports": []}' "$separator" "$line"
    separator=', '
  done < "$beside/bundled"
  printf '}, "outputs": {}}\n'
} > "$6/meta.json"
SH
  chmod +x "$root/bin/bun"
  cat > "$root/.github/ci-gates/app.py" <<'PY'
APP_TYPECHECK = "app: Typecheck the app"
PROGRAMS = [("app", "pkg/app", APP_TYPECHECK)]
# The TypeScript reader must not execute the gate or need the Go reader's helpers.
GATE = gate("app", "app")
PY
  cat > "$root/.github/scripts/ci_ts_programs.py" <<'PY'
from ci_filter_sources import load_gate_files
PROGRAMS, = load_gate_files({}, metadata=("PROGRAMS",))
BUNDLES = []
LISTED = []
PY
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request]
jobs:
  changes:
    runs-on: ubuntu-24.04
    steps:
      - run: .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml"
      - uses: dorny/paths-filter@v4
        id: filter
        with:
          predicate-quantifier: some-with-excludes
          filters: ${{ runner.temp }}/ci-filters.yaml
YAML
  cat > "$root.filters.yaml" <<'YAML'
library: &library
  - 'pkg/lib/**'
app:
  - '.github/workflows/ci.yaml'
  - *library
  - 'pkg/app/**'
other:
  - 'other/**'
YAML
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$(PATH="$root/bin:$PATH" CI_FILTERS_FILE="$root.filters.yaml" "$root/.github/scripts/check-ts-filters.sh" 2>&1)
  status=$?
  set -e
}

# listing <root>: what the changes job's generation writes into each LISTED filter's block, run
# through ci_ts_listing.listed_files over the fixture's stand-ins, one `<filter>: <files>` line per
# block, then each refusal it recorded.
listing() {
  local root=$1
  (cd "$root" && PATH="$root/bin:$PATH" PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 -c '
import ci_ts_listing
from ci_ts_programs import LISTED
problems = []
blocks = ci_ts_listing.listed_files({name for name, *_ in LISTED}, problems)
for name in sorted(blocks):
    print(name + ": " + " ".join(blocks[name]))
for problem in problems:
    print(f"refused: {problem.message}")
')
}

# replace <file> <old> <new>: one literal replacement, failing the case loudly if <old> is absent.
replace() {
  local file=$1 old=$2 new=$3 text
  text=$(<"$file")
  if [[ $text != *"$old"* ]]; then
    echo "  FAIL: $file has no '$old' to replace" >&2
    return 1
  fi
  printf '%s\n' "${text/"$old"/"$new"}" > "$file"
}

echo "case: the filter selects every file of the program, node_modules and the files outside the repository dropped"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "counts the three files it kept" "$(contains "$out" '^pkg/app: 3 files, 0 uncovered (filter app)$')"
check "says what it checked" "$(contains "$out" 'every changes filter selects every file its job.s typecheck compiles (1 programs, 1 filters)')"

echo "case: the real aggregate has programs and no gate declares BUNDLES or LISTED"
root=$(fixture absent-optional-metadata)
cp "$script_dir/ci_ts_programs.py" "$root/.github/scripts/ci_ts_programs.py"
run_check "$root"
check "exits 0 with empty optional aggregates" "$(is "$status" 0)"
check "still lists and checks the program's three files" \
  "$(contains "$out" '^pkg/app: 3 files, 0 uncovered (filter app)$')"
check "counts its program and the empty optional aggregates" \
  "$(contains "$out" 'typecheck compiles (1 programs, 1 filters).*job runs load (0 bundles, 0 filters).*bundles load (0 blocks)')"

echo "case: a gate reads PROGRAMS after its declaration without running the gate"
root=$(fixture later-program-read)
replace "$root/.github/ci-gates/app.py" 'GATE = gate("app", "app")' \
  'GATE = gate("app", "app", reads=[Read(project, why) for _, project, why in PROGRAMS])'
run_check "$root"
check "exits 0 without evaluating GATE or Read" "$(is "$status" 0)"
check "holds the declared program to its filter" \
  "$(contains "$out" '^pkg/app: 3 files, 0 uncovered (filter app)$')"

echo "case: programs declared by two gate files both reach the check"
root=$(fixture two-program-gates)
printf '{}\n' > "$root/other/tsconfig.json"
printf 'other/thing.ts\n' > "$root/other/listed"
cat > "$root/.github/ci-gates/other.py" <<'PY'
OTHER_TYPECHECK = "other: Typecheck the other app"
PROGRAMS = [("other", "other", OTHER_TYPECHECK)]
GATE = gate("other", "other")
PY
run_check "$root"
check "exits 0 without evaluating either GATE" "$(is "$status" 0)"
check "holds the second gate's program to its filter" \
  "$(contains "$out" '^other: 1 files, 0 uncovered (filter other)$')"
check "counts both programs and filters" \
  "$(contains "$out" 'every changes filter selects every file its job.s typecheck compiles (2 programs, 2 filters)')"

echo "case: the gate metadata is missing"
root=$(fixture missing-program-metadata)
rm "$root/.github/ci-gates/app.py"
run_check "$root"
check "fails instead of checking no programs" "$(is "$status" 1)"
check "names the missing metadata" \
  "$(contains "$out" '::error::cannot read repository input .github/ci-gates: no gate declares a TypeScript PROGRAMS entry')"
check "prints no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: one gate cannot be read, beside a valid program"
root=$(fixture unreadable-program-metadata)
ln -s "$root/.github/ci-gates/missing" "$root/.github/ci-gates/broken.py"
run_check "$root"
check "fails instead of dropping the unreadable gate" "$(is "$status" 1)"
check "names the unreadable gate" \
  "$(contains "$out" '::error::cannot read repository input .github/ci-gates/broken.py:')"
check "prints no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: one gate's PROGRAMS is empty, beside a valid program"
root=$(fixture empty-program-metadata)
printf 'PROGRAMS = []\n' > "$root/.github/ci-gates/broken.py"
run_check "$root"
check "fails instead of dropping the empty entry" "$(is "$status" 1)"
check "names the gate and the required data" \
  "$(contains "$out" '::error::cannot read repository input .github/ci-gates/broken.py: PROGRAMS must be a nonempty list of (filter, project, why) string tuples')"

echo "case: one gate has an invalid tuple, beside a valid program"
root=$(fixture invalid-program-metadata)
printf 'PROGRAMS = [("other", "pkg/app", 17)]\n' > "$root/.github/ci-gates/broken.py"
run_check "$root"
check "fails instead of dropping the invalid tuple" "$(is "$status" 1)"
check "names the gate and the required data" \
  "$(contains "$out" '::error::cannot read repository input .github/ci-gates/broken.py: PROGRAMS must be a nonempty list of (filter, project, why) string tuples')"

echo "case: one gate's supporting constant is missing, beside a valid program"
root=$(fixture missing-program-constant)
printf 'PROGRAMS = [("other", "pkg/app", MISSING_TYPECHECK)]\n' > "$root/.github/ci-gates/broken.py"
run_check "$root"
check "fails instead of dropping the incomplete entry" "$(is "$status" 1)"
check "names the gate and the missing constant" \
  "$(contains "$out" "::error::cannot read repository input .github/ci-gates/broken.py: name 'MISSING_TYPECHECK' is not defined")"

echo "case: a repository whose path holds a newline, as one under a TMPDIR holding one does"
# The stand-in bunx prints each path absolute, as tsc does, so each splits at the root's newline
# unless the script reads the listing with the root whole.
root=$(fixture $'newline\nroot')
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "counts the three files it kept" "$(contains "$out" '^pkg/app: 3 files, 0 uncovered (filter app)$')"

echo "case: a file of another package the filter does not select"
root=$(fixture uncovered-file)
replace "$root.filters.yaml" "  - 'pkg/lib/**'" "  - 'other/**'"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the file and the program it came from" \
  "$(contains "$out" '::error file=pkg/lib/lib.ts::filter app does not select pkg/lib/lib.ts, which the tsc program of pkg/app compiles (app: Typecheck the app)')"
check "says the filter must select it or no job starts" \
  "$(contains "$out" 'the filter must select it, or the change that breaks that program starts no job')"
check "counts it" "$(contains "$out" '^pkg/app: 3 files, 1 uncovered (filter app)$')"

echo "case: a program tsc cannot list"
root=$(fixture unlistable-program)
printf 'error TS5083: cannot read file tsconfig.json\n' > "$root/pkg/app/fails"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the command and what it printed" \
  "$(contains "$out" '::error file=pkg/app::`bunx --no-install tsc -p pkg/app --noEmit --listFilesOnly` failed (exit 2), so the files its program holds are unknown: error / TS5083')"

echo "case: a pair naming a filter the changes job does not have"
root=$(fixture unknown-filter)
replace "$root/.github/ci-gates/app.py" '("app", "pkg/app"' '("application", "pkg/app"'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter and the program it holds to nothing" \
  "$(contains "$out" '::error file=.github/scripts/ci_ts_programs.py::application is no filter of the changes job, so the program pkg/app')"

echo "case: a pair naming a path the repository does not hold"
root=$(fixture missing-project)
replace "$root/.github/ci-gates/app.py" '"pkg/app"' '"pkg/gone"'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the path and the filter it leaves holding no program" \
  "$(contains "$out" '::error file=.github/scripts/ci_ts_programs.py::pkg/gone (app: Typecheck the app) is no path of this repository, so filter app is held to no program')"

echo "case: a ! pattern excluding a file the program compiles"
root=$(fixture negated-pattern)
replace "$root.filters.yaml" "  - 'pkg/app/**'" $'  - \'pkg/app/**\'\n  - \'!pkg/app/src/generated.ts\''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the file and the program it came from" \
  "$(contains "$out" '::error file=pkg/app/src/generated.ts::filter app does not select pkg/app/src/generated.ts, which the tsc program of pkg/app compiles (app: Typecheck the app)')"
check "counts it" "$(contains "$out" '^pkg/app: 3 files, 1 uncovered (filter app)$')"

# The `!` patterns the generation computes for most gate filters are of this shape, and they are
# why this check reads a filter under the quantifier the step declares instead of refusing one
# that has a `!` pattern at all.
echo "case: a ! pattern excluding files the program does not compile"
root=$(fixture negated-pattern-outside)
replace "$root.filters.yaml" "  - 'pkg/app/**'" $'  - \'pkg/app/**\'\n  - \'!pkg/app/**/*_test.go\''
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "holds every file of the program to the filter still" \
  "$(contains "$out" '^pkg/app: 3 files, 0 uncovered (filter app)$')"

# This check reads the step's quantifier through the engine of check-ci-filters.sh, which appends
# its own refusals to this check's problems as Annotation values. Each must reach the log as the
# workflow command the engine writes for it, never as the value's Python repr.
echo "case: a refusal of the engine's, a paths-filter step under a quantifier it does not model"
root=$(fixture engine-refusal)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - uses: dorny/paths-filter@v4
        id: filter2
        with:
          predicate-quantifier: every
          filters: ${{ runner.temp }}/ci-filters.yaml
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "writes the engine's refusal as a workflow command naming the step and the quantifier" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yaml::the changes job.s paths-filter step filter2 has predicate-quantifier every, which this check does not model$')"
check "writes no Python repr of an annotation" "$(is "$(contains "$out" 'Annotation(')" false)"
check "counts it in the summary" "$(contains "$out" '^::error::1 problem(s) across 1 tsc program(s), 0 bundle(s) and 0 listed block(s)$')"

echo "case: the filters file is absent"
root=$(fixture filters-absent)
rm "$root.filters.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file and says it cannot be read" \
  "$(contains "$out" "^::error::cannot read the changes job's filters at $root.filters.yaml, the file CI_FILTERS_FILE names: FileNotFoundError")"
check "prints no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

# The changes job falls open when it cannot compute the filters: every filter `'**'`, which every
# file of every program matches, so a reader that took that file for filters would pass on it.
echo "case: the filters the changes job wrote to fail open"
root=$(fixture filters-fail-open)
printf "# FAIL-OPEN: the filters could not be computed (check-ci-filters.sh generate exited 1), so every filter matches every path and every job runs.\napp:\n  - '**'\nother:\n  - '**'\n" \
  > "$root.filters.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "says the changes job selected every job, and why" \
  "$(contains "$out" '^::error::the changes job could not compute its filters and selected every job: # FAIL-OPEN: the filters could not be computed')"

# listed <root>: the fixture turned into one with a listed block. The filter consumer gates a job
# with no program of its own that loads what app's program compiles of pkg/lib, so LISTED takes
# its files under pkg/lib from app's program, and pkg/lib/unused.ts, which that program does not
# compile, stays out of the block. The block holds what the changes job computes: pkg/lib/lib.ts.
listed() {
  local root=$1
  printf 'export const unused = 1;\n' > "$root/pkg/lib/unused.ts"
  cat > "$root/.github/ci-gates/consumer.py" <<'PY'
LISTED = [("consumer", "pkg/lib", ("app",), "consumer loads what app compiles")]
GATE = gate("consumer", "consumer")
PY
  cat > "$root/.github/scripts/ci_ts_programs.py" <<'PY'
from ci_filter_sources import load_gate_files
PROGRAMS, LISTED = load_gate_files({}, metadata=("PROGRAMS", "LISTED"))
BUNDLES = []
PY
  replace "$root.filters.yaml" $'\nother:' \
    $'\nconsumer:\n  - \'pkg/app/**\'\n  # BEGIN listed by `.github/scripts/check-ci-filters.sh generate`: the files of its tree\n  - \'pkg/lib/lib.ts\'\n  # END listed\nother:'
}

echo "case: a listed gate's sources have an invalid shape"
root=$(fixture invalid-listed-metadata)
listed "$root"
replace "$root/.github/ci-gates/consumer.py" '("app",)' '"app"'
run_check "$root"
check "fails instead of dropping the listed entry" "$(is "$status" 1)"
check "names the gate and the required sources" \
  "$(contains "$out" '::error::cannot read repository input .github/ci-gates/consumer.py: LISTED sources must be a nonempty tuple of filter names')"

echo "case: the listed metadata is missing beside a valid program"
root=$(fixture missing-listed-metadata)
listed "$root"
rm "$root/.github/ci-gates/consumer.py"
run_check "$root"
check "fails instead of checking no listed blocks" "$(is "$status" 1)"
check "names the missing listed metadata" \
  "$(contains "$out" '::error::consumer has a listed block, and LISTED of .github/scripts/ci_ts_programs.py names no such filter')"

echo "case: the listing gives a block the files the source filter's programs compile"
root=$(fixture listed-listing)
listed "$root"
check "lists the file the program compiles, and not the one it does not" \
  "$(is "$(listing "$root")" "consumer: pkg/lib/lib.ts")"
run_check "$root"
check "the check passes over a block of exactly those files" "$(is "$status" 0)"
check "says it held the block" "$(contains "$out" 'every listed block holds exactly the files its programs compile and its bundles load (1 blocks)')"

echo "case: a listed block holding a file the programs do not compile"
root=$(fixture listed-extra)
listed "$root"
replace "$root.filters.yaml" "  - 'pkg/lib/lib.ts'" $'  - \'pkg/lib/lib.ts\'\n  - \'pkg/lib/unused.ts\''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the extra file and that the two jobs listed one tree differently" \
  "$(contains "$out" "::error::filter consumer's listed block has 'pkg/lib/unused.ts', which no tsc program of filter app compiles, .*so the two jobs listed one tree differently")"

echo "case: a listed block lacking a file the programs compile"
root=$(fixture listed-missing)
listed "$root"
printf 'pkg/app/src/main.ts\npkg/lib/lib.ts\npkg/lib/more.ts\n' > "$root/pkg/app/listed"
printf 'export const more = 1;\n' > "$root/pkg/lib/more.ts"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter and the missing file" \
  "$(contains "$out" "::error::filter consumer's listed block lacks 'pkg/lib/more.ts', which the tsc programs of filter app compile (consumer loads what app compiles): the changes job computed the block from filter app.s tsc programs")"
check "and the listing gives it" "$(is "$(listing "$root")" "consumer: pkg/lib/lib.ts pkg/lib/more.ts")"

echo "case: a pattern outside the listed block matching a file of its tree"
root=$(fixture listed-loose)
listed "$root"
replace "$root.filters.yaml" $'\nconsumer:\n' $'\nconsumer:\n  - \'pkg/lib/**\'\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the pattern and a file of the tree it matches" \
  "$(contains "$out" "::error::filter consumer has 'pkg/lib/\*\*' outside its listed block, and it matches pkg/lib/lib.ts under pkg/lib")"

echo "case: a listed block in a filter LISTED does not name"
root=$(fixture listed-stray)
replace "$root.filters.yaml" "  - 'other/**'" $'  - \'other/**\'\n  # BEGIN listed\n  - \'other/thing.ts\'\n  # END listed'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter and says nothing computes its block" \
  "$(contains "$out" '::error::other has a listed block, and LISTED of .github/scripts/ci_ts_programs.py names no such filter')"

# bundled <root>: the fixture with a CLI, pkg/cli/main.ts, which the job gated on the filter cli
# runs with Bun. pkg/cli/bundled is what the stand-in bun answers for that entry: the entry, a
# module of the library app's program does not compile (pkg/lib/runtime.ts), a module under
# node_modules and a path outside the repository, the last two no part of what a filter must
# select. BUNDLES pairs the entry with cli, and LISTED takes cli's files under pkg/lib from its
# own bundle, so pkg/lib/lib.ts, which app's program alone compiles, and pkg/lib/unused.ts, which
# nothing loads, stay out of its block, which holds pkg/lib/runtime.ts.
bundled() {
  local root=$1
  mkdir -p "$root/pkg/cli"
  printf 'export const cli = 1;\n' > "$root/pkg/cli/main.ts"
  printf 'export const runtime = 1;\n' > "$root/pkg/lib/runtime.ts"
  printf 'export const unused = 1;\n' > "$root/pkg/lib/unused.ts"
  cat > "$root/pkg/cli/bundled" <<'LIST'
pkg/cli/main.ts
pkg/lib/runtime.ts
node_modules/zod/index.js
../outside/elsewhere.ts
LIST
  cat > "$root/.github/ci-gates/cli.py" <<'PY'
BUNDLES = [("cli", "pkg/cli/main.ts", "cli: Run the CLI")]
LISTED = [("cli", "pkg/lib", ("cli",), "cli runs what its bundle loads")]
GATE = gate("cli", "cli")
PY
  cat > "$root/.github/scripts/ci_ts_programs.py" <<'PY'
from ci_filter_sources import load_gate_files
PROGRAMS, BUNDLES, LISTED = load_gate_files({}, metadata=("PROGRAMS", "BUNDLES", "LISTED"))
PY
  replace "$root.filters.yaml" $'\nother:' \
    $'\ncli:\n  - \'pkg/cli/**\'\n  # BEGIN listed\n  - \'pkg/lib/runtime.ts\'\n  # END listed\nother:'
}

echo "case: a bundle gate has an invalid tuple beside a valid program"
root=$(fixture invalid-bundle-metadata)
bundled "$root"
replace "$root/.github/ci-gates/cli.py" '"cli: Run the CLI"' '17'
run_check "$root"
check "fails instead of dropping the bundle" "$(is "$status" 1)"
check "names the gate and the required data" \
  "$(contains "$out" '::error::cannot read repository input .github/ci-gates/cli.py: BUNDLES must be a nonempty list of (filter, entry, why) string tuples')"

echo "case: the bundle metadata is missing beside a valid program"
root=$(fixture missing-bundle-metadata)
bundled "$root"
replace "$root/.github/ci-gates/cli.py" 'BUNDLES = [("cli", "pkg/cli/main.ts", "cli: Run the CLI")]' ''
run_check "$root"
check "fails instead of checking no bundles" "$(is "$status" 1)"
check "names the missing bundle metadata" \
  "$(contains "$out" "::error file=.github/scripts/ci_ts_programs.py::LISTED takes filter cli's files under pkg/lib from filter cli, which PROGRAMS pairs with no tsc program and BUNDLES with no bundle")"

echo "case: the listing gives a block the modules a bundle loads"
root=$(fixture bundle-listing)
bundled "$root"
check "lists the module the bundle loads, and neither the file app's program alone compiles nor the one nothing loads" \
  "$(is "$(listing "$root")" "cli: pkg/lib/runtime.ts")"
run_check "$root"
check "the check passes over a block of exactly that module" "$(is "$status" 0)"
check "holds the bundle's files to the filter, node_modules and the path outside the repository dropped" \
  "$(contains "$out" '^bundle of pkg/cli/main.ts: 2 files, 0 uncovered (filter cli)$')"
check "counts the bundle in its summary" "$(contains "$out" 'and every file the entries its job runs load (1 bundles, 1 filters)')"

echo "case: a listed block lacking a module the bundle loads"
root=$(fixture bundle-missing)
bundled "$root"
printf 'export const more = 1;\n' > "$root/pkg/lib/more.ts"
printf 'pkg/lib/more.ts\n' >> "$root/pkg/cli/bundled"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the module and the bundles that load it" \
  "$(contains "$out" "::error::filter cli's listed block lacks 'pkg/lib/more.ts', which the bundles of filter cli load (cli runs what its bundle loads): the changes job computed the block from filter cli.s bundles")"
check "and that the filter does not select a module its bundle loads" \
  "$(contains "$out" '::error file=pkg/lib/more.ts::filter cli does not select pkg/lib/more.ts, which the bundle of pkg/cli/main.ts loads (cli: Run the CLI): the filter must select it, or the change that breaks that bundle starts no job')"

echo "case: a listed block holding a module the bundle does not load"
root=$(fixture bundle-extra)
bundled "$root"
replace "$root.filters.yaml" "  - 'pkg/lib/runtime.ts'" $'  - \'pkg/lib/runtime.ts\'\n  - \'pkg/lib/unused.ts\''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the module and the bundles that do not load it" \
  "$(contains "$out" "::error::filter cli's listed block has 'pkg/lib/unused.ts', which no bundle of filter cli loads, so it selects the job for a change no step of it sees")"

# Bun names the outdir it was given when it reports on it, and that outdir is a scratch directory
# this run makes and removes: a refusal shows it as <scratch>, so it reads the same on every run
# and names no path that is gone by the time anyone reads it.
echo "case: a bundle that does not build"
root=$(fixture bundle-fails)
bundled "$root"
printf 'error: ModuleNotFound resolving "pkg/cli/main.ts" (entry point)\nerror: wrote nothing to @outdir@/main.js\n' \
  > "$root/pkg/cli/fails"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry, the command, its exit and what it printed" \
  "$(contains "$out" '::error file=pkg/cli/main.ts::`bun build pkg/cli/main.ts --target bun --outdir <scratch> --metafile=<scratch>/meta.json` failed (exit 1), so the files its bundle loads are unknown: error: / ModuleNotFound')"
check "shows the outdir Bun printed as <scratch>" "$(contains "$out" 'error: / wrote / nothing / to / <scratch>/main.js')"
check "and names no absolute path of the scratch directory" \
  "$(is "$(contains "$out" "$(<"$root/pkg/cli/outdir")")" false)"
check "counts that one problem, holding the block to no empty set" \
  "$(contains "$out" '^::error::1 problem(s) across 1 tsc program(s), 1 bundle(s) and 1 listed block(s)$')"
check "and the listing gives the block nothing, refusing it, so the generation fails open" \
  "$(contains "$(listing "$root")" '^refused: `bun build pkg/cli/main.ts')"
check "with no block line" "$(is "$(contains "$(listing "$root")" '^cli:')" false)"

echo "case: a bundle that builds and leaves no metafile"
root=$(fixture bundle-no-metafile)
bundled "$root"
: > "$root/pkg/cli/nometa"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry, the command and the error, the scratch directory shown as <scratch>" \
  "$(contains "$out" "::error file=pkg/cli/main.ts::\`bun build pkg/cli/main.ts --target bun --outdir <scratch> --metafile=<scratch>/meta.json\` exited 0 and left no metafile whose \`inputs\` this check can read (FileNotFoundError: \[Errno 2\] No such file or directory: '<scratch>/meta.json'), so the files its bundle loads are unknown")"
check "and names no absolute path of the scratch directory" \
  "$(is "$(contains "$out" "$(<"$root/pkg/cli/outdir")")" false)"

# A bundle loads at least its entry, so a metafile naming no module of the repository is a
# metafile this check cannot trust, never a bundle of no files: a block computed from it would be
# empty.
echo "case: a bundle whose metafile names no module of the repository"
root=$(fixture bundle-no-inputs)
bundled "$root"
: > "$root/pkg/cli/bundled"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry and the command, and says its metafile names no module" \
  "$(contains "$out" "::error file=pkg/cli/main.ts::\`bun build pkg/cli/main.ts --target bun --outdir <scratch> --metafile=<scratch>/meta.json\` exited 0 and the \`inputs\` of its metafile name 0 module(s), none of them a file of this repository outside node_modules, so the files its bundle loads are unknown: a bundle loads at least its entry")"
check "counts that one problem, holding the block to no empty set" \
  "$(contains "$out" '^::error::1 problem(s) across 1 tsc program(s), 1 bundle(s) and 1 listed block(s)$')"
check "and the listing gives the block nothing rather than an empty one" "$(is "$(contains "$(listing "$root")" '^cli:')" false)"
printf 'node_modules/zod/index.js\n../outside/elsewhere.ts\n' > "$root/pkg/cli/bundled"
run_check "$root"
check "one naming only modules under node_modules and outside the repository fails the same way" \
  "$(contains "$out" "::error file=pkg/cli/main.ts::\`bun build pkg/cli/main.ts --target bun --outdir <scratch> --metafile=<scratch>/meta.json\` exited 0 and the \`inputs\` of its metafile name 2 module(s), none of them a file of this repository outside node_modules")"

# union <root>: the bundled fixture with a second listed block, of the filter consumer, whose job
# loads what app's program compiles of pkg/lib and runs the CLI too, so LISTED takes its files
# from the two filters: pkg/lib/lib.ts from app's program, pkg/lib/runtime.ts from cli's bundle,
# and pkg/lib/unused.ts from neither. consumer is written before cli, so a replacement that ends
# at cli's key line edits consumer's block.
union() {
  local root=$1
  bundled "$root"
  cat > "$root/.github/ci-gates/consumer.py" <<'PY'
LISTED = [("consumer", "pkg/lib", ("app", "cli"), "consumer loads what app compiles and runs the CLI")]
GATE = gate("consumer", "consumer")
PY
  replace "$root.filters.yaml" $'\ncli:' \
    $'\nconsumer:\n  - \'pkg/app/**\'\n  # BEGIN listed\n  - \'pkg/lib/lib.ts\'\n  - \'pkg/lib/runtime.ts\'\n  # END listed\ncli:'
}

# consumer_tail: the last lines of consumer's block and the key line after it.
consumer_tail=$'  - \'pkg/lib/runtime.ts\'\n  # END listed\ncli:'

echo "case: a listed block of two sources holds the union of their files"
root=$(fixture union-listing)
union "$root"
check "the listing gives the union, in sorted order" \
  "$(is "$(listing "$root")" $'cli: pkg/lib/runtime.ts\nconsumer: pkg/lib/lib.ts pkg/lib/runtime.ts')"
run_check "$root"
check "the check passes over a block of exactly that union" "$(is "$status" 0)"

# Every refusal of a one-source block holds a block of two sources to the union of theirs.
echo "case: a listed block of two sources lacking a module one of them loads"
root=$(fixture union-missing)
union "$root"
replace "$root.filters.yaml" "$consumer_tail" $'  # END listed\ncli:'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the module and the source that gives it" \
  "$(contains "$out" "::error::filter consumer's listed block lacks 'pkg/lib/runtime.ts', which the bundles of filter cli load (consumer loads what app compiles and runs the CLI): the changes job computed the block from filter app.s tsc programs and filter cli.s bundles")"

echo "case: a listed block of two sources holding a file neither gives"
root=$(fixture union-extra)
union "$root"
replace "$root.filters.yaml" "$consumer_tail" \
  $'  - \'pkg/lib/runtime.ts\'\n  - \'pkg/lib/unused.ts\'\n  # END listed\ncli:'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the file and both sources" \
  "$(contains "$out" "::error::filter consumer's listed block has 'pkg/lib/unused.ts', which no tsc program of filter app compiles and no bundle of filter cli loads, so it selects the job for a change no step of it sees")"

echo "case: a listed block of two sources out of sorted order"
root=$(fixture union-unsorted)
union "$root"
replace "$root.filters.yaml" $'  - \'pkg/lib/lib.ts\'\n'"$consumer_tail" \
  $'  - \'pkg/lib/runtime.ts\'\n  - \'pkg/lib/lib.ts\'\n  # END listed\ncli:'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter" \
  "$(contains "$out" "::error::filter consumer's listed block holds its files out of sorted order or twice, and the same sources must write the same text on every run")"

echo "case: a pattern outside a listed block of two sources matching a file of its tree"
root=$(fixture union-loose)
union "$root"
replace "$root.filters.yaml" $'\nconsumer:\n' $'\nconsumer:\n  - \'pkg/lib/**\'\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the pattern, a file of the tree it matches and both sources" \
  "$(contains "$out" "::error::filter consumer has 'pkg/lib/\*\*' outside its listed block, and it matches pkg/lib/lib.ts under pkg/lib: which files of pkg/lib the filter selects is the block's to say, from filter app.s tsc programs and filter cli.s bundles")"

echo "case: a file of a listed block of two sources that its filter does not select"
root=$(fixture union-unselected)
union "$root"
replace "$root.filters.yaml" $'\nconsumer:\n' $'\nconsumer:\n  - \'!pkg/lib/runtime.ts\'\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the file and the source that gives it" \
  "$(contains "$out" '::error file=pkg/lib/runtime.ts::filter consumer does not select pkg/lib/runtime.ts, which the bundles of filter cli load (consumer loads what app compiles and runs the CLI): the filter must select it, or a change to it starts no job')"

# The browser suite's rows spawn the dispatch command: `packages/dispatch/e2e/dispatch-cli.ts#dispatchEntry`
# runs `bun packages/envoy-client/bin/dispatch.ts` for the inbox-cli, asked-of-cli, asked-of and
# doc specs. So the suite loads the contracts modules that dispatch_ui's programs compile and that
# command's bundle loads, the bundle BUNDLES pairs with dispatch_two_builds_go.
# browser <root>: a fixture of that shape. dispatch_ui's program is app's,
# dispatch_two_builds_go's bundle loads pkg/lib/runtime.ts, which no program compiles, and
# dispatch_browser's block holds pkg/lib/lib.ts alone, which is that program's share of pkg/lib.
# The block's sources are the dispatch_browser row of the real ci_ts_programs.py, so the case
# holds that row and not a copy of it.
browser() {
  local root=$1 sources
  sources=$(cd "$script_dir" && PYTHONDONTWRITEBYTECODE=1 python3 -c \
    'from ci_ts_programs import LISTED; print(repr(next(row[2] for row in LISTED if row[0] == "dispatch_browser")))')
  mkdir -p "$root/pkg/cli"
  printf 'export const cli = 1;\n' > "$root/pkg/cli/main.ts"
  printf 'export const runtime = 1;\n' > "$root/pkg/lib/runtime.ts"
  printf 'pkg/cli/main.ts\npkg/lib/runtime.ts\n' > "$root/pkg/cli/bundled"
  cat > "$root/.github/ci-gates/app.py" <<'PY'
PROGRAMS = [("dispatch_ui", "pkg/app", "dispatch-ui: Typecheck the dashboard")]
GATE = gate("dispatch_ui", "dispatch-ui")
PY
  cat > "$root/.github/ci-gates/cli.py" <<'PY'
BUNDLES = [("dispatch_two_builds_go", "pkg/cli/main.ts", "dispatch-two-builds: Run the dispatch command")]
GATE = gate("dispatch_two_builds_go", "dispatch-two-builds")
PY
  cat > "$root/.github/ci-gates/browser.py" <<PY
LISTED = [("dispatch_browser", "pkg/lib", $sources, "the browser suite runs the dashboard and spawns the dispatch command")]
GATE = gate("dispatch_browser", "dispatch-browser")
PY
  cat > "$root/.github/scripts/ci_ts_programs.py" <<PY
from ci_filter_sources import load_gate_files
PROGRAMS, BUNDLES, LISTED = load_gate_files({}, metadata=("PROGRAMS", "BUNDLES", "LISTED"))
PY
  replace "$root.filters.yaml" $'\napp:' $'\ndispatch_ui:'
  replace "$root.filters.yaml" $'\nother:' \
    $'\ndispatch_two_builds_go:\n  - *library\n  - \'pkg/cli/**\'\ndispatch_browser:\n  - \'pkg/app/**\'\n  # BEGIN listed\n  - \'pkg/lib/lib.ts\'\n  # END listed\nother:'
}

echo "case: the browser suite's listed block lacking a module only the dispatch command's bundle loads"
root=$(fixture browser-bundle)
browser "$root"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the filter, the module and the bundle that loads it" \
  "$(contains "$out" "::error::filter dispatch_browser's listed block lacks 'pkg/lib/runtime.ts', which the bundles of filter dispatch_two_builds_go load (the browser suite runs the dashboard and spawns the dispatch command): the changes job computed the block from filter dispatch_ui.s tsc programs and filter dispatch_two_builds_go.s bundles")"
check "and the listing gives both modules" \
  "$(is "$(listing "$root")" "dispatch_browser: pkg/lib/lib.ts pkg/lib/runtime.ts")"

echo "case: a mode the script does not have"
root=$(fixture bad-mode)
set +e
out=$(PATH="$root/bin:$PATH" CI_FILTERS_FILE="$root.filters.yaml" "$root/.github/scripts/check-ts-filters.sh" write 2>&1)
status=$?
set -e
check "fails" "$(is "$status" 1)"
check "names the one mode and who writes the blocks" \
  "$(contains "$out" 'takes one optional mode: `check` (the default).*the listed blocks are written by `.github/scripts/check-ci-filters.sh generate`')"

echo "case: a python3 after the stand-ins that starts the interpreter with a PATH of its own"
# A stricter form of what mise's shim did (the comment on $python above): this python3 starts the
# interpreter with the PATH this harness had and leaves the fixture's bin directory out, where mise
# put it behind its environment's own entries. So a script whose `python3` were this one would list
# the program with this harness's own bunx, or with none, and never with the stand-in, whether or
# not this harness's PATH holds a bunx. The fixture's link comes first, so the script never meets
# it. The two checks before the case show the resetting python3 does what the row needs, so the
# row can fail.
resetting=$work/resetting-python
mkdir -p "$resetting/probe"
printf '%s' "$PATH" > "$resetting/path"
# sh_word <text>: <text> as one word that any POSIX sh reads back whole, for every byte but NUL:
# in single quotes, each ' in it written '\''. Each path goes into the stand-in so, as TMPDIR may
# hold a space, a quote or a newline. Not bash's printf %q: for a word holding a newline it writes
# $'…\n…', which the stand-in's /bin/sh (dash 0.5.12) reads as a $ and a backslash-n, so its cat
# reads no file.
sh_word() {
  local escaped="'\\''"
  printf "'%s'" "${1//\'/"$escaped"}"
}
quoted_path=$(sh_word "$resetting/path")
quoted_python=$(sh_word "$python")
cat > "$resetting/python3" <<EOF
#!/bin/sh
PATH=\$(cat $quoted_path) exec $quoted_python "\$@"
EOF
printf '#!/bin/sh\nexit 0\n' > "$resetting/probe/bunx"
chmod +x "$resetting/python3" "$resetting/probe/bunx"
check "without a link of its own, a PATH's python3 is the resetting one" \
  "$(is "$(PATH="$resetting/probe:$resetting:$PATH" command -v python3)" "$resetting/python3")"
check "  and the interpreter it starts does not find the bunx before it" \
  "$(is "$(PATH="$resetting/probe:$resetting:$PATH" python3 -c 'import shutil; print(shutil.which("bunx"))')" \
    "$(command -v bunx || echo None)")"
root=$(fixture after-a-resetting-python3)
set +e
out=$(PATH="$root/bin:$resetting:$PATH" CI_FILTERS_FILE="$root.filters.yaml" "$root/.github/scripts/check-ts-filters.sh" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "counts the three files the stand-in bunx listed" "$(contains "$out" '^pkg/app: 3 files, 0 uncovered (filter app)$')"

summary "check-ts-filters.sh holds each Bun gate's filter to every file its tsc programs compile and its bundles load"
