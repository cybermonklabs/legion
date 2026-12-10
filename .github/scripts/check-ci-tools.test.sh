#!/usr/bin/env bash
# Exercise the real model installer, its verified Conftest prerequisite and release pairing, and
# the manifest gate's Bazel pin rule over a fixture tree of its own.
# Disposable local archives and warm model files keep every case off the network.
# Requires Bash, GNU coreutils/find, jq, jv, Conftest and the installer's prerequisites.
# Run from anywhere: bash .github/scripts/check-ci-tools.test.sh
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
for tool in conftest jv jq find cp tar sha256sum; do
  command -v "$tool" > /dev/null || { echo "FAIL: prepare $tool before running this harness" >&2; exit 1; }
done
model_tools=.github/actions/install-model-tools
TOOL=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

# Six independent base rows keep installer mutation indices stable.
baseline="$work/baseline"
mkdir -p "$baseline/.github"
jq -n --arg digest "$TOOL" '{
  registry:"ghcr.io/example/fixture/ci",
  tools:[range(6) as $i | {
    name:("fixture-" + ($i|tostring)), version:"1.0.0", digest:$digest,
    digest_of:"the release tarball, whole", primary_source:"github-release",
    primary:"https://github.com/example/tool/releases/download/v1.0.0/tool.tar.gz",
    primary_digest:"", primary_digest_of:"", primary_member:"",
    second_source:"ghcr-mirror", max_time:60,
    mirror_from:"https://github.com/example/tool/releases/download/v1.0.0/tool.tar.gz",
    mirror_member:""
  }]
}' > "$baseline/.github/ci-tools.yaml"

fixture() {
  local root="$work/$1"
  [[ ! -e $root ]] || { echo "duplicate fixture $1" >&2; return 1; }
  mkdir -p "$root/.github/scripts" "$root/rules/conftest" "$root/bin"
  ln -s "$repo_root/rules/conftest/quint-pairing" "$root/rules/conftest/quint-pairing"
  cp -R -- "$baseline/." "$root"
  printf '%s\n' "$root"
}
change() {
  local root=$1 filter=$2
  jq "$filter" "$root/.github/ci-tools.yaml" > "$root/manifest.changed"
  mv "$root/manifest.changed" "$root/.github/ci-tools.yaml"
}
holds() { grep -Fq -- "$2" <<< "$1" && echo true || echo false; }
quint_fixture() {
  local root
  root=$(fixture "$1")
  change "$root" '.tools += [(.tools[0] + {name:"quint",version:"0.35.0",primary:"",mirror_from:"https://github.com/example/quint/releases/download/v0.35.0/a",pairing_read_from:"0.35.0",evaluator_version:"0.8.0",apalache_version:"0.62.4"}), (.tools[0] + {name:"quint-aarch64",version:"0.35.0",primary:"",mirror_from:"https://github.com/example/quint/releases/download/v0.35.0/b",pairing_read_from:"0.35.0",evaluator_version:"0.8.0",apalache_version:"0.62.4"}), (.tools[0] + {name:"quint-evaluator",version:"0.8.0",primary:"",mirror_from:"https://github.com/example/evaluator/releases/download/v0.8.0/a"}), (.tools[0] + {name:"quint-evaluator-aarch64",version:"0.8.0",primary:"",mirror_from:"https://github.com/example/evaluator/releases/download/v0.8.0/b"}), (.tools[0] + {name:"apalache",version:"0.62.4",primary:"",mirror_from:"https://github.com/example/apalache/releases/download/v0.62.4/a"})]'
  printf '%s\n' "$root"
}
pairing_faults=(
  'version|.tools[6].version="999.0.0"|pairing_read_from pins 0.35.0'
  'evaluator|.tools[8].version="999.0.0"|evaluator_version pins 0.8.0'
  'apalache|.tools[10].version="999.0.0"|apalache_version pins 0.62.4'
  "arm|.tools[9].version=\"999.0.0\"|quint-aarch64 row's evaluator_version pins 0.8.0"
  'missing|del(.tools[9])|row is missing'
  'bad-release|.tools[6].pairing_read_from="bad"|must be a release version'
  'duplicate|.tools += [.tools[6]]|also the name'
)
real_conftest=$(command -v conftest)
denial_report='[{"namespace":"ci_tools.pairing","successes":4,"failures":[{"msg":"forged denial"}]}]'

