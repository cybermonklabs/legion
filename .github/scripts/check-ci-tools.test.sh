#!/usr/bin/env bash
# Run the real native gate on disposable trees. Semantic faults first pass jv, so a parser
# refusal cannot stand in for a source, member, pin, scan or pairing refusal.
# Native unit fixtures cover identity/type permutations and all 26 measured URL guards.
# The preparation hook changes raw streams before validation, never a removed collector.
# No case downloads anything from the network. Installer controls reuse the same native
# pairing fixtures and prepare the real Conftest bytes through a disposable local source.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
for tool in jv conftest jq base64 find python3; do
  command -v "$tool" > /dev/null || { echo "FAIL: prepare $tool before running this harness" >&2; exit 1; }
done
native_fixture="$repo_root/rules/conftest/ci-tools/fixtures.json"
model_tools=.github/actions/install-model-tools
TOOL=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
SOLO=2222222222222222222222222222222222222222222222222222222222222222
SOLO_URL=https://github.com/example/solo/releases/download/v2.2.2/solo.tar.gz
UNNAMED=https://github.com/other/thing/releases/download/v3.0.0/thing.tar.gz

# Extract immutable native seeds once; each fixture receives independent copies to mutate.
baseline="$work/baseline"
mkdir -p "$baseline/.github" "$baseline/packages/daemon/docker" \
  "$baseline/packages/envoy/infra/internal/pulumitest"
jq '.ci_tools_fixture.manifest | del(.no_second_source)' "$native_fixture" > "$baseline/.github/ci-tools.yaml"
jq -r '.ci_tools_fixture.text["packages/daemon/docker/worker.Dockerfile"]' "$native_fixture" > "$baseline/packages/daemon/docker/worker.Dockerfile"
jq -r '.ci_tools_fixture.text["packages/envoy/infra/internal/pulumitest/pulumitest.go"]' "$native_fixture" > "$baseline/packages/envoy/infra/internal/pulumitest/pulumitest.go"

fixture() {
  local root="$work/$1"
  [[ ! -e $root ]] || { echo "duplicate fixture $1" >&2; return 1; }
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/actions/install-tool" \
    "$root/rules/conftest" "$root/bin"
  ln -s "$script_dir/check-ci-tools.sh" "$root/.github/scripts/check-ci-tools.sh"
  ln -s "$script_dir/ci-tools-inputs.sh" "$root/.github/scripts/ci-tools-inputs.sh"
  ln -s "$script_dir/repo-paths.sh" "$root/.github/scripts/repo-paths.sh"
  ln -s "$repo_root/.github/ci-tools.schema.json" "$root/.github/ci-tools.schema.json"
  ln -s "$repo_root/rules/conftest/ci-tools" "$root/rules/conftest/ci-tools"
  ln -s "$repo_root/rules/conftest/quint-pairing" "$root/rules/conftest/quint-pairing"
  cp -R -- "$baseline/." "$root"
  printf '9.9.9\n' > "$root/.bun-version"
  printf 'name: CI\n' > "$root/.github/workflows/ci.yaml"
  printf 'name: Install tool\n' > "$root/.github/actions/install-tool/action.yml"
  printf '%s\n' "$root"
}
change() {
  local root=$1 filter=$2
  jq "$filter" "$root/.github/ci-tools.yaml" > "$root/manifest.changed"
  mv "$root/manifest.changed" "$root/.github/ci-tools.yaml"
}
run_gate() {
  status=0
  out=$(PATH="$1/bin:$PATH" bash "$1/.github/scripts/check-ci-tools.sh" 2>&1) || status=$?
}
holds() { grep -Fq -- "$2" <<< "$1" && echo true || echo false; }
passes() { run_gate "$1"; check "$2" "$(is "$status" 0)"; [[ $status == 0 ]] || printf '%s\n' "$out"; }
refuses() {
  run_gate "$1"
  check "$2 refuses" "$(is "$status" 1)"
  check "$2 names its cause" "$(holds "$out" "$3")"
  if [[ $status != 1 || $out != *"$3"* ]]; then printf '%s\n' "$out"; fi
}
semantic_refuses() {
  local root=$1 label=$2 expected=$3 schema_status=0
  jv "$root/.github/ci-tools.schema.json" "$root/.github/ci-tools.yaml" > "$root/jv.log" 2>&1 || schema_status=$?
  check "$label is a schema-valid semantic fixture" "$(is "$schema_status" 0)"
  refuses "$root" "$label" "$expected"
}
hook() {
  printf '#!/usr/bin/env bash\nset -euo pipefail\n%s\n' "$2" > "$1/hook.sh"
}
run_hook() {
  status=0
  out=$(CI_TOOLS_INPUTS_TEST_HOOK="$1/hook.sh" PATH="$1/bin:$PATH" bash "$1/.github/scripts/check-ci-tools.sh" 2>&1) || status=$?
  check "$2 refuses" "$(is "$status" 1)"
  check "$2 names its cause" "$(holds "$out" "$3")"
}
mutate_facts() {
  local root=$1 filter=$2
  rm "$root/.github/scripts/ci-tools-inputs.sh"
  ln -s "$script_dir/ci-tools-inputs.sh" "$root/.github/scripts/native-inputs.sh"
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nbash "$(dirname "$0")/native-inputs.sh" "$1"\n'
    printf 'jq %q "$1/facts.json" > "$1/changed.json"\nmv "$1/changed.json" "$1/facts.json"\n' "$filter"
  } > "$root/.github/scripts/ci-tools-inputs.sh"
}

# N-semantic: agreeing controls flank each relationship family.
echo 'case: native clean tree and working directory'
root=$(fixture green)
passes "$root" 'clean tree passes'
status=0
out=$(cd "$work" && bash "$root/.github/scripts/check-ci-tools.sh" 2>&1) || status=$?
check 'absolute checkout works from another cwd' "$(is "$status" 0)"

