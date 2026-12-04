#!/usr/bin/env bash
# The Go packages of this repository whose tests use a Postgres database: the list a measurement
# of what the test databases cost is held to, so that no such package is left out of it.
#
# A package is a database user by either of two rules, over the four Go modules packages/daemon,
# packages/envoy, packages/envoy/infra and tools:
#
#   deps  its test binary depends on a testdb package, github.com/sjawhar/envoy/internal/testpg/testdb
#         or github.com/sjawhar/legion/daemon/internal/testpg/testdb, directly or through a wrapper
#         such as the daemon's internal/testpg (its ClonePool). The rule reads each test binary's
#         whole dependency list (`go list -e -test -deps`, its Deps), never its direct imports: a
#         test that clones its database through a wrapper imports the wrapper alone.
#   name  one of its test files (TestGoFiles or XTestGoFiles, as `go list -e` gives them) names
#         DISPATCH_TEST_DATABASE_URL, BROKER_TEST_DATABASE_URL, LEGION_TEST_PG_DSN or
#         DISPATCH_BENCH_DATABASE_URL as a whole word: a test that opens the server a variable
#         names without a testdb package.
#
# Each module's go commands run in its own directory, resolved through the go.work that go finds
# from there, as the CI jobs that test it run them: GOWORK is unset, so a caller's GOWORK (off, or
# another file) does not move the resolution. A file a build constraint keeps out of the default
# build is in neither listing, so a package that only such files make a user is not listed.
# Packages under testdata are not listed either: `./...` leaves them out.
#
# What it prints: each user's directory, relative to the repository's root, one per line, sorted
# in the C locale and unique, and nothing else on standard output. With --rule, each line is the
# directory, a tab and the rule that lists it: deps, name, or both when both do. The directories
# are the same with and without --rule.
#
# It refuses, with exit status 1, its reason on standard error and nothing on standard output, an
# incomplete list, since an incomplete list is no list:
#
#   1. a module that is no directory, or whose directory holds no go.mod;
#   2. a module whose go list exits non-zero (a go.mod or a go.work go cannot read, say);
#   3. a package go list -e reports with an error (an import no module provides, a file that does
#      not parse), each named with go's own reason and the packages that import it;
#   4. a test binary whose package go list ./... does not print, or a directory outside the
#      repository, which it cannot name;
#   5. a list with no package in it.
#
# Any argument but --rule is a usage error, exit status 2. It reads no variable of its own, needs
# no database and writes no file outside its own temporary directory; go may fill its module cache.
#
# Run from anywhere: .github/scripts/database-users.sh [--rule]
# Its tests run in ci.yaml's test job (database-users.test.sh).
set -euo pipefail

rule=false
case "$#:${1-}" in
  0:) ;;
  1:--rule) rule=true ;;
  *)
    echo "database-users.sh: takes no argument or --rule alone, got: $*" >&2
    echo "database-users.sh: usage: database-users.sh [--rule]" >&2
    exit 2
    ;;
esac

root=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
unset GOWORK

modules=(packages/daemon packages/envoy packages/envoy/infra tools)
testdb='github.com/sjawhar/envoy/internal/testpg/testdb github.com/sjawhar/legion/daemon/internal/testpg/testdb'
variables='DISPATCH_TEST_DATABASE_URL|BROKER_TEST_DATABASE_URL|LEGION_TEST_PG_DSN|DISPATCH_BENCH_DATABASE_URL'

failed=false
problem() { # problem MESSAGE...: one refusal on standard error; the run goes on to the next module
  echo "database-users.sh: $*" >&2
  failed=true
}

# explain <module directory> <file of import paths>: each package of the file, go's error for it
# and the packages of the module's test build that import it, on standard output. go's error can
# run on over more lines, none of which starts with `error` or `import` and a tab.
explain() {
  (cd "$1" && go list -e -test -deps \
    -f '{{if .Error}}error{{"\t"}}{{.ImportPath}}{{"\t"}}{{.Error}}{{"\n"}}{{end}}{{range .Imports}}import{{"\t"}}{{$.ImportPath}}{{"\t"}}{{.}}{{"\n"}}{{end}}' \
    ./...) | awk -F'\t' '
    FILENAME == ARGV[1] { failing[$0] = 1; order[++n] = $0; next }
    $1 == "error" { current = ($2 in failing) ? $2 : ""; if (current != "") said[current] = substr($0, length($1 $2) + 3); next }
    $1 == "import" {
      current = ""
      if (!($3 in failing)) next
      sub(/ \[.*\]$/, "", $2)
      if (!(($3, $2) in seen)) { seen[$3, $2] = 1; by[$3] = by[$3] ", " $2 }
      next
    }
    current != "" { said[current] = said[current] "\n" $0 }
    END {
      for (i = 1; i <= n; i++) {
        print "  " order[i] ": " ((order[i] in said) ? said[order[i]] : "(go gives no reason)")
        if (order[i] in by) print "    imported by " substr(by[order[i]], 3)
      }
    }' "$2" -
}

