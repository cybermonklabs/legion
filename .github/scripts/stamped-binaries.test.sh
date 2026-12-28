#!/usr/bin/env bash
# Harness for .github/scripts/stamped_binaries.py over a scratch tree: a go.work of one module,
# github.com/sjawhar/envoy, whose nativeclient and internal/buildversion stand in for the real ones
# (internal/dial imports nativeclient, so a main package that imports dial reaches it), a stand-in
# bazel/go/contract-order-status.sh that prints HEAD's commit as STABLE_LEGION_COMMIT, and each
# case's go rules as a records file, one rule a line as each package's go_rule_records writes it
# (bazel/go/go_rule_records.bzl). The go on PATH lists and builds the scratch packages, as the
# check's go does under Bazel. Each case starts from the same base commit, adds its main packages
# and the files that build them, and commits them; the check reads HEAD's commit from a scratch
# checkout of its own and prints it. Cases:
#   none          no main package reaches nativeclient: exits 0, naming the key that holds HEAD's
#                 commit and saying it found no package; the plain command's go_binary, which
#                 reaches nothing, is not read;
#   stamped       a package that reaches nativeclient through dial, built by a Dockerfile that
#                 stamps ${LEGION_COMMIT} under -trimpath and by a go_binary whose x_defs give the
#                 stamp {STABLE_LEGION_COMMIT}: exits 0, naming both builds; an unstamped build in a
#                 test harness and one under testdata are not read, nor are a cache fill's build
#                 to /dev/null and a build of every package with no -o, which keep no binary;
#   unstamped     a Dockerfile build with no stamp fails, naming the package and the build;
#   two builds    a stamped Dockerfile build and an unstamped script build of one package: the
#                 script build alone fails;
#   no x_defs     a stamped script build and a go_binary with no x_defs: the go_binary alone fails;
#   no build      a package that reaches nativeclient and has no build fails, naming it;
#   keys          a go_binary whose x_defs give the stamp another key of the status command, one
#                 that gives more than one key's text, and one whose x_defs a select() gives, each
#                 fail by name;
#   commits       a workflow step that stamps ${{ github.sha }} from `go -C packages/envoy` carries
#                 the stamp, and one that stamps another commit fails, naming that commit;
#   forms         a RUN heredoc of a Dockerfile outside the module that builds from
#                 `go -C /src/packages/envoy`, a script's `env ... go install` that names the
#                 package by its import path and stamps $(git rev-parse HEAD), and a go run whose
#                 program takes an -ldflags of its own after the package: all read, all pass;
#   directory before the verb
#                 `go -C=dir build`, `go --C dir build` and `go --C=dir build`, unstamped, beside a
#                 stamped go_binary: each is read from its directory and fails, naming the build;
#   directory after the verb
#                 a stamped go_binary beside builds that give -C as the verb's first flag, written
#                 -C dir, -C=dir, --C dir and --C=dir, in a script, a Dockerfile and a workflow, a
#                 go run, a build of one package with no -o and a directory given by a variable
#                 among them: each unstamped one is read from its directory, or from the file's
#                 module and the root for the variable, and fails; the stamped one carries the stamp;
#   status        a status command that fails, and one that prints no key with HEAD's commit, fail
#                 the check, naming the command;
#   records       a records file that cannot be read fails the check, naming it;
#   usage         no records file, or an option, exits 2.
#
# Run from anywhere: bash .github/scripts/stamped-binaries.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path. Go writes its module cache read-only.
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT

# git and go read nothing of the machine's or the user's configuration, and go fetches nothing.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CEILING_DIRECTORIES="$work"
export GIT_AUTHOR_NAME='Stamp test' GIT_AUTHOR_EMAIL=stamp-test@example.invalid
export GIT_COMMITTER_NAME='Stamp test' GIT_COMMITTER_EMAIL=stamp-test@example.invalid
export GOTOOLCHAIN=local GOFLAGS='' GOPROXY=off GOENV=off GOCACHE="$work/gocache" GOPATH="$work/gopath"
unset GOWORK