for spec in \
  'primary-version|.tools[0].primary="https://github.com/example/tool/releases/download/v0.9.0/a"|which that URL does not hold' \
  'mirror-version|.tools[0].mirror_from="https://github.com/example/tool/releases/download/v0.9.0/a"|which that URL does not hold' \
  'second-version|.tools[4].second_url="https://files.pythonhosted.org/uv-0.9.0.whl"|which that URL does not hold' \
  'primary-member|.tools[4].primary_member="uv-0.9.0/uv"|which holds the version 0.9.0' \
  'mirror-member|.tools[0].mirror_member="tool-0.9.0"|which holds the version 0.9.0' \
  'npm-member|.tools[3].npm_member="package/bun-0.9.0"|which holds the version 0.9.0' \
  'second-member|.tools[4].second_member="uv-0.9.0/uv"|which holds the version 0.9.0' \
  'member-no-digest|.tools[0].primary_member="tool"|carries no primary_digest' \
  'digest-no-description|.tools[4].primary_digest_of=""|no primary_digest_of' \
  'duplicate-name|.tools += [.tools[0] + {name:" tool "}]|also the name' \
  'arm-orphan|.tools += [.tools[0] + {name:"orphan-aarch64"}]|base name' \
  'arm-version|.tools += [.tools[0] + {name:"tool-aarch64",version:"2.0.0",primary:"",mirror_from:"https://github.com/example/tool/releases/download/v2.0.0/a"}]|move the two rows together'; do
  IFS='|' read -r label filter expected <<< "$spec"
  echo "case: N-semantic — $label"
  root=$(fixture "$label")
  change "$root" "$filter"
  semantic_refuses "$root" "$label" "$expected"
done
root=$(fixture member-positive)
change "$root" '.tools[0].mirror_member="./tool-1.0.0/tool-1.0.0" | .tools += [.tools[0] + {name:"tool-aarch64"}]'
passes "$root" 'own tokens and agreeing architecture pass'

# Native source vocabulary, complete required fields, formats, empty/null classes and bounds.
echo 'case: N-types — static fields and source vocabulary'
for spec in \
  'missing|del(.tools[0].digest_of)' \
  'bad-digest|.tools[0].digest="sha256:UPPER"' \
  'bad-primary-digest|.tools[0].primary_digest="sha256:UPPER"' \
  'primary-copy|.tools[0].primary_source="ghcr-mirror"' \
  'primary-npm|.tools[0].primary_source="npm"' \
  'primary-unknown|.tools[0].primary_source="s3"' \
  'second-unknown|.tools[0].second_source="s3"' \
  'mirror-from|del(.tools[0].mirror_from)' \
  'mirror-member|del(.tools[0].mirror_member)' \
  'npm-package|del(.tools[3].npm_package)' \
  'npm-member|del(.tools[3].npm_member)' \
  'second-url|del(.tools[4].second_url)' \
  'second-member|del(.tools[4].second_member)' \
  'blank-name|.tools[0].name="\u3000\u0085"' \
  'number-name|.tools[0].name=7' \
  'empty-tools|.tools=[]' \
  'object-tools|.tools={}' \
  'object-declines|.no_second_source={}' \
  'null-digest|.tools[0].digest=null' \
  'blank-description|.tools[0].digest_of=""'; do
  IFS='|' read -r label filter <<< "$spec"
  root=$(fixture "shape-$label")
  change "$root" "$filter"
  refuses "$root" "$label" '.github/ci-tools.schema.json'
done
for value in 0 false null '""' '"\u3000"'; do
  root=$(fixture "bound-${value//[^a-zA-Z0-9]/_}")
  change "$root" ".tools[0].max_time=$value"
  refuses "$root" "max_time $value" '/max_time'
done
root=$(fixture allowed-classes)
change "$root" '.tools[0] += {primary:null,primary_digest:null,primary_digest_of:null,primary_member:null,mirror_member:null,max_time:-1} | .no_second_source=null'
passes "$root" 'allowed nulls and nonzero negative bound pass'
root=$(fixture source-positive)
change "$root" '.tools += [(.tools[0] + {name:"github-second",second_source:"github-release",second_url:.tools[0].primary,second_member:""}), (.tools[0] + {name:"helm-source",primary_source:"helm-releases",primary:"https://get.helm.sh/tool-1.0.0.tgz"}), (.tools[0] + {name:"pypi-source",primary_source:"pypi",primary:"https://files.pythonhosted.org/tool-1.0.0.whl"})]'
passes "$root" 'every source word is accepted on its declared side'

echo 'case: N-types — native YAML scalar readers'
for value in yes no on off y n null 0755 0o755 0x1F 1_000 .inf 1.10 2026-01-01 literal-text; do
  root=$(fixture "yaml-$value")
  # Keep all other manifest values canonical JSON strings while one YAML value is plain.
  jq -r '.tools[0].digest_of="__SCALAR__"' "$root/.github/ci-tools.yaml" > "$root/base.json"
  # JSON is YAML; remove only this one value's JSON quotes to select the YAML scalar.
  VALUE="$value" python3 - "$root/base.json" "$root/.github/ci-tools.yaml" <<'PY'
import os, sys
text = open(sys.argv[1]).read()
open(sys.argv[2], "w").write(text.replace('"__SCALAR__"', os.environ['VALUE'], 1))
PY
  case $value in
    literal-text) passes "$root" "native string scalar $value in digest_of" ;;
    *) refuses "$root" "native nonstring scalar $value in digest_of" 'digest_of' ;;
  esac
done
# The baseline manifest as clean YAML, which the duplicate, nonstring and multi faults below each
# start from: it passes here once, so each refusal below is its fault's.
clean_root=$(fixture yaml-clean)
python3 - "$clean_root/.github/ci-tools.yaml" <<'PY'
import json, sys, yaml
path = sys.argv[1]
with open(path) as handle:
    doc = json.load(handle)