# The installer cases: the healthy real policy first, then independent prerequisite and policy
# failures.
installer_fixture() {
  local root
  root=$(quint_fixture "$1")
  ln -s "$script_dir/ci-tools.sh" "$root/.github/scripts/ci-tools.sh"
  mkdir -p "$root/$model_tools"
  ln -s "$repo_root/$model_tools/install.sh" "$root/$model_tools/install.sh"
  ln -s "$repo_root/$model_tools/prepare-conftest.sh" "$root/$model_tools/prepare-conftest.sh"
  printf '#!/bin/sh\necho unexpected-model-download >&2\nexit 99\n' > "$root/bin/curl"
  chmod +x "$root/bin/curl"
  printf '%s\n' "$root"
}
warm_installer() {
  local root=$1 quint="$1/tools/quint-0.35.0" evaluator="$1/tools/quint-home/rust-evaluator-v0.8.0" name
  mkdir -p "$quint" "$evaluator"
  touch "$quint/quint" "$evaluator/quint_evaluator"
  chmod 755 "$quint/quint" "$evaluator/quint_evaluator"
  for name in quint quint-aarch64; do printf '%s\n' "$TOOL" > "$quint/.ci-tools-$name"; done
  for name in quint-evaluator quint-evaluator-aarch64; do printf '%s\n' "$TOOL" > "$evaluator/.ci-tools-$name"; done
  printf 'QUINT=%s/quint\nQUINT_VERSION=0.35.0\nQUINT_HOME=%s/tools/quint-home\nQUINT_EVALUATOR_VERSION=0.8.0\n' \
    "$quint" "$root" > "$root/expected"
}
run_installer() {
  local root=$1 executable=$2 target=$3
  status=0
  out=$(cd "$work" && env CI_TOOLS_CONFTEST="$executable" PATH="$root/bin:$PATH" \
    bash "$root/$model_tools/install.sh" "$target" 2> "$root/stderr") || status=$?
  err=$(< "$root/stderr")
}
installer_refuses() {
  local root=$1 executable=$2 label=$3 expected=$4
  run_installer "$root" "$executable" "$root/not-installed"
  check "$label refuses" "$(is "$status" 1)"
  check "$label keeps stdout empty" "$(is "$out" '')"
  check "$label names its cause" "$(holds "$err" "$expected")"
  check "$label creates no model target" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"
  check "$label makes no model download" "$(is "$(holds "$err" unexpected-model-download)" false)"
}