readonly stamp=github.com/sjawhar/envoy/internal/buildversion.commit
readonly native=github.com/sjawhar/envoy/nativeclient
root="$work/root"
envoy="$root/packages/envoy"
mkdir -p "$root/.github/scripts" "$root/bazel/go" "$envoy/nativeclient" "$envoy/internal/buildversion" \
  "$envoy/internal/dial" "$envoy/cmd/plain"
cp "$script_dir/stamped_binaries.py" "$root/.github/scripts/"
cp "$script_dir/../../bazel/bazel_patterns.py" "$root/bazel/"
printf '%s\n' '*.sh quality-class=shell' 'Dockerfile quality-class=dockerfile' \
  '*.Dockerfile quality-class=dockerfile' '*.yaml quality-class=yaml' > "$root/.gitattributes"
printf 'go 1.21\n\nuse ./packages/envoy\n' > "$root/go.work"
printf 'module github.com/sjawhar/envoy\n\ngo 1.21\n' > "$envoy/go.mod"
printf 'package buildversion\n\nvar commit string\n\nfunc Commit() string { return commit }\n' \
  > "$envoy/internal/buildversion/buildversion.go"
printf 'package nativeclient\n\nimport "github.com/sjawhar/envoy/internal/buildversion"\n\nfunc Build() string { return buildversion.Commit() }\n' \
  > "$envoy/nativeclient/nativeclient.go"
printf 'package dial\n\nimport "github.com/sjawhar/envoy/nativeclient"\n\nfunc Build() string { return nativeclient.Build() }\n' \
  > "$envoy/internal/dial/dial.go"
printf 'package main\n\nfunc main() {}\n' > "$envoy/cmd/plain/main.go"
# The stand-in status command: HEAD's commit as STABLE_LEGION_COMMIT; STATUS_CASE=fails fails as
# the real one fails without main's history, and STATUS_CASE=nokey prints no key of HEAD's commit.
cat > "$root/bazel/go/contract-order-status.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
case ${STATUS_CASE:-} in
  fails)
    echo 'daemon-contract-order.sh: refs/remotes/origin/main names no commit of this clone' >&2
    exit 1 ;;
  nokey) printf '%s\n' 'STABLE_DAEMON_CONTRACT_ORDER v1:' 'BUILD_HOST ci' 'BUILD_USER ci' ;;
  *) printf '%s\n' 'STABLE_DAEMON_CONTRACT_ORDER v1:' "STABLE_LEGION_COMMIT $(git rev-parse HEAD)" 'BUILD_HOST ci' ;;
esac
SH
git init -q -b main "$root"
git -C "$root" add -A
git -C "$root" commit -qm base
base=$(git -C "$root" rev-parse HEAD)

# rule <label> <class> [importpath=<path>|input=<label>|x_defs=<key>=<value>|configurable]...: one
# rule as its package's records hold it, with its importpath, its inputs and its x_defs' one entry,
# or with x_defs that a select() gives.
rule() {
  python3 - "$@" <<'PY'
import json
import sys

label, kind, *fields = sys.argv[1:]
attributes, inputs = [], []
for field in fields:
    name, _, value = field.partition("=")
    if name == "importpath":
        attributes.append({"name": "importpath", "stringValue": value})
    elif name == "input":
        inputs.append(value)
    elif name == "configurable":
        attributes.append({"name": "x_defs", "configurable": True})
    else:
        key, _, entry = value.partition("=")
        attributes.append({"name": "x_defs", "stringDictValue": [{"key": key, "value": entry}]})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes,
                                           "ruleInput": inputs}}))
PY
}