with open(path, "w") as handle:
    yaml.safe_dump(doc, handle, sort_keys=False)
PY
passes "$clean_root" "clean YAML control of the duplicate, nonstring and multi faults"
clean_yaml="$clean_root/clean.yaml"
cp "$clean_root/.github/ci-tools.yaml" "$clean_yaml"
for kind in duplicate nonstring multi list empty; do
  root=$(fixture "yaml-$kind")
  if [[ $kind == duplicate || $kind == nonstring || $kind == multi ]]; then
    cp "$clean_yaml" "$root/.github/ci-tools.yaml"
  fi
  case $kind in
    duplicate) printf 'registry: duplicate\n' >> "$root/.github/ci-tools.yaml" ;;
    nonstring) printf '7: value\n' >> "$root/.github/ci-tools.yaml" ;;
    multi) { printf -- '---\n'; cat "$clean_yaml"; } >> "$root/.github/ci-tools.yaml" ;;
    list) printf -- '- registry\n- tools\n' > "$root/.github/ci-tools.yaml" ;;
    empty) : > "$root/.github/ci-tools.yaml" ;;
  esac
  run_gate "$root"
  check "$kind native manifest refuses" "$(is "$status" 1)"
done
root=$(fixture yaml-bom)
printf '\357\273\277' > "$root/bom"
cat "$root/.github/ci-tools.yaml" >> "$root/bom"
mv "$root/bom" "$root/.github/ci-tools.yaml"
passes "$root" 'BOM manifest passes'
root=$(fixture yaml-anchor)
# Anchors/merges use the actual native readers, not a reconstructed scalar tree.
python3 - "$root/.github/ci-tools.yaml" <<'PY'
import sys, yaml
path = sys.argv[1]
doc = yaml.safe_load(open(path))
with open(path, 'w') as f:
    f.write('defaults: &defaults {max_time: 60}\nregistry: ' + doc['registry'] + '\ntools:\n')
    for row in doc['tools']:
        row.pop('max_time')
        f.write('  - <<: *defaults\n')
        for key, value in row.items():
            import json
            f.write('    ' + key + ': ' + json.dumps(value) + '\n')
PY
passes "$root" 'native anchors and merges pass with canonical values'

# External pins and original-path/declaration diagnostics.
echo 'case: N-semantic — external pins'
for spec in \
  'bun|.bun-version|8.8.8|.bun-version pins 8.8.8' \
  'mise-version|packages/daemon/docker/worker.Dockerfile|ARG MISE_VERSION=v8.8.8|pins ARG MISE_VERSION=v8.8.8' \
  'mise-digest|packages/daemon/docker/worker.Dockerfile|ARG MISE_SHA256=other|pins ARG MISE_SHA256=other' \
  'jj|packages/daemon/docker/worker.Dockerfile|ARG JJ_TOOL=github:example/jj@8.8.8|pins ARG JJ_TOOL=github:example/jj@8.8.8' \
  'uv-version|packages/daemon/docker/worker.Dockerfile|ARG UV_VERSION=8.8.8|pins ARG UV_VERSION=8.8.8' \
  'uv-digest|packages/daemon/docker/worker.Dockerfile|ARG UV_SHA256=other|pins ARG UV_SHA256=other' \
  'plugin|packages/envoy/infra/internal/pulumitest/pulumitest.go|const DockerPluginVersion = "8.8.8"|DockerPluginVersion = "8.8.8"'; do
  IFS='|' read -r label path line expected <<< "$spec"
  root=$(fixture "pin-$label")
  if [[ $path == .bun-version ]]; then printf '%s\n' "$line" > "$root/$path"
  else printf '%s\n' "$line" >> "$root/$path"; fi
  semantic_refuses "$root" "$label pin" "$expected"
done
for path in .bun-version packages/daemon/docker/worker.Dockerfile packages/envoy/infra/internal/pulumitest/pulumitest.go; do
  for fault in missing invalid directory; do
    root=$(fixture "required-$fault-$(basename "$path")")
    rm "$root/$path"
    case $fault in invalid) printf '\377' > "$root/$path" ;; directory) mkdir "$root/$path" ;; esac
    refuses "$root" "$fault required $path" "$path"
  done
done
root=$(fixture arg-positive)
printf 'arg MISE_VERSION="v7.7.7"\nARG MISE_VERSION\nARG UV_VERSION=6.6.6 UV_SHA256=%s\n' "$(jq -r '.ci_tools_fixture.manifest.tools[4].primary_digest' "$native_fixture")" >> "$root/packages/daemon/docker/worker.Dockerfile"
passes "$root" 'native quotes, multi-assignment and later bare ARG pass'
root=$(fixture arg-continuation)
printf 'ARG MISE_VERSION=\\\nv7.7.7\n# ARG MISE_VERSION=v9.9.9\nARG MISE_VERSION\n' >> "$root/packages/daemon/docker/worker.Dockerfile"
passes "$root" 'native continuation, comments and bare redeclaration keep assigned value'
root=$(fixture arg-missing)
printf 'FROM scratch\n' > "$root/packages/daemon/docker/worker.Dockerfile"
semantic_refuses "$root" 'missing ARG' 'declares no ARG MISE_VERSION'
root=$(fixture docker-invalid)
printf 'FROM\n' > "$root/packages/daemon/docker/worker.Dockerfile"
refuses "$root" 'invalid native Dockerfile' 'conftest'
root=$(fixture helm-agrees)
mkdir -p "$root/packages/envoy/loadtest/cluster"
printf 'HELM=helm.sh/helm/v3/cmd/helm@v3.3.3\n' > "$root/packages/envoy/loadtest/cluster/render-nats.sh"
change "$root" '.tools += [.tools[0] + {name:"helm",version:"3.3.3",primary_source:"helm-releases",primary:"https://get.helm.sh/helm-v3.3.3.tgz",mirror_from:"https://get.helm.sh/helm-v3.3.3.tgz"}]'
passes "$root" 'conditional Helm pin agrees'
printf 'HELM=helm.sh/helm/v3/cmd/helm@v3.4.0\n' >> "$root/packages/envoy/loadtest/cluster/render-nats.sh"
semantic_refuses "$root" 'Helm mismatch' 'whose version is 3.4.0'
printf '# HELM=helm.sh/helm/v3/cmd/helm@v3.3.3\n' > "$root/packages/envoy/loadtest/cluster/render-nats.sh"
semantic_refuses "$root" 'Helm declaration missing' 'declares no HELM='
printf '\377' > "$root/packages/envoy/loadtest/cluster/render-nats.sh"
refuses "$root" 'Helm invalid required text' 'render-nats.sh'
rm "$root/packages/envoy/loadtest/cluster/render-nats.sh"
refuses "$root" 'Helm missing required file' 'render-nats.sh'