echo 'case: verified preparation, warm reuse and caller-relative destination'
root=$(installer_fixture installer-green)
warm_installer "$root"
mkdir "$root/archive"
cp "$real_conftest" "$root/archive/conftest"
tar -czf "$root/conftest.tar.gz" -C "$root/archive" conftest
archive_digest=$(sha256sum "$root/conftest.tar.gz"); archive_digest=${archive_digest%% *}
change "$root" ".tools += [(.tools[0] + {name:\"conftest\",digest:\"$archive_digest\"}), (.tools[0] + {name:\"conftest-aarch64\",digest:\"$archive_digest\"})]"
cat > "$root/bin/curl" <<'BASH'
#!/usr/bin/env bash
while [[ $# -gt 0 ]]; do
  if [[ $1 == -o ]]; then cp "$CONFTEST_ARCHIVE" "$2"; exit; fi
  shift
done
exit 99
BASH
chmod 755 "$root/bin/curl"
prepared=$(CONFTEST_ARCHIVE="$root/conftest.tar.gz" PATH="$root/bin:$PATH" \
  bash "$root/$model_tools/prepare-conftest.sh" "$root/private cache" 2> "$root/preparation.stderr")
check 'preparation returns one absolute executable path with spaces' "$(is "$([[ $prepared == "$root/private cache/"* && -x $prepared ]] && echo yes || echo no)" yes)"
check 'preparation sends the verified source record to stderr' "$(holds "$(< "$root/preparation.stderr")" 'served the bytes, sha256')"
run_installer "$root" "$prepared" "$root/tools"
check 'prepared real policy accepts warm model tools' "$(is "$status" 0)"
check 'prepared installer preserves exact ordered assignments' "$(is "$out" "$(< "$root/expected")")"
# A changed executable is never a cache hit: re-derive it from the reverified archive.
printf 'corrupt executable\n' > "$prepared"
printf '#!/bin/sh\necho unexpected-model-download >&2\nexit 99\n' > "$root/bin/curl"
again=$(PATH="$root/bin:$PATH" bash "$root/$model_tools/prepare-conftest.sh" "$root/private cache" 2> "$root/reuse.stderr")
check 'warm preparation rechecks its archive' "$(holds "$(< "$root/reuse.stderr")" 'verified-cache served the bytes, sha256')"
check 'warm preparation restores the exact executable bytes' "$(is "$(cmp -s "$real_conftest" "$again" && echo yes || echo no)" yes)"
run_installer "$root" "$again" "${root#"$work/"}"/tools
check 'native root subshell keeps caller-relative target resolution' "$(is "$status" 0)"
installer_refuses "$root" '' 'missing prepared prerequisite' 'CI_TOOLS_CONFTEST'
printf '#!/bin/sh\nexit 23\n' > "$prepared"
installer_refuses "$root" "$prepared" 'corrupt prepared engine' 'evaluation failed'
printf 'corrupt archive\n' > "$prepared.tar.gz"
status=0
out=$(PATH="$root/bin:$PATH" bash "$root/$model_tools/prepare-conftest.sh" "$root/private cache" 2> "$root/preparation.stderr") || status=$?
check 'corrupt cached prerequisite refuses preparation' "$(is "$status" 1)"
check 'corrupt preparation keeps stdout empty' "$(is "$out" '')"
check 'corrupt preparation names integrity rather than pairing' "$(holds "$(< "$root/preparation.stderr")" 'not the pinned ones')"
check 'corrupt preparation never tries another source' "$(is "$(holds "$(< "$root/preparation.stderr")" unexpected-model-download)" false)"
# Concurrent first use of a fresh prerequisite cache and no-overwrite publication refusals.
cat > "$root/bin/curl" <<'BASH'
#!/usr/bin/env bash
if [[ -n ${CONFTEST_BARRIER:-} ]]; then
  : > "$CONFTEST_BARRIER/$$"
  for _ in $(seq 200); do
    if [[ $(find "$CONFTEST_BARRIER" -mindepth 1 -maxdepth 1 | wc -l) -ge 2 ]]; then break; fi
    sleep 0.05
  done
  [[ $(find "$CONFTEST_BARRIER" -mindepth 1 -maxdepth 1 | wc -l) -ge 2 ]] || exit 99
fi
case ${CONFTEST_RACE_PLANT:-} in
  corrupt) printf 'corrupt concurrent entry\n' > "$CONFTEST_ARCHIVE_TARGET" ;;
  symlink) ln -s -- "$CONFTEST_ARCHIVE" "$CONFTEST_ARCHIVE_TARGET" ;;
  directory) mkdir -- "$CONFTEST_ARCHIVE_TARGET" ;;
esac
while [[ $# -gt 0 ]]; do
  if [[ $1 == -o ]]; then cp "$CONFTEST_ARCHIVE" "$2"; exit; fi
  shift
done
exit 99
BASH
chmod 755 "$root/bin/curl"
conftest_name=${prepared##*/}
race_cache="$root/concurrent cache"
mkdir -p "$root/race-barrier"
CONFTEST_ARCHIVE="$root/conftest.tar.gz" CONFTEST_BARRIER="$root/race-barrier" PATH="$root/bin:$PATH" \
  bash "$root/$model_tools/prepare-conftest.sh" "$race_cache" > "$root/race-a.out" 2> "$root/race-a.err" &
race_a_pid=$!
CONFTEST_ARCHIVE="$root/conftest.tar.gz" CONFTEST_BARRIER="$root/race-barrier" PATH="$root/bin:$PATH" \
  bash "$root/$model_tools/prepare-conftest.sh" "$race_cache" > "$root/race-b.out" 2> "$root/race-b.err" &
race_b_pid=$!
race_a_status=0
race_b_status=0
wait "$race_a_pid" || race_a_status=$?
wait "$race_b_pid" || race_b_status=$?
race_exec="$race_cache/$conftest_name"
check 'concurrent first use succeeds for both callers' "$(is "$race_a_status:$race_b_status" '0:0')"
check 'concurrent callers both print the one absolute executable path' \
  "$(is "$(< "$root/race-a.out")|$(< "$root/race-b.out")" "$race_exec|$race_exec")"
check 'concurrent callers both record verified bytes on stderr' \
  "$(is "$(holds "$(< "$root/race-a.err")" 'served the bytes, sha256'):$(holds "$(< "$root/race-b.err")" 'served the bytes, sha256')" 'true:true')"
check 'concurrent first use caches the regular verified archive' \
  "$(is "$([[ -f "$race_exec.tar.gz" && ! -L "$race_exec.tar.gz" ]] && cmp -s -- "$root/conftest.tar.gz" "$race_exec.tar.gz" && echo yes || echo no)" yes)"
check 'concurrent first use publishes the verified executable bytes' \
  "$(is "$(cmp -s -- "$real_conftest" "$race_exec" && echo yes || echo no)" yes)"
check 'concurrent first use leaves no staging directories' \
  "$(is "$(find "$race_cache" -maxdepth 1 -name '.prepare.*')" '')"
for kind in corrupt symlink directory; do
  plant_cache="$root/race-$kind"
  plant_target="$plant_cache/$conftest_name.tar.gz"
  status=0
  out=$(CONFTEST_ARCHIVE="$root/conftest.tar.gz" CONFTEST_RACE_PLANT="$kind" \
    CONFTEST_ARCHIVE_TARGET="$plant_target" PATH="$root/bin:$PATH" \
    bash "$root/$model_tools/prepare-conftest.sh" "$plant_cache" 2> "$root/race-$kind.err") || status=$?
  check "concurrent $kind archive entry refuses preparation" "$(is "$status" 1)"
  check "concurrent $kind refusal keeps stdout empty" "$(is "$out" '')"
  check "concurrent $kind refusal names publication failure" \
    "$(holds "$(< "$root/race-$kind.err")" 'could not publish the verified Conftest archive')"
  case $kind in
    corrupt) check 'concurrent corrupt entry is not overwritten' "$(is "$(< "$plant_target")" 'corrupt concurrent entry')" ;;
    symlink) check 'concurrent symlink entry is not overwritten' "$(is "$([[ -L $plant_target ]] && echo yes || echo no)" yes)" ;;
    directory) check 'concurrent directory entry is not overwritten' "$(is "$([[ -d $plant_target && ! -L $plant_target ]] && echo yes || echo no)" yes)" ;;
  esac
  check "concurrent $kind refusal leaves no staging directories" \
    "$(is "$(find "$plant_cache" -maxdepth 1 -name '.prepare.*')" '')"