for module in "${modules[@]}"; do
  dir="$root/$module"
  if [ ! -d "$dir" ]; then
    problem "$module is no directory, so its packages are unknown and the list would be incomplete"
    continue
  fi
  if [ ! -f "$dir/go.mod" ]; then
    problem "$module holds no go.mod, so its packages are unknown and the list would be incomplete"
    continue
  fi
  if ! (cd "$dir" && go list -e -test -deps -f '{{.ImportPath}}{{"\t"}}{{if .Error}}ERROR{{end}}{{"\t"}}{{join .Deps " "}}' ./...) \
    >"$work/deps"; then
    problem "$module: go list -e -test -deps ./... failed (go's errors are above), so its test binaries are unknown and the list would be incomplete"
    continue
  fi
  # Each package of the module: its import path, ERROR or nothing, its directory, then its test files.
  if ! (cd "$dir" && go list -e -f '{{.ImportPath}}{{"\t"}}{{if .Error}}ERROR{{end}}{{"\t"}}{{.Dir}}{{range .TestGoFiles}}{{"\t"}}{{.}}{{end}}{{range .XTestGoFiles}}{{"\t"}}{{.}}{{end}}' ./...) \
    >"$work/packages"; then
    problem "$module: go list -e ./... failed (go's errors are above), so its test files are unknown and the list would be incomplete"
    continue
  fi

  awk -F'\t' '$2 == "ERROR" { print $1 }' "$work/deps" "$work/packages" | LC_ALL=C sort -u >"$work/errors"
  if [ -s "$work/errors" ]; then
    problem "$module: go list -e reports an error for $(wc -l <"$work/errors" | tr -d ' ') package(s), so the list would be incomplete:"
    explain "$dir" "$work/errors" >&2 || true
    continue
  fi

  # deps: the package under test of each test binary one of whose dependencies is a testdb
  # package. A dependency the test build compiles again is `<path> [<binary>]`, so the list is
  # read word by word and a word must be a testdb path whole.
  awk -F'\t' -v testdb="$testdb" '
    BEGIN { n = split(testdb, t, " "); for (i = 1; i <= n; i++) want[t[i]] = 1 }
    $1 ~ /\.test$/ {
      m = split($3, dep, " ")
      for (i = 1; i <= m; i++) if (dep[i] in want) { print substr($1, 1, length($1) - 5); break }
    }' "$work/deps" >"$work/binaries"
  if ! awk -F'\t' '
    FILENAME == ARGV[1] { dir[$1] = $3; next }
    $0 in dir { print dir[$0]; next }
    { print "database-users.sh: go list -e -test -deps prints a test binary of " $0 ", a package go list -e ./... does not print" > "/dev/stderr"; bad = 1 }
    END { exit bad }' "$work/packages" "$work/binaries" >"$work/deps-dirs"; then
    problem "$module: a test binary's package has no directory, so the list would be incomplete"
    continue
  fi

  # name: the directory of each test file that names a variable. grep exits 1 for a batch of
  # files naming none, which is no error, so each batch's 1 is taken as 0 and only its 2 fails.
  # shellcheck disable=SC2016 # the inner sh expands its own $0, $@ and $?
  awk -F'\t' '{ for (i = 4; i <= NF; i++) print $3 "/" $i }' "$work/packages" | tr '\n' '\0' |
    xargs -0 -r sh -c 'grep -lwE -e "$0" -- "$@" || [ $? -eq 1 ]' "$variables" >"$work/named" || {
    problem "$module: grep could not read its test files (its errors are above), so the list would be incomplete"
    continue
  }
  sed 's|/[^/]*$||' "$work/named" >"$work/name-dirs"

  for kind in deps name; do
    if ! awk -v root="$root/" '
      index($0, root) == 1 { print substr($0, length(root) + 1); next }
      { print "database-users.sh: " $0 " is outside the repository " root > "/dev/stderr"; bad = 1 }
      END { exit bad }' "$work/$kind-dirs" >>"$work/all-$kind"; then
      problem "$module: a package directory is outside the repository, so it has no repository-relative name"
    fi
  done
done

$failed && exit 1

touch "$work/all-deps" "$work/all-name"
LC_ALL=C sort -u "$work/all-deps" "$work/all-name" >"$work/users"
if [ ! -s "$work/users" ]; then
  echo "database-users.sh: no package of ${modules[*]} uses a database by either rule, and this repository has many: an empty list is no list" >&2
  exit 1
fi

if $rule; then
  awk '
    FILENAME == ARGV[1] { deps[$0] = 1; next }
    FILENAME == ARGV[2] { name[$0] = 1; next }
    { print $0 "\t" (($0 in deps) ? (($0 in name) ? "both" : "deps") : "name") }' \
    "$work/all-deps" "$work/all-name" "$work/users"
else
  cat "$work/users"
fi