# Raw scan reach: comments/prose are read, test basenames are excluded only from rule 3.
echo 'case: raw URL reach, case and backslashes'
for spec in \
  'script|.github/scripts/fetch.sh|https://github.com/other/thing/releases/download/v1/a|fetches a release asset' \
  'mixed-host|.github/workflows/fetch.yaml|HTTPS://GitHub.com/other/thing/releases/download/v1/a|fetches a release asset' \
  'api|.github/workflows/fetch.yaml|api.github.com/repos/other/thing/releases/assets/123|fetches a release asset' \
  'latest|.github/workflows/fetch.yaml|github.com/other/thing/releases/latest/download/a|fetches a release asset' \
  'userinfo|.github/workflows/fetch.yaml|https://u@www.github.com.:443/other/thing/releases/download/v1/a|fetches a release asset' \
  'built|.github/workflows/fetch.yaml|https://github.com/${{ inputs.repo }}/releases/download/$tag/a|builds the address' \
  'npm|.github/actions/install-tool/action.yml|https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-9.9.8.tgz|npm package under @oven' \
  'npm-built|.github/workflows/fetch.yaml|https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-$VERSION.tgz|builds the address' \
  'download|.github/scripts/fetch.sh|https://GET.PULUMI.COM/releases/other|download from get.pulumi.com' \
  'backslash|.github/workflows/fetch.yaml|https://github.com/other/thing/releases/download/v1/a\nfoo\|a\nfoo\'; do
  IFS='|' read -r label path url expected <<< "$spec"
  root=$(fixture "reach-$label")
  printf 'prose\ncurl %s\n' "$url" >> "$root/$path"
  semantic_refuses "$root" "$label reach" "$expected"
done
root=$(fixture reach-positive)
for path in .github/scripts/fetch.test.sh .github/scripts/npm.sh .github/workflows/fetch.YML .github/workflows/fetch.yaml.bak; do
  printf 'curl https://registry.npmjs.org/@oven/bun-linux-x64/-/old.tgz\n' > "$root/$path"
done
printf '%s\n' "$UNNAMED" >> "$root/.github/scripts/fetch.test.sh"
printf 'https://notgithub.com/o/r/releases/download/a\nhttps://evil.example/github.com/o/r/releases/download/a\nhttps://github.com/o/r/RELEASES/download/a\nhttps://github.com//o/r/releases/download/a\nhttps://github.com/CyberMonkLabs/Legion/releases/download/v1/a\n' > "$root/.github/notes.md"
passes "$root" 'scan exclusions, host/path boundaries and own repository pass'
root=$(fixture short-ref)
printf '%s@sha256:%s\n' 'ghcr.io/example/fixture/ci' "$TOOL" > "$root/.github/scripts/blob.test.sh"
semantic_refuses "$root" 'short reference in test basename' 'a registry reference'
root=$(fixture short-ref-images)
printf '# ghcr.io/example/fixture/ci@sha256:%s\n' "$TOOL" > "$root/.github/ci-images.yaml"
passes "$root" 'image manifest is outside short-reference reach'

# Single-source entries: declared file identities and actual raw text.
decline_fixture() {
  local root
  root=$(fixture "$1")
  change "$root" ".no_second_source=[{url:\"$SOLO_URL\",digest:\"$SOLO\",pinned_in:\".github/workflows/solo.yaml\",why:\"No registry outside this release serves these bytes, and a copy is not built yet.\"}]"
  printf 'curl %s\necho %s\n' "$SOLO_URL" "$SOLO" > "$root/.github/workflows/solo.yaml"
  printf '%s\n' "$root"
}
echo 'case: single-source relationships'
root=$(decline_fixture decline-green)
passes "$root" 'agreeing single-source declaration passes'
for spec in \
  'placeholder|.no_second_source[0].why="TODO"|says nothing a reader' \
  'padded-placeholder|.no_second_source[0].why="unknown . . . . . . . . . . . . . . . . ."|says nothing a reader' \
  'not-asset|.no_second_source[0].url="https://example.com/a"|not a GitHub release-asset' \
  'duplicate|.no_second_source += [.no_second_source[0]]|also declined' \
  'manifest-pin|.no_second_source[0].pinned_in="./.github/ci-tools.yaml"|fetches nothing and checks nothing' \
  'missing-pin|.no_second_source[0].pinned_in="packages/missing.txt"|/no_second_source/0/pinned_in'; do
  IFS='|' read -r label filter expected <<< "$spec"
  root=$(decline_fixture "decline-$label")
  change "$root" "$filter"
  semantic_refuses "$root" "$label decline" "$expected"
done