done
mkdir -p "$root/fail-ln"
printf '#!/bin/sh\necho "ln: simulated link failure" >&2\nexit 1\n' > "$root/fail-ln/ln"
chmod 755 "$root/fail-ln/ln"
fail_ln_cache="$root/race-fail-ln"
status=0
out=$(CONFTEST_ARCHIVE="$root/conftest.tar.gz" PATH="$root/fail-ln:$root/bin:$PATH" \
  bash "$root/$model_tools/prepare-conftest.sh" "$fail_ln_cache" 2> "$root/race-fail-ln.err") || status=$?
check 'other archive link failure refuses preparation' "$(is "$status" 1)"
check 'other archive link failure keeps stdout empty' "$(is "$out" '')"
check 'other archive link failure preserves ln stderr and refusal' \
  "$(is "$(holds "$(< "$root/race-fail-ln.err")" 'simulated link failure'):$(holds "$(< "$root/race-fail-ln.err")" 'could not publish the verified Conftest archive')" 'true:true')"
check 'other archive link failure leaves no archive or staging directories' \
  "$(is "$([[ -e "$fail_ln_cache/$conftest_name.tar.gz" || -L "$fail_ln_cache/$conftest_name.tar.gz" ]] && echo present || echo absent)|$(find "$fail_ln_cache" -maxdepth 1 -name '.prepare.*')" 'absent|')"
printf '#!/bin/sh\necho unexpected-model-download >&2\nexit 99\n' > "$root/bin/curl"
chmod 755 "$root/bin/curl"

for spec in "${pairing_faults[@]}"; do
  IFS='|' read -r label filter expected <<< "$spec"
  root=$(installer_fixture "installer-$label")
  change "$root" "$filter"
  installer_refuses "$root" "$real_conftest" "native installer $label pairing" "$expected"
done
root=$(installer_fixture installer-native-type)
change "$root" '.tools[6].evaluator_version=8'
installer_refuses "$root" "$real_conftest" 'native pairing string type' 'must be a release version'
root=$(installer_fixture installer-manifest-read)
rm "$root/.github/ci-tools.yaml"
installer_refuses "$root" "$real_conftest" 'manifest read failure' 'evaluation failed'
for kind in missing empty wrong builtin; do
  root=$(installer_fixture "installer-policy-$kind")
  rm "$root/rules/conftest/quint-pairing"
  if [[ $kind != missing ]]; then
    mkdir "$root/rules/conftest/quint-pairing"
    case $kind in
      empty) printf 'package ci_tools.pairing\n' > "$root/rules/conftest/quint-pairing/pairing.rego" ;;
      wrong) printf 'package other\nimport rego.v1\ndeny contains "x" if false\n' > "$root/rules/conftest/quint-pairing/pairing.rego" ;;
      builtin) printf 'package ci_tools.pairing\nimport rego.v1\ndeny contains x if x := to_number("not-a-number")\n' > "$root/rules/conftest/quint-pairing/pairing.rego" ;;
    esac
  fi
  installer_refuses "$root" "$real_conftest" "$kind installer policy" 'evaluation failed'