# The base's graph: nativeclient, dial and the plain command, whose go_binary reaches neither.
base_rules() {
  rule //packages/envoy/internal/buildversion:buildversion go_library importpath=github.com/sjawhar/envoy/internal/buildversion
  rule //packages/envoy/nativeclient:nativeclient go_library importpath=$native input=//packages/envoy/internal/buildversion:buildversion
  rule //packages/envoy/internal/dial:dial go_library importpath=github.com/sjawhar/envoy/internal/dial input=//packages/envoy/nativeclient:nativeclient
  rule //packages/envoy/cmd/plain:plain_lib go_library importpath=github.com/sjawhar/envoy/cmd/plain
  rule //packages/envoy/cmd/plain:plain go_binary input=//packages/envoy/cmd/plain:plain_lib
}

# new_case <name>: the base again, the case's rules file holding the base's graph.
new_case() {
  echo "$1"
  case_name=$1
  rules="$work/$1.rules"
  git -C "$root" reset -q --hard "$base"
  git -C "$root" clean -qfdx
  base_rules > "$rules"
}

# main_package <name> <import>: packages/envoy/cmd/<name>, a main package that imports <import>,
# and its go_library in the case's graph.
main_package() {
  mkdir -p "$envoy/cmd/$1"
  printf 'package main\n\nimport "%s"\n\nfunc main() { println(%s.Build()) }\n' "$2" "${2##*/}" \
    > "$envoy/cmd/$1/main.go"
  rule "//packages/envoy/cmd/$1:$1_lib" go_library "importpath=github.com/sjawhar/envoy/cmd/$1" \
    "input=//packages/${2#github.com/sjawhar/}:${2##*/}" >> "$rules"
}

# binary <name> [x_defs=<key>=<value>]: the go_binary of packages/envoy/cmd/<name>, as Gazelle
# writes it, embedding its go_library.
binary() {
  local name=$1
  shift
  rule "//packages/envoy/cmd/$name:$name" go_binary "input=//packages/envoy/cmd/$name:${name}_lib" "$@" >> "$rules"
}