echo 'case: N-identity — manifest aliases and independent pin identities'
# The existing manifest-pin case covers ./; these owned files cover the other identities.
for kind in direct parent symlink hardlink; do
  root=$(decline_fixture "pin-identity-$kind")
  case $kind in
    direct) pin=.github/ci-tools.yaml ;;
    parent) pin=.github/../.github/ci-tools.yaml ;;
    symlink) pin=.github/manifest-link.yaml ;;
    hardlink) pin=.github/manifest-hardlink.yaml ;;
  esac
  change "$root" ".no_second_source[0].pinned_in=\"$pin\""
  case $kind in
    symlink) ln -s ci-tools.yaml "$root/$pin" ;;
    hardlink) ln "$root/.github/ci-tools.yaml" "$root/$pin" ;;
  esac
  semantic_refuses "$root" "$kind manifest alias" 'fetches nothing and checks nothing'
done
root=$(decline_fixture pin-identity-independent-parent)
change "$root" '.no_second_source[0].pinned_in=" \u3000.github/workflows/../workflows/solo.yaml\u0085 "'
passes "$root" 'independent parent-component pin keeps its spelling after Unicode trimming'
root=$(decline_fixture pin-identity-shared)
change "$root" ".no_second_source += [(.no_second_source[0] + {url:\"$UNNAMED\"})]"
printf 'curl %s\n' "$UNNAMED" >> "$root/.github/workflows/solo.yaml"
passes "$root" 'two declarations may share one legitimate pin path'
for spec in \
  'missing|del(.ci_tools_context.ci_pin_is_manifest)' \
  'false-object|.ci_tools_context.ci_pin_is_manifest=false' \
  'array-object|.ci_tools_context.ci_pin_is_manifest=[]' \
  'missing-false|.ci_tools_context.ci_pin_is_manifest={}' \
  'extra|.ci_tools_context.ci_pin_is_manifest.extra=false' \
  'null-value|.ci_tools_context.ci_pin_is_manifest[".github/workflows/solo.yaml"]=null' \
  'string-value|.ci_tools_context.ci_pin_is_manifest[".github/workflows/solo.yaml"]="false"'; do
  IFS='|' read -r label filter <<< "$spec"
  root=$(decline_fixture "pin-fact-$label")
  mutate_facts "$root" "$filter"
  semantic_refuses "$root" "$label pin identity fact" 'ci_pin_is_manifest'
done
root=$(fixture pin-fact-required-without-declarations)
mutate_facts "$root" 'del(.ci_tools_context.ci_pin_is_manifest)'
refuses "$root" 'pin identity object is mandatory without declarations' 'ci_pin_is_manifest'
root=$(decline_fixture decline-unwritten)
printf 'echo %s\n' "$SOLO" > "$root/.github/workflows/solo.yaml"
semantic_refuses "$root" 'unwritten decline' 'no file under .github writes'
root=$(decline_fixture decline-unpinned)
printf 'curl %s\n' "$SOLO_URL" > "$root/.github/workflows/solo.yaml"
semantic_refuses "$root" 'unheld digest' 'does not occur in'
root=$(decline_fixture decline-covered)
covered_url=https://github.com/Example/Tool/releases/download/v2.0.0/a
printf 'curl %s\necho %s\n' "$covered_url" "$SOLO" > "$root/.github/workflows/solo.yaml"
change "$root" ".no_second_source[0].url=\"$covered_url\""
semantic_refuses "$root" 'casefolded covered repository decline' 'already covers Example/Tool'
root=$(decline_fixture decline-fixture-pin)
printf '%s\n' "$SOLO" > "$root/.github/scripts/pin.test.sh"
change "$root" '.no_second_source[0].pinned_in=".github/scripts/pin.test.sh"'
semantic_refuses "$root" 'test file cannot pin a decline' 'fetches nothing and checks nothing'
root=$(decline_fixture decline-why-bound)
why39=$(printf 'w%.0s' {1..39})
change "$root" ".no_second_source[0].why=\"$why39\""
semantic_refuses "$root" '39-character reason' 'Write at least 40'
change "$root" ".no_second_source[0].why=\"${why39}w\""
passes "$root" '40-character reason passes'
for name in Dockerfile Dockerfile.ci ci.Dockerfile arbitrary.yaml; do
  root=$(decline_fixture "decline-arg-$name")
  mkdir -p "$root/packages/pins"
  printf 'FROM scratch\nARG SOLO_SHA256="%s"\nARG SOLO_SHA256\n' "$SOLO" > "$root/packages/pins/$name"
  change "$root" ".no_second_source[0] += {pinned_in:\"packages/pins/$name\",pinned_as:\"ARG SOLO_SHA256\"}"
  if [[ $name == arbitrary.yaml ]]; then
    printf 'ARG SOLO_SHA256=%s\n' "$SOLO" > "$root/packages/pins/$name"
  fi
  passes "$root" "$name explicit ARG pin passes"
  printf '# was %s\nARG SOLO_SHA256=other\n' "$SOLO" >> "$root/packages/pins/$name"
  semantic_refuses "$root" "$name moved ARG" 'pins ARG SOLO_SHA256=other'
done
root=$(decline_fixture decline-worker-arg)
printf 'ARG SOLO_SHA256=%s\nARG SOLO_SHA256\n' "$SOLO" >> "$root/packages/daemon/docker/worker.Dockerfile"
change "$root" '.no_second_source[0] += {pinned_in:"packages/daemon/docker/worker.Dockerfile",pinned_as:"ARG SOLO_SHA256"}'
passes "$root" 'worker decline uses last-assigned native ARG'
change "$root" 'del(.no_second_source[0].pinned_as)'
semantic_refuses "$root" 'Dockerfile missing pinned_as' 'pinned_as: ARG <NAME>'