done
for kind in malformed zero namespace failed status-one-empty status-zero-denial denial stderr null-arrays \
  false-failures false-warnings false-exceptions type-failures type-warnings type-exceptions \
  bad-message counter-string counter-negative counter-fraction; do
  root=$(installer_fixture "installer-report-$kind")
  {
    printf '#!/usr/bin/env bash\n'
    case $kind in
      malformed) printf 'echo not-json\n' ;;
      zero) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":0}]'\''\n' ;;
      namespace) printf 'echo '\''[{"namespace":"wrong","successes":4}]'\''\n' ;;
      failed) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":4}]'\''\nexit 7\n' ;;
      status-one-empty) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":4}]'\''\nexit 1\n' ;;
      status-zero-denial) printf 'echo %q\n' "$denial_report" ;;
      denial) printf 'echo %q\nexit 1\n' "$denial_report" ;;
      null-arrays) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":1,"failures":null,"warnings":null,"exceptions":null}]'\''\n' ;;
      false-*) printf 'echo %q\n' "[{\"namespace\":\"ci_tools.pairing\",\"successes\":1,\"${kind#false-}\":false}]" ;;
      type-*) printf 'echo %q\n' "[{\"namespace\":\"ci_tools.pairing\",\"successes\":1,\"${kind#type-}\":{}}]" ;;
      bad-message) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":1,"failures":[{"msg":false}]}]'\''\n' ;;
      counter-string) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":"1"}]'\''\n' ;;
      counter-negative) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":-1}]'\''\n' ;;
      counter-fraction) printf 'echo '\''[{"namespace":"ci_tools.pairing","successes":0.5}]'\''\n' ;;
      stderr) printf 'echo "successful engine diagnostic" >&2\nexec %q "$@"\n' "$real_conftest" ;;
    esac
  } > "$root/bin/conftest"
  chmod 755 "$root/bin/conftest"
  if [[ $kind == stderr || $kind == null-arrays ]]; then
    warm_installer "$root"
    run_installer "$root" "$root/bin/conftest" "$root/tools"
    check "$kind valid report does not deny installation" "$(is "$status" 0)"
    [[ $kind != stderr ]] || check 'successful policy diagnostics stay on stderr' "$(holds "$err" 'successful engine diagnostic')"
    check "$kind valid report leaves assignments unchanged" "$(is "$out" "$(< "$root/expected")")"
  elif [[ $kind == denial ]]; then
    installer_refuses "$root" "$root/bin/conftest" 'status 1 installer denial' 'release pairing denied'
    check 'status 1 installer denial is no evaluation failure' "$(is "$(holds "$err" 'evaluation failed')" false)"
  else
    installer_refuses "$root" "$root/bin/conftest" "$kind installer report" 'evaluation failed'
  fi
done

echo 'case: installer prerequisites and non-Linux refusal'
for kind in prerequisites non-linux; do
  root="$work/installer-$kind"
  mkdir -p "$root/bin" "$root/$model_tools" "$root/.github/scripts"
  ln -s "$repo_root/$model_tools/install.sh" "$root/$model_tools/install.sh"
  printf 'echo sourced-too-early >&2\nreturn 99\n' > "$root/.github/scripts/ci-tools.sh"
  if [[ $kind == non-linux ]]; then os=Darwin; else os=Linux; fi
  printf '#!/bin/sh\nprintf "%%s\\n" %q\n' "$os" > "$root/bin/uname"
  chmod +x "$root/bin/uname"
  if [[ $kind == prerequisites ]]; then
    ln -s "$(command -v tar)" "$root/bin/tar"
    expected='missing prerequisites: curl sha256sum jq'
  else expected='Linux is required'; fi
  status=0
  out=$(env PATH="$root/bin" "$BASH" "$root/$model_tools/install.sh" "$root/not-installed" 2>&1) || status=$?
  check "installer $kind refuses at its own stage" "$(is "$status" 1)"
  check "installer $kind diagnostic" "$(holds "$out" "$expected")"
  check "installer $kind creates no destination" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"