# run [<argument>...]: commits the case's files and runs the check from the root, with the case's
# records file unless arguments are given; $status is its exit, $out what it printed, and $head
# the commit it names as HEAD's.
run() {
  git -C "$root" add -A
  git -C "$root" commit -qm "$case_name" --allow-empty
  [ $# -gt 0 ] || set -- "$rules"
  status=0
  out=$(cd "$root" && python3 .github/scripts/stamped_binaries.py "$@" 2>&1) || status=$?
  printf '%s\n' "$out" > "$work/$case_name.out"
  head=$(sed -n "s/^stamped_binaries: bazel\/go\/contract-order-status.sh prints HEAD's commit \([0-9a-f]\{40\}\) as .*/\1/p" <<<"$out")
}

errors() { grep -c '^::error::' <<<"$out" || true; }

# unstamped <name> <where>: the fault line of an unstamped build of packages/envoy/cmd/<name>.
unstamped() {
  echo "^::error::github.com/sjawhar/envoy/cmd/$1 (packages/envoy/cmd/$1) reaches $native, and its $2 is unstamped: go version -m shows no -X $stamp in its build information$"
}

new_case none
run
check "it exits 0" "$(is "$status" 0)"
check "it names the key that holds HEAD's commit" \
  "$(contains "$out" "^stamped_binaries: bazel/go/contract-order-status.sh prints HEAD's commit [0-9a-f]\{40\} as STABLE_LEGION_COMMIT$")"
check "it says it found no package" \
  "$(contains "$out" "^stamped_binaries: no Go main package of the modules go.work uses (packages/envoy) reaches $native, so there is no build of one to read$")"
check "it names no fault" "$(is "$(errors)" 0)"

new_case stamped
main_package one github.com/sjawhar/envoy/internal/dial
binary one "x_defs=$stamp={STABLE_LEGION_COMMIT}"
mkdir -p "$envoy/docker" "$envoy/scripts" "$envoy/testdata"
cat > "$envoy/docker/one.Dockerfile" <<'DOCKER'
FROM golang AS build
ARG LEGION_COMMIT=
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    -o /out/one ./cmd/one
DOCKER
# An unstamped build in a test harness and one under testdata, neither of which the check reads.
for unread in "$envoy/scripts/one.test.sh" "$envoy/testdata/one.sh"; do
  # shellcheck disable=SC2016 # the written script's own $1
  printf '#!/usr/bin/env bash\ngo build -o "%s" ./cmd/one\n' '$1' > "$unread"
done
# Two builds that keep no binary.
printf '#!/usr/bin/env bash\ngo build -o /dev/null ./...\ngo build ./cmd/one ./cmd/plain\n' \
  > "$envoy/scripts/fill.sh"
run
check "it exits 0" "$(is "$status" 0)"
check "it names the package, found through dial" \
  "$(contains "$out" "^stamped_binaries: github.com/sjawhar/envoy/cmd/one (packages/envoy/cmd/one) reaches $native; its builds:$")"
check "it names the go_binary as stamped" \
  "$(contains "$out" "^stamped_binaries:   go_binary //packages/envoy/cmd/one:one: carries $stamp$")"
check "it names the Dockerfile build by its first line, -trimpath and all, as stamped" \
  "$(contains "$out" "^stamped_binaries:   Dockerfile build at packages/envoy/docker/one.Dockerfile:5: carries $stamp$")"
check "it reads no test harness, no testdata and no build that keeps no binary: two builds" \
  "$(contains "$out" "^stamped_binaries: 1 Go main package(s) reach $native; the check read 2 build(s) of them$")"
check "it names no fault" "$(is "$(errors)" 0)"

new_case unstamped
main_package two "$native"
mkdir -p "$envoy/docker"
printf 'FROM golang AS build\nWORKDIR /src\nRUN CGO_ENABLED=0 go build -o /out/two ./cmd/two\n' \
  > "$envoy/docker/two.Dockerfile"
run
check "it exits 1" "$(is "$status" 1)"
check "it names the package and its unstamped Dockerfile build" \
  "$(contains "$out" "^::error::github.com/sjawhar/envoy/cmd/two (packages/envoy/cmd/two) reaches $native, and its Dockerfile build at packages/envoy/docker/two.Dockerfile:3 is unstamped: go version -m shows no -X $stamp in its build information$")"
check "it names one fault" "$(is "$(errors)" 1)"

new_case "two builds"
main_package three "$native"
mkdir -p "$envoy/docker" "$envoy/scripts"
cat > "$envoy/docker/three.Dockerfile" <<'DOCKER'
FROM golang AS build
ARG LEGION_COMMIT=
WORKDIR /src
RUN build="-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
    && CGO_ENABLED=0 go build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" -o /out/three ./cmd/three
DOCKER
# shellcheck disable=SC2016 # the script's own $0 and $1
printf '#!/usr/bin/env bash\nset -euo pipefail\n(cd "$(dirname "$0")/.." && go build -o "$1/three" ./cmd/three)\n' \
  > "$envoy/scripts/build-three.sh"
run
check "it exits 1" "$(is "$status" 1)"
check "it reads the Dockerfile build as stamped" \
  "$(contains "$out" "^stamped_binaries:   Dockerfile build at packages/envoy/docker/three.Dockerfile:4: carries $stamp$")"
check "it names the unstamped script build" \
  "$(contains "$out" "^::error::github.com/sjawhar/envoy/cmd/three (packages/envoy/cmd/three) reaches $native, and its script build at packages/envoy/scripts/build-three.sh:3 is unstamped: go version -m shows no -X $stamp in its build information$")"
check "it names one fault" "$(is "$(errors)" 1)"

new_case "implicit package"
main_package tstampimplicit "$native"
binary tstampimplicit "x_defs=$stamp={STABLE_LEGION_COMMIT}"
cat > "$envoy/cmd/tstampimplicit/build.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
go -C packages/envoy/cmd/tstampimplicit build -o "$OUT/tstampimplicit"
SH
run
check "an implicit package build exits 1" "$(is "$status" 1)"
check "it reads the implicit package's go_binary as stamped" \
  "$(contains "$out" '^stamped_binaries:.*go_binary //packages/envoy/cmd/tstampimplicit:tstampimplicit:.*carries '"$stamp")"
check "it names the unstamped implicit package script build" \
  "$(contains "$out" '^::error::github[.]com/sjawhar/envoy/cmd/tstampimplicit .*packages/envoy/cmd/tstampimplicit/build[.]sh:3.*unstamped')"
check "it reads both builds of the implicit package" \
  "$(contains "$out" '^stamped_binaries: 1 Go main package(s).* 2 build(s)')"
check "the implicit package has one fault" "$(is "$(errors)" 1)"

cat > "$envoy/cmd/tstampimplicit/build.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
go -C packages/envoy/cmd/tstampimplicit build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$(git rev-parse HEAD^)" -o "$OUT/tstampimplicit"
SH
run
check "a stamped implicit package build exits 0" "$(is "$status" 0)"
check "it substitutes HEAD for the implicit build's computed stamp" \
  "$(contains "$out" '^stamped_binaries:.*packages/envoy/cmd/tstampimplicit/build[.]sh:3:.*carries '"$stamp")"
check "the stamped implicit package has no fault" "$(is "$(errors)" 0)"

new_case "implicit working directory"
printf 'package main\n\nimport "%s"\n\nfunc main() { println(nativeclient.Build()) }\n' "$native" \
  > "$envoy/main.go"
rule //packages/envoy:envoy_lib go_library importpath=github.com/sjawhar/envoy \
  input=//packages/envoy/nativeclient:nativeclient >> "$rules"
rule //packages/envoy:envoy go_binary input=//packages/envoy:envoy_lib \
  "x_defs=$stamp={STABLE_LEGION_COMMIT}" >> "$rules"
mkdir -p "$envoy/scripts"
cat > "$envoy/scripts/build.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
go build -o "$OUT/envoy"
go run
SH
run
check "an implicit working-directory build exits 1" "$(is "$status" 1)"
check "it names the unstamped working-directory build" \
  "$(contains "$out" '^::error::github[.]com/sjawhar/envoy (packages/envoy).*packages/envoy/scripts/build[.]sh:3.*unstamped')"
check "it reads both working-directory builds and no package-less go run" \
  "$(contains "$out" '^stamped_binaries: 1 Go main package(s).* 2 build(s)')"
check "the working-directory build has one fault" "$(is "$(errors)" 1)"

new_case "no x_defs"
main_package four "$native"
binary four
mkdir -p "$envoy/scripts"
cat > "$envoy/scripts/build-four.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
commit=$(git rev-parse HEAD)
go build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$commit" -o "$1/four" ./cmd/four
SH
run
check "it exits 1" "$(is "$status" 1)"
check "it reads the script build as stamped" \
  "$(contains "$out" "^stamped_binaries:   script build at packages/envoy/scripts/build-four.sh:5: carries $stamp$")"
check "it names the go_binary with no x_defs" \
  "$(contains "$out" "^::error::github.com/sjawhar/envoy/cmd/four (packages/envoy/cmd/four) reaches $native, and its go_binary //packages/envoy/cmd/four:four is unstamped: its x_defs hold no entry for $stamp$")"
check "it names one fault" "$(is "$(errors)" 1)"

new_case "no build"
main_package five "$native"
run
check "it exits 1" "$(is "$status" 1)"
check "it names the package it finds no build of" \
  "$(contains "$out" "^::error::github.com/sjawhar/envoy/cmd/five (packages/envoy/cmd/five) reaches $native, and the check finds no build of it")"

new_case keys
main_package six "$native"
binary six "x_defs=$stamp={STABLE_DAEMON_CONTRACT_ORDER}"
rule //packages/envoy/cmd/six:six_named go_binary input=//packages/envoy/cmd/six:six_lib \
  "x_defs=$stamp=legion@{STABLE_LEGION_COMMIT}" >> "$rules"
rule //packages/envoy/cmd/six:six_selected go_binary input=//packages/envoy/cmd/six:six_lib configurable >> "$rules"
run
check "it exits 1" "$(is "$status" 1)"
check "it names the go_binary of another key, and the key that holds HEAD's commit" \
  "$(contains "$out" "^::error::.*, and its go_binary //packages/envoy/cmd/six:six is unstamped: its x_defs give $stamp the key STABLE_DAEMON_CONTRACT_ORDER, which bazel/go/contract-order-status.sh does not print as HEAD's commit (STABLE_LEGION_COMMIT it does)$")"
check "it names the go_binary whose value is more than one key" \
  "$(contains "$out" "^::error::.*, and its go_binary //packages/envoy/cmd/six:six_named is unstamped: its x_defs give $stamp the value 'legion@{STABLE_LEGION_COMMIT}', where the value must be exactly one key of bazel/go/contract-order-status.sh, written {KEY}$")"
check "it names the go_binary whose x_defs a select() gives" \
  "$(contains "$out" "^::error::.*, and its go_binary //packages/envoy/cmd/six:six_selected is unstamped: a select() gives its x_defs, which the check does not read: give $stamp outside any select()$")"
check "it names three faults" "$(is "$(errors)" 3)"

new_case commits
main_package seven "$native"
mkdir -p "$root/.github/workflows"
cat > "$root/.github/workflows/release.yaml" <<'YAML'
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: go -C packages/envoy build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${{ github.sha }}" -o out/seven ./cmd/seven
      - name: Build the pinned one
        working-directory: packages/envoy
        run: |
          go build \
            -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=0123456789abcdef0123456789abcdef01234567" \
            -o out/seven-pinned ./cmd/seven
YAML
run
check "it exits 1" "$(is "$status" 1)"
check "it reads the step that stamps \${{ github.sha }} as stamped" \
  "$(contains "$out" "^stamped_binaries:   workflow build at .github/workflows/release.yaml:6: carries $stamp$")"
check "it names the step that stamps another commit, and that commit" \
  "$(contains "$out" "^::error::.*, and its workflow build at .github/workflows/release.yaml:10 is unstamped: go version -m shows $stamp=0123456789abcdef0123456789abcdef01234567, not HEAD's commit $head$")"
check "it names one fault" "$(is "$(errors)" 1)"

new_case forms
main_package eight "$native"
mkdir -p "$root/deploy" "$root/scripts"
cat > "$root/deploy/eight.Dockerfile" <<'DOCKER'
FROM golang AS build
ARG LEGION_COMMIT=
RUN <<'SH'
set -eu
go -C /src/packages/envoy build -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" -o /out/eight ./cmd/eight
SH
FROM scratch
COPY --from=build /out/eight /eight
DOCKER
cat > "$root/scripts/install-eight.sh" <<'SH'
#!/usr/bin/env bash
env GOBIN="$PWD/bin" go install -ldflags "-X=github.com/sjawhar/envoy/internal/buildversion.commit=$(git rev-parse HEAD)" github.com/sjawhar/envoy/cmd/eight
commit=$(git rev-parse HEAD)
go run -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$commit" ./cmd/eight -ldflags its-own
SH
run
check "it exits 0" "$(is "$status" 0)"
check "it reads the heredoc's build from an absolute -C" \
  "$(contains "$out" "^stamped_binaries:   Dockerfile build at deploy/eight.Dockerfile:5: carries $stamp$")"
check "it reads the go install that names the import path" \
  "$(contains "$out" "^stamped_binaries:   script build at scripts/install-eight.sh:2: carries $stamp$")"
check "it reads the go run, and the words after its package as the program's" \
  "$(contains "$out" "^stamped_binaries:   script build at scripts/install-eight.sh:4: carries $stamp$")"
check "it names no fault" "$(is "$(errors)" 0)"

new_case "directory before the verb"
main_package nine "$native"
binary nine "x_defs=$stamp={STABLE_LEGION_COMMIT}"
mkdir -p "$root/scripts"
cat > "$root/scripts/build-nine.sh" <<'SH'
#!/usr/bin/env bash
go -C=packages/envoy/cmd/nine build -o "$OUT/nine-equals"
go --C packages/envoy/cmd/nine build -o "$OUT/nine-double"
go --C=packages/envoy build -o "$OUT/nine-double-equals" ./cmd/nine
SH
run
check "it exits 1" "$(is "$status" 1)"
check "it reads the go_binary beside them as stamped" \
  "$(contains "$out" "^stamped_binaries:   go_binary //packages/envoy/cmd/nine:nine: carries $stamp$")"
check "it reads go -C=dir build from its directory" \
  "$(contains "$out" "$(unstamped nine "script build at scripts/build-nine.sh:2")")"
check "it reads go --C dir build from its directory" \
  "$(contains "$out" "$(unstamped nine "script build at scripts/build-nine.sh:3")")"
check "it reads go --C=dir build's package from its directory" \
  "$(contains "$out" "$(unstamped nine "script build at scripts/build-nine.sh:4")")"
check "it reads the go_binary and the three builds" \
  "$(contains "$out" "^stamped_binaries: 1 Go main package(s) reach $native; the check read 4 build(s) of them$")"
check "it names three faults" "$(is "$(errors)" 3)"

new_case "directory after the verb"
main_package ten "$native"
binary ten "x_defs=$stamp={STABLE_LEGION_COMMIT}"
mkdir -p "$envoy/scripts" "$envoy/docker" "$root/.github/workflows"
cat > "$envoy/scripts/build-ten.sh" <<'SH'
#!/usr/bin/env bash
go build -C packages/envoy/cmd/ten -o "$OUT/ten"
go build -C=packages/envoy/cmd/ten -o "$OUT/ten-equals"
go build --C packages/envoy ./cmd/ten
go run -C packages/envoy ./cmd/ten
go build -C packages/envoy -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$(git rev-parse HEAD)" -o "$OUT/ten-stamped" ./cmd/ten
go build -C "$ENVOY_DIR" -o "$OUT/ten-variable" ./cmd/ten
SH
printf 'FROM golang AS build\nRUN go build --C /src/packages/envoy -o /out/ten ./cmd/ten\n' \
  > "$envoy/docker/ten.Dockerfile"
cat > "$root/.github/workflows/ten.yaml" <<'YAML'
on: push
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: go install --C=packages/envoy ./cmd/ten
YAML
run
check "it exits 1" "$(is "$status" 1)"
check "it reads the go_binary beside them as stamped" \
  "$(contains "$out" "^stamped_binaries:   go_binary //packages/envoy/cmd/ten:ten: carries $stamp$")"
check "it reads go build -C dir with no package from its directory" \
  "$(contains "$out" "$(unstamped ten "script build at packages/envoy/scripts/build-ten.sh:2")")"
check "it reads go build -C=dir from its directory" \
  "$(contains "$out" "$(unstamped ten "script build at packages/envoy/scripts/build-ten.sh:3")")"
check "it reads go build --C dir of one package with no -o as a build that keeps its binary" \
  "$(contains "$out" "$(unstamped ten "script build at packages/envoy/scripts/build-ten.sh:4")")"
check "it reads go run -C dir's package, the word after the directory" \
  "$(contains "$out" "$(unstamped ten "script build at packages/envoy/scripts/build-ten.sh:5")")"
check "it builds go build -C dir with the command's flags and not -C, so the stamp carries" \
  "$(contains "$out" "^stamped_binaries:   script build at packages/envoy/scripts/build-ten.sh:6: carries $stamp$")"
check "it reads a Dockerfile's go build --C from its absolute directory" \
  "$(contains "$out" "$(unstamped ten "Dockerfile build at packages/envoy/docker/ten.Dockerfile:2")")"
check "it reads go build -C \$dir's package from the file's module, the directory being a variable" \
  "$(contains "$out" "$(unstamped ten "script build at packages/envoy/scripts/build-ten.sh:7")")"
check "it reads a workflow's go install --C=dir from its directory" \
  "$(contains "$out" "$(unstamped ten "workflow build at .github/workflows/ten.yaml:6")")"
check "it reads the go_binary and the eight builds" \
  "$(contains "$out" "^stamped_binaries: 1 Go main package(s) reach $native; the check read 9 build(s) of them$")"
check "it names seven faults" "$(is "$(errors)" 7)"

new_case "go by path and in exec form"
main_package eleven "$native"
binary eleven "x_defs=$stamp={STABLE_LEGION_COMMIT}"
mkdir -p "$envoy/scripts" "$envoy/docker"
cat > "$envoy/docker/eleven.Dockerfile" <<'DOCKER'
FROM golang AS build
RUN ["go","build","-C","/src/packages/envoy","-o","/out/eleven","./cmd/eleven"]
DOCKER
cat > "$envoy/scripts/build-eleven.sh" <<'SH'
#!/usr/bin/env bash
/usr/local/go/bin/go build -o "$1/eleven" ./cmd/eleven
SH
run
check "it exits 1" "$(is "$status" 1)"
check "it reads the go_binary beside them as stamped" \
  "$(contains "$out" "^stamped_binaries:   go_binary //packages/envoy/cmd/eleven:eleven: carries $stamp$")"
check "it reads a Dockerfile's exec-form RUN from its absolute -C" \
  "$(contains "$out" "$(unstamped eleven "Dockerfile build at packages/envoy/docker/eleven.Dockerfile:2")")"
check "it reads a script's build that runs go by its absolute path" \
  "$(contains "$out" "$(unstamped eleven "script build at packages/envoy/scripts/build-eleven.sh:2")")"
check "it reads the go_binary and the two builds" \
  "$(contains "$out" "^stamped_binaries: 1 Go main package(s) reach $native; the check read 3 build(s) of them$")"
check "it names two faults" "$(is "$(errors)" 2)"

new_case status
run
STATUS_CASE=fails run
check "a failed status command: it exits 1" "$(is "$status" 1)"
check "a failed status command: it names the command and its error" \
  "$(contains "$out" "^::error::bazel/go/contract-order-status.sh, the repository's one workspace status command, gives no key for a go_binary to carry: .*failed (exit 1): daemon-contract-order.sh: refs/remotes/origin/main names no commit of this clone$")"
STATUS_CASE=nokey run
check "a status command with no key of HEAD's commit: it exits 1" "$(is "$status" 1)"
check "a status command with no key of HEAD's commit: it says so" \
  "$(contains "$out" "^::error::bazel/go/contract-order-status.sh, the repository's one workspace status command, prints no key whose value is HEAD's commit [0-9a-f]\{40\}, so no go_binary can carry the commit it is built from: print one$")"

new_case records
run "$work/missing.rules"
check "it exits 1" "$(is "$status" 1)"
check "it names the records file it cannot read" \
  "$(contains "$out" "^::error::the build graph cannot be read, so no go_binary is: $work/missing.rules: No such file or directory$")"

new_case usage
run --rules "$rules"
check "an option: it exits 2" "$(is "$status" 2)"
check "an option: it prints its usage" "$(contains "$out" '^usage: stamped_binaries.py RECORDS\.\.\.$')"
status=0
out=$(cd "$root" && python3 .github/scripts/stamped_binaries.py 2>&1) || status=$?
check "no records file: it exits 2" "$(is "$status" 2)"
check "no records file: it prints its usage" "$(contains "$out" '^usage: stamped_binaries.py RECORDS\.\.\.$')"

summary "stamped_binaries.py reads the stamp of every build of each main package that reaches nativeclient: each Bazel go_binary's x_defs key against the status command's key for HEAD's commit, and each script, Dockerfile or workflow build by building it and reading go version -m"