# N-framing: mutate original byte streams before jq map reduction.
echo 'case: N-framing and exact filename bytes'
for spec in \
  'unterminated|printf .github/ci-tools.yaml > "$1/scan.expected"|NUL-terminated' \
  'load-stream|printf ".github/not-in-original\\0" >> "$1/scan.read"|expected/read listing mismatch' \
  'incomplete-pair|printf "orphan\\0" >> "$1/encoded.records"|incomplete' \
  'duplicate-record|cat "$1/encoded.records" > "$1/duplicate"; cat "$1/duplicate" >> "$1/encoded.records"|duplicate' \
  'duplicate-list|cat "$1/scan.expected" > "$1/duplicate"; cat "$1/duplicate" >> "$1/scan.expected"|duplicate'; do
  IFS='|' read -r label body expected <<< "$spec"
  root=$(fixture "frame-$label")
  hook "$root" "$body"
  run_hook "$root" "$label" "$expected"
done
root=$(fixture filename-positive)
for name in 'a space' $'a\nnewline' 'a\backslash' '.hidden'; do
  printf 'ordinary text\n' > "$root/.github/$name"
done
ln -s .hidden "$root/.github/file-link"
ln -s nowhere "$root/.github/dangling"
mkdir "$root/external"
printf '%s\n' "$UNNAMED" > "$root/external/unread"
ln -s ../external "$root/.github/directory-link"
passes "$root" 'spaces, newlines, backslashes, dotfiles and file symlinks survive; directory links and dangling links are not traversed'
root=$(fixture filename-invalid)
printf x > "$root/.github/"$'bad\377'
refuses "$root" 'invalid filename bytes' 'filename'

# N-UTF8: invalid arbitrary scan bytes alone are named skips. Required bytes fail.
echo 'case: N-UTF8 — pinned runtime byte matrix'
for spec in 'overlong|\300\257|bad' 'surrogate|\355\240\200|bad' 'truncated|\342\202|bad' 'continuation|\200|bad' 'accent|\303\251|good' 'noncharacter|\357\277\276|good' 'bom|\357\273\277|good' 'nul|a\0b|good' 'replacement|\357\277\275|good'; do
  IFS='|' read -r label bytes valid <<< "$spec"
  root=$(fixture "utf8-$label")
  printf '%b' "$bytes" > "$root/.github/binary.dat"
  run_gate "$root"
  check "$label arbitrary scan passes" "$(is "$status" 0)"
  if [[ $valid == bad ]]; then
    check "$label is a named UTF-8 skip" "$(holds "$out" '.github/binary.dat')"
    cp "$root/.github/binary.dat" "$root/.bun-version"
    refuses "$root" "$label required bytes" '.bun-version'
  else
    check "$label is not called invalid UTF-8" "$(is "$(holds "$out" 'not valid UTF-8')" false)"
    root=$(decline_fixture "utf8-required-$label")
    change "$root" '.no_second_source[0].pinned_in="packages/pin.bin"'
    printf '%s\n' "$SOLO" > "$root/packages/pin.bin"
    printf '%b' "$bytes" >> "$root/packages/pin.bin"
    passes "$root" "$label valid required pin bytes pass without a UTF-8 skip"
  fi
done

# N-inventory: independent expected/supplied/loaded sets, malformed encoding and missing facts.
echo 'case: N-inventory — both directions and mandatory facts'
for spec in \
  'omitted-map|del(.ci_tools_context.ci_file_bytes[".github/workflows/ci.yaml"])|.github/workflows/ci.yaml' \
  'extra-map|.ci_tools_context.ci_file_bytes[".github/extra"]=""|.github/extra' \
  'outside-map|.ci_tools_context.ci_file_bytes["elsewhere/x"]=""|elsewhere/x' \
  'bad-base64|.ci_tools_context.ci_file_bytes[".bun-version"]="!"|base64' \
  'omitted-path|del(.ci_tools_context.ci_scan_paths[0])|listing' \
  'missing-bytes|del(.ci_tools_context.ci_file_bytes)|ci_file_bytes' \
  'missing-paths|del(.ci_tools_context.ci_scan_paths)|ci_scan_paths' \
  'missing-listing|del(.ci_tools_context.ci_scan_listing)|ci_scan_listing' \
  'missing-directory|del(.ci_tools_context.ci_model_tools_present)|ci_model_tools_present' \
  'missing-own|del(.ci_tools_context.ci_own_url)|ci_own_url'; do
  IFS='|' read -r label filter expected <<< "$spec"
  root=$(fixture "inventory-$label")
  mutate_facts "$root" "$filter"
  refuses "$root" "$label" "$expected"
done

# Actual failed standard commands, not invented child-status records.
echo 'case: N-process — find, copy, base64, jq, write, repo-paths'
for tool in find base64 jq; do
  root=$(fixture "process-$tool")
  printf '#!/usr/bin/env bash\nprintf partial-output\necho "deliberate %s failure after partial output" >&2\nexit 19\n' "$tool" > "$root/bin/$tool"
  chmod +x "$root/bin/$tool"
  refuses "$root" "failed $tool" "$tool"
done
root=$(fixture process-copy)
# The real copy writes a complete, valid stream before its wrapper fails. Ignoring that status
# would otherwise let the check pass; neither the encoder nor policy may consume its output.
printf '#!/usr/bin/env bash\n%q "$@" || exit\necho "deliberate copy failure after valid output" >&2\nexit 19\n' \
  "$(command -v cp)" > "$root/bin/cp"