done

# The manifest gate (check-ci-tools.sh) over a fixture tree: the gate's own scripts, schema and
# policies, a manifest of made-up rows, .bazelversion, and the other pins it requires. A Bazel
# pin is both the bazel rows' version and .bazelversion, which setup-bazel holds equal before
# installing anything.
gate_row() {
  printf '  - name: %s\n    version: %s\n    digest: %s\n    digest_of: the release binary, whole\n' "$1" "$2" "$TOOL"
  printf '    primary_source: github-release\n    primary: https://github.com/example/%s/releases/download/%s/%s\n' "$3" "$2" "$4"
  printf '    primary_digest: ""\n    primary_digest_of: ""\n    primary_member: ""\n    second_source: ghcr-mirror\n    max_time: 60\n'
  printf '    mirror_from: https://github.com/example/%s/releases/download/%s/%s\n    mirror_member: ""\n\n' "$3" "$2" "$4"
}
gate_fixture() {
  local root="$work/$1" name
  mkdir -p "$root/.github/scripts" "$root/rules/conftest" "$root/packages/daemon/docker" \
    "$root/packages/envoy/infra/internal/pulumitest"
  for name in check-ci-tools.sh ci-tools.sh ci-tools-inputs.sh repo-paths.sh; do
    ln -s "$script_dir/$name" "$root/.github/scripts/$name"
  done
  ln -s "$repo_root/.github/ci-tools.schema.json" "$root/.github/ci-tools.schema.json"
  ln -s "$repo_root/rules/conftest/ci-tools" "$root/rules/conftest/ci-tools"
  ln -s "$repo_root/rules/conftest/quint-pairing" "$root/rules/conftest/quint-pairing"
  { printf 'registry: ghcr.io/example/fixture/ci\ntools:\n'
    gate_row bazel 1.0.0 bazel bazel-1.0.0-linux-x86_64
    gate_row bazel-aarch64 1.0.0 bazel bazel-1.0.0-linux-arm64; } > "$root/.github/ci-tools.yaml"
  printf '1.0.0\n' > "$root/.bazelversion"
  printf '1.0.0\n' > "$root/.bun-version"
  printf 'FROM scratch\n' > "$root/packages/daemon/docker/worker.Dockerfile"
  printf 'package pulumitest\n\nconst DockerPluginVersion = "1.0.0"\n' > "$root/packages/envoy/infra/internal/pulumitest/pulumitest.go"
  printf '%s\n' "$root"
}
run_gate() {
  status=0
  out=$(bash "$1/.github/scripts/check-ci-tools.sh" 2>&1) || status=$?
}

echo 'case: the manifest gate holds the bazel rows to .bazelversion'
root=$(gate_fixture gate-bazel-agrees)
run_gate "$root"
check 'bazel rows at the pinned version pass' "$(is "$status" 0)"
check 'the gate counts both bazel rows' "$(holds "$out" '.github/ci-tools.yaml holds 2 row(s), each agreeing with the pin that installs it')"
root=$(gate_fixture gate-bazel-empty-file)
: > "$root/.bazelversion"
run_gate "$root"
check 'an empty .bazelversion fails' "$(is "$status" 1)"
check 'an empty .bazelversion names the file and the row that carries its version' \
  "$(holds "$out" '.bazelversion: this file pins no Bazel version, and the bazel row of .github/ci-tools.yaml carries the version it pins')"
root=$(gate_fixture gate-bazel-version)
printf '2.0.0\n' > "$root/.bazelversion"
run_gate "$root"
check 'a bazel row at another version fails' "$(is "$status" 1)"
check 'the mismatch names both values and setup-bazel refusing it' \
  "$(holds "$out" "the bazel row's version is 1.0.0 and .bazelversion pins 2.0.0. .github/actions/setup-bazel refuses that mismatch before installing anything")"
root=$(gate_fixture gate-bazel-no-row)
{ printf 'registry: ghcr.io/example/fixture/ci\ntools:\n'; gate_row crane 1.0.0 crane crane-linux-x86_64; } > "$root/.github/ci-tools.yaml"
run_gate "$root"
check 'a .bazelversion with no bazel row fails' "$(is "$status" 1)"
check 'the missing row names setup-bazel, which cannot install the pin' \
  "$(holds "$out" '.bazelversion: this file pins Bazel 1.0.0 and .github/ci-tools.yaml holds no bazel row, so .github/actions/setup-bazel cannot install it')"

summary "model installer, Conftest prerequisite and the manifest gate's Bazel pin"