printf '#!/usr/bin/env bash\ntouch %q\nexec %q "$@"\n' "$root/encoded" "$(command -v python3)" > "$root/bin/python3"
printf '#!/usr/bin/env bash\nif [[ $1 == test ]]; then touch %q; fi\nexec %q "$@"\n' "$root/evaluated" "$(command -v conftest)" > "$root/bin/conftest"
chmod +x "$root/bin/cp" "$root/bin/python3" "$root/bin/conftest"
refuses "$root" 'failed inventory copy' 'copying original inventory'
check 'failed copy runs no encoder' "$(is "$([[ -e $root/encoded ]] && echo yes || echo no)" no)"
check 'failed copy runs no policy evaluation' "$(is "$([[ -e $root/evaluated ]] && echo yes || echo no)" no)"
check 'failed copy claims no policy evaluation' "$(holds "$out" 'no successful policy evaluation is claimed')"

# The sole discovery names this file, then it becomes a directory before the encoder opens it.
# The encoder's own read failure names the original path and declaration; no policy evaluation runs.
root=$(fixture process-read)
listed="$root/.github/listed then directory"
printf 'ordinary text\n' > "$listed"
{
  printf '#!/usr/bin/env bash\n%q "$@" || exit\n' "$(command -v find)"
  printf 'rm %q\nmkdir %q\n' "$listed" "$listed"
} > "$root/bin/find"
printf '#!/usr/bin/env bash\nif [[ $1 == test ]]; then touch %q; fi\nexec %q "$@"\n' "$root/evaluated" "$(command -v conftest)" > "$root/bin/conftest"
chmod +x "$root/bin/find" "$root/bin/conftest"
refuses "$root" 'listed file read as a directory' '.github/listed then directory (.github scan)'
check 'the listed file became a directory before its read' "$(is "$([[ -d $listed ]] && echo yes || echo no)" yes)"
check 'read failure claims no policy evaluation' "$(holds "$out" 'no successful policy evaluation is claimed')"
check 'read failure runs no policy evaluation' "$(is "$([[ -e $root/evaluated ]] && echo yes || echo no)" no)"
root=$(fixture process-write)
hook "$root" 'mkdir "$1/facts.json"'
run_hook "$root" 'failed facts write' 'facts.json'
root=$(fixture process-repo-paths)
rm "$root/.github/scripts/repo-paths.sh"
printf 'echo "deliberate own URL failure" >&2\nexit 17\n' > "$root/.github/scripts/repo-paths.sh"
refuses "$root" 'failed repo-paths process' 'repo-paths.sh'
root=$(fixture own-malformed)
rm "$root/.github/scripts/repo-paths.sh"
printf 'echo not-an-address\n' > "$root/.github/scripts/repo-paths.sh"
refuses "$root" 'malformed own URL' 'release-asset address'
root=$(fixture own-stderr)
rm "$root/.github/scripts/repo-paths.sh"
printf 'echo warning >&2\nexec bash %q "$@"\n' "$script_dir/repo-paths.sh" > "$root/.github/scripts/repo-paths.sh"
passes "$root" 'successful own URL stderr does not deny'
root=$(fixture own-fork-environment)
printf 'https://github.com/cybermonklabs/legion/releases/download/v1/a\n' > "$root/.github/own.txt"
status=0
out=$(GITHUB_REPOSITORY=someone/fork bash "$root/.github/scripts/check-ci-tools.sh" 2>&1) || status=$?
check 'own repository comes from tree rather than fork environment' "$(is "$status" 0)"

# N-pairing: one native namespace, full gate trigger and unavailable-policy controls.
quint_fixture() {
  local root
  root=$(fixture "$1")
  change "$root" '.tools += [(.tools[0] + {name:"quint",version:"0.35.0",primary:"",mirror_from:"https://github.com/example/quint/releases/download/v0.35.0/a",pairing_read_from:"0.35.0",evaluator_version:"0.8.0",apalache_version:"0.62.4"}), (.tools[0] + {name:"quint-aarch64",version:"0.35.0",primary:"",mirror_from:"https://github.com/example/quint/releases/download/v0.35.0/b",pairing_read_from:"0.35.0",evaluator_version:"0.8.0",apalache_version:"0.62.4"}), (.tools[0] + {name:"quint-evaluator",version:"0.8.0",primary:"",mirror_from:"https://github.com/example/evaluator/releases/download/v0.8.0/a"}), (.tools[0] + {name:"quint-evaluator-aarch64",version:"0.8.0",primary:"",mirror_from:"https://github.com/example/evaluator/releases/download/v0.8.0/b"}), (.tools[0] + {name:"apalache",version:"0.62.4",primary:"",mirror_from:"https://github.com/example/apalache/releases/download/v0.62.4/a"})]'
  printf '%s\n' "$root"
}
echo 'case: N-pairing — matching bundle and native denials'
root=$(quint_fixture quint-green)
passes "$root" 'native Quint bundle agrees'
pairing_faults=(
  'version|.tools[6].version="999.0.0"|pairing_read_from pins 0.35.0'
  'evaluator|.tools[8].version="999.0.0"|evaluator_version pins 0.8.0'
  'apalache|.tools[10].version="999.0.0"|apalache_version pins 0.62.4'
  "arm|.tools[9].version=\"999.0.0\"|quint-aarch64 row's evaluator_version pins 0.8.0"
  'missing|del(.tools[9])|row is missing'
  'bad-release|.tools[6].pairing_read_from="bad"|must be a release version'
  'duplicate|.tools += [.tools[6]]|also the name'
)
for spec in "${pairing_faults[@]}"; do
  IFS='|' read -r label filter expected <<< "$spec"
  root=$(quint_fixture "quint-$label")
  change "$root" "$filter"
  semantic_refuses "$root" "$label pairing" "$expected"
done
root=$(fixture directory-trigger)
mkdir -p "$root/$model_tools"
semantic_refuses "$root" 'empty model directory triggers pairing' 'quint row is missing'
for kind in missing empty wrong; do
  root=$(quint_fixture "pairing-policy-$kind")
  rm "$root/rules/conftest/quint-pairing"
  if [[ $kind != missing ]]; then
    mkdir "$root/rules/conftest/quint-pairing"
    if [[ $kind == empty ]]; then printf 'package ci_tools.pairing\n' > "$root/rules/conftest/quint-pairing/pairing.rego"
    else printf 'package wrong\nimport rego.v1\ndeny contains "wrong" if false\n' > "$root/rules/conftest/quint-pairing/pairing.rego"; fi
  fi
  run_gate "$root"
  check "$kind pairing policy refuses" "$(is "$status" 1)"
done

# Gate-side report/process prerequisites.
echo 'case: N-process — engine status, report shape, namespace and evaluated count'
for kind in missing empty wrong builtin; do
  root=$(fixture "main-policy-$kind")
  rm "$root/rules/conftest/ci-tools"
  if [[ $kind != missing ]]; then
    mkdir "$root/rules/conftest/ci-tools"
    case $kind in
      empty) printf 'package main\n' > "$root/rules/conftest/ci-tools/main.rego" ;;
      wrong) printf 'package other\nimport rego.v1\ndeny contains "x" if false\n' > "$root/rules/conftest/ci-tools/main.rego" ;;
      builtin) printf 'package main\nimport rego.v1\ndeny contains x if x := to_number("not-a-number")\n' > "$root/rules/conftest/ci-tools/main.rego" ;;
    esac
  fi
  run_gate "$root"
  check "$kind main policy refuses" "$(is "$status" 1)"
  check "$kind main policy is an evaluation failure" "$(holds "$out" 'evaluation')"
done
real_conftest=$(command -v conftest)
# The two forged denials differ only in process status: status 1 with failures is a domain
# denial, and status 0 with the same failures is an evaluation failure.
denial_report='[{"namespace":"main","successes":4,"failures":[{"msg":"forged denial"}]}]'
for kind in malformed zero namespace failed status-one-empty status-zero-denial denial stderr null-arrays \
  false-failures false-warnings false-exceptions type-failures type-warnings type-exceptions \
  bad-message counter-string counter-negative counter-fraction; do
  root=$(fixture "report-$kind")
  {
    printf '#!/usr/bin/env bash\nif [[ $1 != test ]]; then exec %q "$@"; fi\n' "$real_conftest"
    case $kind in
      malformed) printf 'echo not-json\n' ;;
      zero) printf 'echo '\''[{"namespace":"main","successes":0}]'\''\n' ;;
      namespace) printf 'echo '\''[{"namespace":"wrong","successes":4}]'\''\n' ;;
      failed) printf 'echo '\''[{"namespace":"main","successes":4}]'\''\nexit 7\n' ;;
      status-one-empty) printf 'echo '\''[{"namespace":"main","successes":4}]'\''\nexit 1\n' ;;
      null-arrays) printf 'echo '\''[{"namespace":"main","successes":1,"failures":null,"warnings":null,"exceptions":null}]'\''\n' ;;
      false-*) printf 'echo %q\n' "[{\"namespace\":\"main\",\"successes\":1,\"${kind#false-}\":false}]" ;;
      type-*) printf 'echo %q\n' "[{\"namespace\":\"main\",\"successes\":1,\"${kind#type-}\":{}}]" ;;
      bad-message) printf 'echo '\''[{"namespace":"main","successes":1,"failures":[{"msg":false}]}]'\''\n' ;;
      counter-string) printf 'echo '\''[{"namespace":"main","successes":"1"}]'\''\n' ;;
      counter-negative) printf 'echo '\''[{"namespace":"main","successes":-1}]'\''\n' ;;
      counter-fraction) printf 'echo '\''[{"namespace":"main","successes":0.5}]'\''\n' ;;
      status-zero-denial) printf 'echo %q\n' "$denial_report" ;;
      denial) printf 'echo %q\nexit 1\n' "$denial_report" ;;
      stderr) printf 'echo "successful engine diagnostic" >&2\nexec %q "$@"\n' "$real_conftest" ;;
    esac
  } > "$root/bin/conftest"
  chmod +x "$root/bin/conftest"
  run_gate "$root"
  case $kind in
    stderr | null-arrays) check "$kind valid report passes" "$(is "$status" 0)" ;;
    denial)
      check 'status 1 with failures refuses' "$(is "$status" 1)"
      check 'status 1 with failures is a domain denial' "$(holds "$out" 'problem(s) between')"
      check 'status 1 with failures is no evaluation failure' "$(is "$(holds "$out" 'evaluation failed')" false)" ;;
    *)
      check "$kind report refuses" "$(is "$status" 1)"
      check "$kind report is an evaluation failure" "$(holds "$out" 'evaluation')"
      check "$kind report is no domain denial" "$(is "$(holds "$out" 'problem(s) between')" false)" ;;
  esac
done

# N-callers: healthy real policy first, then independent prerequisite and policy failures.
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
  out=$(cd "$work" && CI_TOOLS_CONFTEST="$executable" PATH="$root/bin:$PATH" \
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

echo 'case: N-callers — verified preparation, warm reuse and caller-relative destination'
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
denial_report=${denial_report/\"main\"/\"ci_tools.pairing\"}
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
    ln -s "$(command -v python3)" "$root/bin/python3"
    ln -s "$(command -v tar)" "$root/bin/tar"
    expected='missing prerequisites: curl sha256sum jq'
  else expected='Linux is required'; fi
  status=0
  out=$(PATH="$root/bin" "$BASH" "$root/$model_tools/install.sh" "$root/not-installed" 2>&1) || status=$?
  check "installer $kind refuses at its own stage" "$(is "$status" 1)"
  check "installer $kind diagnostic" "$(holds "$out" "$expected")"
  check "installer $kind creates no destination" "$(is "$([[ -e $root/not-installed ]] && echo yes || echo no)" no)"
done

summary 'check-ci-tools.sh native gate'
