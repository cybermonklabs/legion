#!/usr/bin/env bash
# The corrected Pulumi AWS provider plugin: Pulumi AWS at the commit pins.json names, with its
# Terraform AWS submodule, Pulumi's patches and source transform, and the one Terraform AWS change
# in pins.json's patch, built as Pulumi's release builds it (its Makefile's ldflags,
# CGO_ENABLED=0), with the full documentation and converted examples its tfgen writes.
#
#   build.sh prepare --work-dir <empty or absent dir> --output-dir <dir>
#     Clones and patches the source tree and checks its Terraform AWS tree, before and after the
#     change, against pins.json. Runs tfgen and go generate, compares the schema they write with
#     the stock release's (schema.jq compare), and writes only
#     <dir>/pulumi-resource-aws-v<version>-source.tar.gz: the recipe, the change, each modified
#     file in full, every file tfgen and go generate wrote, both licenses, the schema comparison
#     and source.json, the record of the pins, the trees, the tools and the generated files.
#   build.sh build --work-dir <dir> --output-dir <dir> --source-archive <that archive> --target <os/arch>...
#     Builds each target from the tree that archive records and writes only
#     <dir>/pulumi-resource-aws-v<version>-<os>-<arch>.tar.gz: the binary at the root, Pulumi
#     AWS's LICENSE, Terraform AWS's LICENSE-MPL-2.0, THIRD_PARTY_NOTICES and SOURCE. Each
#     target's build time and digests go to <work dir>/records/<os>-<arch>.json. A work dir that
#     prepare filled is built in as it is, once its trees and generated files check.
#   build.sh verify --work-dir <dir> --source-archive <archive> --archive <plugin archive>
#     On a host of the archive's own platform: checks the archive's files, that the schema its
#     binary returns is the schema prepare embedded, and on linux that it differs from the stock
#     release's schema for that platform only as schema.jq compare allows.
#   build.sh record --source-archive <archive> --records <dir> --output-dir <dir>
#     Writes <dir>/pulumi-resource-aws-v<version>-build.json from source.json and each release
#     target's record in <records dir>, after checking each record's archive digest against the
#     archive in <dir>.
#   build.sh identity
#     Prints version=<version> and identity=<sha256>, the source identity: the digest of the
#     version, pins.json's goVersion, the github.com/pulumi/pulumi-aws/sdk/v7 version
#     packages/envoy/infra/go.mod requires, scripts/go-third-party-notices.sh and every file of
#     this directory, which therefore holds only the build's inputs.
#   build.sh reuse --output-dir <empty or absent dir> --repository <owner/name> [--check]
#     Finds the newest published envoy-infra release that holds this version's source archive.
#     With none it prints mode=build. Otherwise it checks each of that release's files of this
#     version against the release's SHA256SUMS and release-envoy-infra.yaml's provenance
#     attestation, and the identity the source archive records against this checkout's; it prints
#     mode=reuse and tag=<tag> and leaves those files in <dir>, and refuses a version that release
#     holds for other inputs. --check takes the source archive alone. Needs gh, with GH_TOKEN.
#
# prepare and build run on a linux/amd64 host, since the pinned Node and the stock release they
# compare with are linux/amd64, with git, make, curl, jq, openssl, GNU tar and Go; every go command
# runs pins.json's goVersion through GOTOOLCHAIN.
set -euo pipefail
# A function run in a command substitution stops at its first failure too. Bash 3.2, which runs
# verify on a macOS host that has no newer bash, lacks the option.
shopt -s inherit_errexit 2>/dev/null || true

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
pins=$here/pins.json
schema_tools=$here/schema-tools.json
controls=$here/controls.json
targets_file=$root/.github/envoy-infra-targets.json
module=github.com/pulumi/pulumi-aws/provider/v7
sdk_module=github.com/pulumi/pulumi-aws/sdk/v7
tf_module=github.com/hashicorp/terraform-provider-aws
generated_dir=provider/cmd/pulumi-resource-aws
archive_files="LICENSE LICENSE-MPL-2.0 SOURCE THIRD_PARTY_NOTICES pulumi-resource-aws"

die() {
  echo "build.sh: $*" >&2
  exit 1
}

usage() {
  cat >&2 <<'EOF'
usage: build.sh prepare --work-dir <empty or absent dir> --output-dir <dir>
       build.sh build --work-dir <dir> --output-dir <dir> --source-archive <archive> --target <os/arch>...
       build.sh verify --work-dir <dir> --source-archive <archive> --archive <plugin archive>
       build.sh record --source-archive <archive> --records <dir> --output-dir <dir>
       build.sh identity
       build.sh reuse --output-dir <empty or absent dir> --repository <owner/name> [--check]
EOF
  exit 2
}

pin() { jq -er "$1" "$pins" || die "pins.json has no $1"; }

sha256() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

# fetch <url> <sha256> <file>
fetch() {
  curl -fsSL --retry 3 -o "$3" "$1"
  local got
  got=$(sha256 "$3")
  [ "$got" = "$2" ] || die "$1 has sha256 $got, not the pinned $2"
}

# empty_dir <dir>: refuses a <dir> that exists and is not an empty directory, and makes it.
empty_dir() {
  if [ -e "$1" ] && { [ ! -d "$1" ] || [ -n "$(ls -A "$1")" ]; }; then
    die "$1 is not an empty directory"
  fi
  mkdir -p "$1"
}

host_target() {
  local os arch
  case $(uname -s) in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die "no release target runs on $(uname -s)" ;;
  esac
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "no release target runs on $(uname -m)" ;;
  esac
  printf '%s/%s\n' "$os" "$arch"
}

release_targets() {
  local targets target
  targets=$(jq -er '.["envoy-infra"] | if length > 0 then .[] else error("lists no envoy-infra target") end' "$targets_file") ||
    die "could not read the release targets of $targets_file"
  for target in $targets; do
    [[ $target =~ ^[a-z0-9]+/[a-z0-9]+$ ]] || die "the release target $target is not <os>/<arch>"
  done
  printf '%s\n' "$targets"
}

version=$(pin .version)
tag=$(pin .pulumiAWS.tag)
# The publish job builds file names from the version, and a version no upstream release can hold
# keeps Pulumi from ever resolving it to a stock plugin.
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+-infra[0-9]+\.[1-9][0-9]*$ ]] ||
  die "pins.json's version $version is not <Pulumi AWS version>-infra<n>.<n>"
[ "${version%%-*}" = "${tag#v}" ] || die "pins.json's version $version is not of the Pulumi AWS tag $tag"
patch_file=$(pin .patch.file)
[[ $patch_file =~ ^[A-Za-z0-9._-]+$ ]] || die "pins.json's patch file $patch_file is not a file name"
[ "$(sha256 "$here/$patch_file")" = "$(pin .patch.sha256)" ] || die "$patch_file is not the patch pins.json pins"
src_name=pulumi-resource-aws-v$version-source
ldflags_proj="-X $module/pkg/version.Version=$version -X $tf_module/version.ProviderVersion=$version"
ldflags="$ldflags_proj -X $tf_module/version.ProviderVersion=v$version -s -w"

sdk_version() {
  local found
  found=$(awk -v m="$sdk_module" '$1 == m { print $2 }' "$root/packages/envoy/infra/go.mod")
  [[ $found =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
    die "packages/envoy/infra/go.mod requires $sdk_module at '$found', not at one vX.Y.Z"
  printf '%s\n' "$found"
}

# Every input that can change an archive's bytes or its notices: each file of this directory, the
# notices script, the Go toolchain the build runs and the AWS SDK version the component requires.
identity_text() {
  local file sdk notices_sha
  sdk=$(sdk_version)
  notices_sha=$(sha256 "$root/scripts/go-third-party-notices.sh")
  printf 'version %s\ngo %s\n%s %s\n' "$version" "$(pin .goVersion)" "$sdk_module" "$sdk"
  printf 'scripts/go-third-party-notices.sh %s\n' "$notices_sha"
  for file in $(cd "$here" && LC_ALL=C ls -1A); do
    [ -f "$here/$file" ] || die "$here/$file is not a file; the source identity reads only files"
    printf 'packages/envoy/infra/aws-provider/%s %s\n' "$file" "$(sha256 "$here/$file")"
  done
}

identity() {
  local text
  text=$(identity_text)
  if command -v sha256sum >/dev/null; then
    printf '%s\n' "$text" | sha256sum | cut -d' ' -f1
  else
    printf '%s\n' "$text" | shasum -a 256 | cut -d' ' -f1
  fi
}

setup_env() {
  local work=$1 go_version
  [ "$(host_target)" = linux/amd64 ] || die "$command runs on a linux/amd64 host; this one is $(host_target)"
  go_version=$(pin .goVersion)
  # -modcacherw lets a work dir be deleted; it changes no build output.
  export GOTOOLCHAIN=go$go_version GOWORK=off GOFLAGS=-modcacherw CGO_ENABLED=0
  export GOPATH=$work/gopath GOMODCACHE=$work/gopath/pkg/mod GOCACHE=$work/cache/go-build
  export HOME=$work/home XDG_CACHE_HOME=$work/cache npm_config_cache=$work/cache/npm YARN_CACHE_FOLDER=$work/cache/yarn
  export PULUMI_SKIP_UPDATE_CHECK=true PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true
  mkdir -p "$HOME" "$GOCACHE" "$work/tools/bin"
  export PATH=$work/tools/bin:$work/tools/node/bin:$work/tools/yarn/bin:$PATH
  [ "$(go env GOVERSION)" = "go$go_version" ] || die "go runs $(go env GOVERSION), not go$go_version"
}

install_node_yarn() {
  local tools=$1/tools got
  mkdir -p "$tools/node" "$tools/yarn"
  fetch "$(jq -er .node.url "$schema_tools")" "$(jq -er .node.sha256 "$schema_tools")" "$tools/node.tar.gz"
  tar -xzf "$tools/node.tar.gz" -C "$tools/node" --strip-components=1
  curl -fsSL --retry 3 -o "$tools/yarn.tgz" "$(jq -er .yarn.url "$schema_tools")"
  got=$(openssl dgst -sha512 -binary "$tools/yarn.tgz" | base64 | tr -d '\n')
  [ "$got" = "$(jq -er .yarn.sha512 "$schema_tools")" ] || die "the yarn package has sha512 $got, not the pinned one"
  tar -xzf "$tools/yarn.tgz" -C "$tools/yarn" --strip-components=1
  chmod +x "$tools/yarn/bin/yarn" "$tools/yarn/bin/yarn.js"
  echo "build.sh: node $(node --version), yarn $(yarn --version)" >&2
}

# Terraform AWS's `make fmt` runs gofmt from `go<.go-version> env GOROOT`, and installs that
# command from golang.org/dl at @latest where it is missing; this one runs the pinned toolchain.
# The shim and PATH name that toolchain's own go: a go of another version switching through
# GOTOOLCHAIN looks up go<version> on PATH first, so a shim that ran plain go would call itself
# back and fail.
install_go_shim() {
  local shim goroot
  goroot=$(go env GOROOT)
  [ -x "$goroot/bin/go" ] || die "go env GOROOT names $goroot, which holds no bin/go"
  shim=$1/tools/bin/go$(pin .goVersion)
  printf '#!/bin/sh\nexec %q "$@"\n' "$goroot/bin/go" >"$shim"
  chmod +x "$shim"
  export PATH=$goroot/bin:$PATH
}

# tree_id <git dir>: the tree of every file there that git does not ignore.
tree_id() {
  git -C "$1" add -A
  git -C "$1" write-tree
}

# clone_tree <tree>: Pulumi AWS's `make upstream`, then the change. Sets prepared_tree and
# terraform_tree.
clone_tree() {
  local tree=$1 file
  git clone --quiet --depth 1 --filter=blob:none --sparse --branch "$tag" "$(pin .pulumiAWS.repository)" "$tree"
  git -C "$tree" sparse-checkout set --no-cone '/*' '!/sdk/' '!/examples/'
  [ "$(git -C "$tree" rev-parse HEAD)" = "$(pin .pulumiAWS.commit)" ] || die "Pulumi AWS $tag is not commit $(pin .pulumiAWS.commit)"
  git -C "$tree" submodule --quiet update --init --depth 1 upstream
  [ "$(git -C "$tree/upstream" rev-parse HEAD)" = "$(pin .terraformAWS.commit)" ] ||
    die "Pulumi AWS $tag's Terraform AWS submodule is not commit $(pin .terraformAWS.commit)"
  [ "$(tr -d '[:space:]' <"$tree/upstream/.go-version")" = "$(pin .goVersion)" ] ||
    die "Terraform AWS's .go-version is not pins.json's goVersion"
  grep -qF "#$(pin .sourceTransformCommit)\"" "$tree/upstream-tools/yarn.lock" ||
    die "upstream-tools/yarn.lock does not resolve tf-patch to pins.json's sourceTransformCommit"
  (cd "$tree" && PROVIDER_VERSION=$version make upstream)
  prepared_tree=$(tree_id "$tree/upstream")
  [ "$prepared_tree" = "$(pin .preparedTerraformTree)" ] ||
    die "Pulumi's patches and transform give the Terraform AWS tree $prepared_tree, not pins.json's preparedTerraformTree"
  git -C "$tree/upstream" apply "$here/$patch_file"
  for file in $(git -C "$tree/upstream" diff --name-only); do
    [ -z "$("$(go env GOROOT)/bin/gofmt" -l "$tree/upstream/$file")" ] || die "$patch_file leaves $file unformatted"
  done
  terraform_tree=$(tree_id "$tree/upstream")
  [ "$terraform_tree" = "$(pin .patchedTerraformTree)" ] ||
    die "$patch_file gives the Terraform AWS tree $terraform_tree, not pins.json's patchedTerraformTree"
}

# The Pulumi CLI and plugins tfgen converts the examples with, installed where Pulumi's Makefile
# points PULUMI_HOME.
install_tfgen_tools() {
  local work=$1 tree=$2 rows kind name plugin_version url sha file
  mkdir -p "$work/tools/pulumi-tfgen" "$work/tools/plugins"
  fetch "$(jq -er .pulumi.url "$schema_tools")" "$(jq -er .pulumi.sha256 "$schema_tools")" "$work/tools/pulumi-tfgen.tar.gz"
  tar -xzf "$work/tools/pulumi-tfgen.tar.gz" -C "$work/tools/pulumi-tfgen"
  rows=$(jq -er '.plugins[] | [.kind, .name, .version, .url, .sha256] | @tsv' "$schema_tools")
  while IFS=$'\t' read -r kind name plugin_version url sha; do
    file=$work/tools/plugins/${url##*/}
    fetch "$url" "$sha" "$file"
    PULUMI_HOME=$tree/.pulumi "$work/tools/pulumi-tfgen/pulumi/pulumi" plugin install "$kind" "$name" "$plugin_version" --file "$file"
  done <<<"$rows"
}

# Pulumi's Makefile: bin/pulumi-tfgen-aws, .make/schema with its exported environment, and the
# minimal schema its build_provider_cmd writes with VERSION=$(VERSION_GENERIC), which its release
# leaves unset.
run_tfgen() {
  local work=$1 tree=$2 changed path
  (cd "$tree/provider" && go build -buildvcs=false -ldflags "$ldflags_proj" -o "$work/bin/pulumi-tfgen-aws" "$module/cmd/pulumi-tfgen-aws")
  (cd "$tree" && env PULUMI_HOME="$tree/.pulumi" PULUMI_CONVERT=1 PULUMI_CONVERT_EXAMPLES_CACHE_DIR="$tree/.pulumi/examples-cache" \
    PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=1 PULUMI_MISSING_DOCS_ERROR=true AWS_REGION=us-west-2 TF_APPEND_USER_AGENT=pulumi \
    PATH="$work/tools/pulumi-tfgen/pulumi:$PATH" "$work/bin/pulumi-tfgen-aws" schema --out "$generated_dir")
  (cd "$tree/provider" && VERSION=$version go generate cmd/pulumi-resource-aws/main.go)
  (cd "$tree" && VERSION='' ./scripts/minimal_schema.sh)
  for path in schema.json schema-embed.json schema-minimal-embed.json bridge-metadata.json runtime-bridge-metadata.json aws-resource-metadata.json; do
    [ -s "$tree/$generated_dir/$path" ] || die "tfgen and go generate wrote no $generated_dir/$path"
  done
  # The build restores generated_dir alone, so any other file tfgen leaves would make its tree differ.
  changed=$(git -C "$tree" status --porcelain=v1 --untracked-files=all --ignore-submodules=all | cut -c4-)
  while IFS= read -r path; do
    [ -z "$path" ] || [[ $path == "$generated_dir/"* ]] || die "tfgen changed $path, outside $generated_dir"
  done <<<"$changed"
}

generated_files() { (cd "$1/$generated_dir" && LC_ALL=C ls -1 -- *.json); }

# check_tree <tree> <source.json>: the tree is the one source.json records.
check_tree() {
  local tree=$1 record=$2 file recorded
  [ "$(tree_id "$tree/upstream")" = "$(jq -er .trees.terraformAWS "$record")" ] ||
    die "$tree's Terraform AWS tree is not the one the source archive records"
  [ "$(tree_id "$tree")" = "$(jq -er .trees.pulumiAWS "$record")" ] ||
    die "$tree's Pulumi AWS tree is not the one the source archive records"
  recorded=$(jq -er '.generated | keys[]' "$record")
  [ "$(generated_files "$tree")" = "$recorded" ] || die "$tree's generated files are not the ones the source archive records"
  for file in $recorded; do
    [ "$(sha256 "$tree/$generated_dir/$file")" = "$(jq -er --arg f "$file" '.generated[$f]' "$record")" ] ||
      die "$generated_dir/$file is not the file the source archive records"
  done
}

# install_control_cli <work>: the Pulumi CLI controls.json pins for this host, for get-schema.
install_control_cli() {
  local dir=$1/tools/pulumi-control target
  target=$(host_target)
  mkdir -p "$dir"
  fetch "$(jq -er --arg t "$target" '.pulumi.archives[$t].url' "$controls")" \
    "$(jq -er --arg t "$target" '.pulumi.archives[$t].sha256' "$controls")" "$dir.tar.gz"
  tar -xzf "$dir.tar.gz" -C "$dir"
  control_cli=$dir/pulumi/pulumi
  control_home=$1/pulumi-control-home
}

# get_schema <binary> <out>: the schema the plugin returns; Pulumi reads a path that starts with
# neither / nor ./ as a package name.
get_schema() {
  case $1 in /*) ;; *) die "get_schema takes an absolute path, not $1" ;; esac
  PULUMI_HOME=$control_home PULUMI_SKIP_UPDATE_CHECK=true PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true \
    "$control_cli" package get-schema "$1" >"$2"
}

# stock_schema <work> <os/arch> <out>: the schema the stock release's plugin returns. Its archive
# holds the binary as ./pulumi-resource-aws, so the archive is unpacked whole.
stock_schema() {
  local dir=$1/stock/${2/\//-}
  mkdir -p "$dir"
  fetch "$(jq -er --arg t "$2" '.stock.archives[$t].url' "$controls")" \
    "$(jq -er --arg t "$2" '.stock.archives[$t].sha256' "$controls")" "$dir.tar.gz"
  tar -xzf "$dir.tar.gz" -C "$dir"
  get_schema "$dir/pulumi-resource-aws" "$3"
}

# compare_stock <stock schema> <fresh schema> <report>
compare_stock() {
  local count
  jq -n --arg command compare --slurpfile old "$1" --slurpfile new "$2" \
    --arg stock_version "$(jq -er .stock.version "$controls")" --arg version "$version" --argjson shown 50 \
    -f "$here/schema.jq" >"$3"
  jq -r '.problems[] | "build.sh: \(.)"' "$3" >&2
  jq -r --arg what "$(basename "$2")" \
    '.structuralDifferences[] | "build.sh: \($what) differs from the stock schema at \(tojson)"' "$3" >&2
  count=$(jq -er '.descriptionDifferences | length' "$3")
  echo "build.sh: $count paths hold descriptions that differ from the stock schema's ($3 lists them)" >&2
  jq -e '.problems == [] and .structuralDifferences == []' "$3" >/dev/null ||
    die "$2 differs from the stock schema beyond the version and the failureThreshold correction"
}

# pack <dir> <archive> <member>...: a gzipped tar that holds the same bytes whoever builds it.
pack() {
  local dir=$1 out=$2
  shift 2
  tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 --mode=u+rw,go+r,go-w --format=gnu \
    -C "$dir" -cf - -- "$@" | gzip -n >"$out"
}

# source_pointer <tree> <source.json>: the SOURCE file of each plugin archive.
source_pointer() {
  local tree=$1 record=$2
  cat <<EOF
pulumi-resource-aws $version

This plugin is Pulumi AWS $tag built with one change to the Terraform AWS provider it compiles in.
Its complete corresponding source is $src_name.tar.gz, released beside this archive: the build
recipe, the change, each modified file in full and every generated file the plugin compiles in.

Pulumi AWS: $(pin .pulumiAWS.repository) commit $(pin .pulumiAWS.commit) (tag $tag), Apache-2.0 (LICENSE)
Terraform AWS: $(git -C "$tree" config -f .gitmodules submodule.upstream.url) commit $(pin .terraformAWS.commit), MPL-2.0 (LICENSE-MPL-2.0)
Pulumi's patch set: patches/*.patch of that Pulumi AWS commit, applied by its scripts/upstream.sh
Pulumi's source transform: tf-patch from $(jq -er '.dependencies["tf-patch"]' "$tree/upstream-tools/package.json") at commit $(pin .sourceTransformCommit), run by that Pulumi AWS commit's upstream-tools
The change: $patch_file (sha256 $(pin .patch.sha256)), from $(pin .patch.upstreamURL)
Modified Terraform AWS files: $(jq -er '.modifiedTerraformAWSFiles | join(", ")' "$record")
Patched Terraform AWS tree: $(jq -er .trees.terraformAWS "$record")
EOF
}

# notices <work> <tree> <os> <arch> <out>: scripts/go-third-party-notices.sh for the plugin, with
# the Terraform AWS module named by its pinned source rather than by the directory go.mod replaces
# it with.
notices() {
  local tree=$2 os=$3 arch=$4 out=$5 raw=$1/notices-$3-$4
  (cd "$tree/provider" && GOOS=$os GOARCH=$arch sh "$root/scripts/go-third-party-notices.sh" "$raw" ./cmd/pulumi-resource-aws)
  awk -v local_line="Source: ../upstream (replaces $tf_module)" \
    -v pinned_line="Source: $tf_module@$(pin .terraformAWS.commit), changed as SOURCE says (replaces $tf_module)" '
    /^Source: / {
      if ($0 == local_line) { print pinned_line; found++; next }
      if (substr($0, 9) ~ /^[.\/~]/) { print "build.sh: THIRD_PARTY_NOTICES names a build path: " $0 > "/dev/stderr"; bad = 1 }
    }
    { print }
    END {
      if (found != 1) print "build.sh: THIRD_PARTY_NOTICES does not name Terraform AWS by its replacement exactly once" > "/dev/stderr"
      exit (found != 1 || bad)
    }' "$raw" >"$out" || die "the notices of $os/$arch name a source by a build path"
}

prepare_cmd() {
  local work='' out='' tree stage file modified=() pulumi_tree generated identity_lines
  while [ $# -gt 0 ]; do
    case $1 in
      --work-dir) work=${2:?--work-dir needs a directory}; shift 2 ;;
      --output-dir) out=${2:?--output-dir needs a directory}; shift 2 ;;
      *) usage ;;
    esac
  done
  [ -n "$work" ] && [ -n "$out" ] || usage
  empty_dir "$work"
  work=$(cd "$work" && pwd)
  mkdir -p "$out"
  out=$(cd "$out" && pwd)
  [ ! -e "$out/$src_name.tar.gz" ] || die "$out/$src_name.tar.gz already exists"
  setup_env "$work"
  install_node_yarn "$work"
  install_go_shim "$work"
  tree=$work/pulumi-aws
  clone_tree "$tree"
  install_tfgen_tools "$work" "$tree"
  run_tfgen "$work" "$tree"
  pulumi_tree=$(tree_id "$tree")
  install_control_cli "$work"
  stock_schema "$work" linux/amd64 "$work/stock-linux-amd64.json"
  compare_stock "$work/stock-linux-amd64.json" "$tree/$generated_dir/schema-embed.json" "$work/schema-comparison.json"

  stage=$work/stage/$src_name
  mkdir -p "$stage/recipe" "$stage/generated/$generated_dir"
  cp "$here/build.sh" "$here/schema.jq" "$pins" "$schema_tools" "$controls" "$here/$patch_file" \
    "$root/scripts/go-third-party-notices.sh" "$stage/recipe/"
  while IFS= read -r file; do
    [ -n "$file" ] || continue
    modified+=("$file")
    mkdir -p "$stage/modified/upstream/$(dirname "$file")"
    cp "$tree/upstream/$file" "$stage/modified/upstream/$file"
  done <<<"$(git -C "$tree/upstream" diff-tree -r --name-only "$prepared_tree" "$terraform_tree")"
  [ ${#modified[@]} -gt 0 ] || die "$patch_file modifies no file"
  cp "$tree/$generated_dir/"*.json "$stage/generated/$generated_dir/"
  grep -q 'Apache License' "$tree/LICENSE" || die "Pulumi AWS's LICENSE is not the Apache License"
  grep -q 'Mozilla Public License Version 2.0' "$tree/upstream/LICENSE" || die "Terraform AWS's LICENSE is not MPL-2.0"
  cp "$tree/LICENSE" "$stage/LICENSE"
  cp "$tree/upstream/LICENSE" "$stage/LICENSE-MPL-2.0"
  cp "$work/schema-comparison.json" "$stage/schema-comparison.json"
  generated=$(for file in $(generated_files "$tree"); do printf '%s\t%s\n' "$file" "$(sha256 "$tree/$generated_dir/$file")"; done |
    jq -R -s 'split("\n") | map(select(length > 0) | split("\t") | {key: .[0], value: .[1]}) | from_entries')
  identity_lines=$(identity_text)
  jq -n --arg version "$version" --arg identity "$(identity)" --arg identityText "$identity_lines" \
    --slurpfile pins "$pins" --slurpfile schemaTools "$schema_tools" --slurpfile controls "$controls" \
    --arg prepared "$prepared_tree" --arg terraform "$terraform_tree" --arg pulumi "$pulumi_tree" \
    --arg modified "$(printf '%s\n' "${modified[@]}")" --argjson generated "$generated" \
    --arg go "$(go env GOVERSION)" --arg node "$(node --version)" --arg yarn "$(yarn --version)" \
    --arg tfgenCLI "$("$work/tools/pulumi-tfgen/pulumi/pulumi" version)" --arg tfgen "$(sha256 "$work/bin/pulumi-tfgen-aws")" \
    --arg controlCLI "$("$control_cli" version)" --slurpfile comparison "$work/schema-comparison.json" '{
      version: $version,
      identity: $identity,
      identityInputs: ($identityText | split("\n")),
      pins: $pins[0],
      schemaTools: $schemaTools[0],
      controls: $controls[0],
      trees: {terraformAWSPrepared: $prepared, terraformAWS: $terraform, pulumiAWS: $pulumi},
      modifiedTerraformAWSFiles: ($modified | split("\n") | map(select(length > 0))),
      generated: $generated,
      tools: {go: $go, node: $node, yarn: $yarn, tfgenPulumiCLI: $tfgenCLI, tfgenSha256: $tfgen, getSchemaPulumiCLI: $controlCLI},
      schemaComparison: {stockVersion: $comparison[0].stockVersion, descriptionDifferences: ($comparison[0].descriptionDifferences | length)}
    }' >"$stage/source.json"
  cat >"$stage/README.md" <<EOF
# pulumi-resource-aws $version: corresponding source

pulumi-resource-aws $version is Pulumi AWS $tag built with $patch_file, one change to the Terraform
AWS provider it compiles in. This archive holds what that build adds to the pinned upstream sources:

- recipe/: build.sh, the pins and the patch, as packages/envoy/infra/aws-provider of the Envoy-infra
  release that carries this archive holds them, with scripts/go-third-party-notices.sh.
- modified/upstream/: each Terraform AWS file the change modifies, in full.
- generated/: every file tfgen and go generate wrote, which the plugin compiles in.
- source.json: the pins, the git trees, the tool versions and the digest of each generated file.
- schema-comparison.json: the comparison with the stock $(jq -er .stock.version "$controls") schema, and each path whose
  description differs from it.
- LICENSE (Pulumi AWS, Apache-2.0) and LICENSE-MPL-2.0 (Terraform AWS).

To build a plugin archive again, from that Envoy-infra release's checkout:

    packages/envoy/infra/aws-provider/build.sh build --work-dir <dir> --output-dir <dir> \\
      --source-archive $src_name.tar.gz --target <os/arch>
EOF
  pack "$work/stage" "$out/$src_name.tar.gz" "$src_name"
  echo "build.sh: wrote $out/$src_name.tar.gz, sha256 $(sha256 "$out/$src_name.tar.gz")" >&2
}

build_cmd() {
  local work='' out='' source_archive='' targets=() allowed target src record tree os arch name dist archive start seconds
  while [ $# -gt 0 ]; do
    case $1 in
      --work-dir) work=${2:?--work-dir needs a directory}; shift 2 ;;
      --output-dir) out=${2:?--output-dir needs a directory}; shift 2 ;;
      --source-archive) source_archive=${2:?--source-archive needs a file}; shift 2 ;;
      --target) targets+=("${2:?--target needs <os/arch>}"); shift 2 ;;
      *) usage ;;
    esac
  done
  [ -n "$work" ] && [ -n "$out" ] && [ -n "$source_archive" ] && [ ${#targets[@]} -gt 0 ] || usage
  allowed=$(release_targets)
  for target in "${targets[@]}"; do
    grep -qxF -- "$target" <<<"$allowed" || die "$target is not a release target of $targets_file"
  done
  [ "$(printf '%s\n' "${targets[@]}" | sort | uniq -d)" = "" ] || die "a target is named twice"
  [ "$(basename "$source_archive")" = "$src_name.tar.gz" ] || die "$source_archive is not $src_name.tar.gz"
  [ -f "$source_archive" ] || die "$source_archive is not a file"
  source_archive=$(cd "$(dirname "$source_archive")" && pwd)/$src_name.tar.gz
  mkdir -p "$work" "$out"
  work=$(cd "$work" && pwd)
  out=$(cd "$out" && pwd)
  setup_env "$work"
  src=$work/source
  rm -rf "$src"
  mkdir -p "$src"
  tar -xzf "$source_archive" -C "$src"
  record=$src/$src_name/source.json
  [ "$(jq -er .identity "$record")" = "$(identity)" ] ||
    die "$source_archive was prepared from other inputs than this checkout's (build.sh identity)"
  tree=$work/pulumi-aws
  if [ ! -d "$tree" ]; then
    install_node_yarn "$work"
    install_go_shim "$work"
    clone_tree "$tree"
    cp "$src/$src_name/generated/$generated_dir/"*.json "$tree/$generated_dir/"
  fi
  check_tree "$tree" "$record"
  mkdir -p "$work/records"
  for target in "${targets[@]}"; do
    os=${target%/*}
    arch=${target#*/}
    name=$os-$arch
    archive=$out/pulumi-resource-aws-v$version-$name.tar.gz
    [ ! -e "$archive" ] || die "$archive already exists"
    dist=$work/dist/$name
    rm -rf "$dist"
    mkdir -p "$dist"
    start=$SECONDS
    (cd "$tree/provider" && GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false -ldflags "$ldflags" \
      -o "$dist/pulumi-resource-aws" "$module/cmd/pulumi-resource-aws")
    seconds=$((SECONDS - start))
    cp "$tree/LICENSE" "$dist/LICENSE"
    cp "$tree/upstream/LICENSE" "$dist/LICENSE-MPL-2.0"
    source_pointer "$tree" "$record" >"$dist/SOURCE"
    notices "$work" "$tree" "$os" "$arch" "$dist/THIRD_PARTY_NOTICES"
    # shellcheck disable=SC2086 # archive_files is a list of plain file names
    pack "$dist" "$archive" $archive_files
    jq -n --arg target "$target" --argjson seconds "$seconds" --arg go "$(go env GOVERSION)" \
      --arg binary "$(sha256 "$dist/pulumi-resource-aws")" --arg archive "$(sha256 "$archive")" \
      --arg name "$(basename "$archive")" \
      '{target: $target, seconds: $seconds, go: $go, binarySha256: $binary, archive: $name, archiveSha256: $archive}' \
      >"$work/records/$name.json"
    echo "build.sh: built $target in ${seconds}s: $archive" >&2
  done
}

verify_cmd() {
  local work='' source_archive='' archive='' name target dir members embedded differences
  while [ $# -gt 0 ]; do
    case $1 in
      --work-dir) work=${2:?--work-dir needs a directory}; shift 2 ;;
      --source-archive) source_archive=${2:?--source-archive needs a file}; shift 2 ;;
      --archive) archive=${2:?--archive needs a file}; shift 2 ;;
      *) usage ;;
    esac
  done
  [ -n "$work" ] && [ -n "$source_archive" ] && [ -n "$archive" ] || usage
  name=$(basename "$archive")
  [[ $name =~ ^pulumi-resource-aws-v(.+)-([a-z0-9]+)-([a-z0-9]+)\.tar\.gz$ ]] || die "$archive is not a plugin archive"
  [ "${BASH_REMATCH[1]}" = "$version" ] || die "$archive is not of version $version"
  target=${BASH_REMATCH[2]}/${BASH_REMATCH[3]}
  [ "$(host_target)" = "$target" ] || die "verify runs the $target binary, on a $target host; this one is $(host_target)"
  mkdir -p "$work"
  work=$(cd "$work" && pwd)
  dir=$work/verify-${target/\//-}
  rm -rf "$dir"
  mkdir -p "$dir"
  members=$(tar -tzf "$archive" | LC_ALL=C sort | tr '\n' ' ')
  [ "$members" = "$archive_files " ] || die "$archive holds $members, not $archive_files"
  tar -xzf "$archive" -C "$dir"
  [ -x "$dir/pulumi-resource-aws" ] || die "$archive's pulumi-resource-aws is not executable"
  tar -xzf "$source_archive" -C "$dir" "$src_name/generated/$generated_dir/schema-embed.json"
  embedded=$dir/$src_name/generated/$generated_dir/schema-embed.json
  install_control_cli "$work"
  get_schema "$dir/pulumi-resource-aws" "$dir/returned.json"
  differences=$(jq -n --arg command same --slurpfile old "$embedded" --slurpfile new "$dir/returned.json" \
    --argjson shown 50 -f "$here/schema.jq")
  [ "$(jq -r length <<<"$differences")" = 0 ] ||
    die "the schema $name's binary returns differs from the embedded one at $(jq -c . <<<"$differences")"
  if [ "${target%/*}" = linux ]; then
    stock_schema "$work" "$target" "$dir/stock.json"
    compare_stock "$dir/stock.json" "$dir/returned.json" "$work/schema-comparison-${target/\//-}.json"
  fi
  echo "build.sh: $name returns the schema prepare embedded" >&2
}

record_cmd() {
  local source_archive='' records='' out='' source_json target file files=() result
  while [ $# -gt 0 ]; do
    case $1 in
      --source-archive) source_archive=${2:?--source-archive needs a file}; shift 2 ;;
      --records) records=${2:?--records needs a directory}; shift 2 ;;
      --output-dir) out=${2:?--output-dir needs a directory}; shift 2 ;;
      *) usage ;;
    esac
  done
  [ -n "$source_archive" ] && [ -n "$records" ] && [ -n "$out" ] || usage
  [ "$(basename "$source_archive")" = "$src_name.tar.gz" ] || die "$source_archive is not $src_name.tar.gz"
  result=$out/pulumi-resource-aws-v$version-build.json
  [ ! -e "$result" ] || die "$result already exists"
  source_json=$(tar -xzOf "$source_archive" "$src_name/source.json")
  for target in $(release_targets); do
    file=$records/${target/\//-}.json
    [ -f "$file" ] || die "no build record of $target in $records"
    [ "$(jq -er .target "$file")" = "$target" ] || die "$file is not the record of $target"
    [ "$(jq -er .archiveSha256 "$file")" = "$(sha256 "$out/$(jq -er .archive "$file")")" ] ||
      die "$file does not record the archive in $out"
    files+=("$file")
  done
  jq -n --argjson source "$source_json" --arg name "$(basename "$source_archive")" --arg sha "$(sha256 "$source_archive")" \
    --argjson targets "$(jq -s 'sort_by(.target)' "${files[@]}")" '{
      version: $source.version,
      identity: $source.identity,
      sourceArchive: {name: $name, sha256: $sha},
      trees: $source.trees,
      tools: $source.tools,
      targets: $targets
    }' >"$result"
  echo "build.sh: wrote $result" >&2
}

reuse_cmd() {
  local out='' repository='' check=false names target found prior pattern_args=() name line recorded current signer
  while [ $# -gt 0 ]; do
    case $1 in
      --output-dir) out=${2:?--output-dir needs a directory}; shift 2 ;;
      --repository) repository=${2:?--repository needs owner/name}; shift 2 ;;
      --check) check=true; shift ;;
      *) usage ;;
    esac
  done
  [ -n "$out" ] && [ -n "$repository" ] || usage
  [[ $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || die "$repository is not owner/name"
  empty_dir "$out"
  names=$src_name.tar.gz
  if ! $check; then
    for target in $(release_targets); do
      names="$names pulumi-resource-aws-v$version-${target/\//-}.tar.gz"
    done
    names="$names pulumi-resource-aws-v$version-build.json"
  fi
  # The version check above leaves the asset name nothing jq would read as code.
  found=$(gh api --paginate "repos/$repository/releases?per_page=100" --jq \
    ".[] | select(.draft == false and (.tag_name | startswith(\"envoy-infra-v\")) and any(.assets[]; .name == \"$src_name.tar.gz\")) | [.published_at, .tag_name] | @tsv")
  prior=$(printf '%s\n' "$found" | LC_ALL=C sort -r | awk -F '\t' 'NF == 2 && !seen++ { print $2 }')
  if [ -z "$prior" ]; then
    echo "build.sh: no envoy-infra release holds pulumi-resource-aws $version" >&2
    echo mode=build
    return
  fi
  for name in $names SHA256SUMS; do
    pattern_args+=(--pattern "$name")
  done
  gh release download "$prior" --repo "$repository" --dir "$out" "${pattern_args[@]}"
  [ -f "$out/SHA256SUMS" ] || die "envoy-infra release $prior has no SHA256SUMS"
  signer=${GITHUB_SERVER_URL:-https://github.com}/$repository/.github/workflows/release-envoy-infra.yaml@refs/heads/main
  for name in $names; do
    [ -f "$out/$name" ] ||
      die "envoy-infra release $prior holds pulumi-resource-aws $version without $name; give pins.json a version no release holds"
    line=$(awk -v n="$name" '$2 == n' "$out/SHA256SUMS")
    [ -n "$line" ] && [ "$(printf '%s\n' "$line" | wc -l)" -eq 1 ] || die "$prior's SHA256SUMS does not list $name once"
    [ "${line%% *}" = "$(sha256 "$out/$name")" ] || die "$name of $prior does not match its SHA256SUMS"
    gh attestation verify "$out/$name" --repo "$repository" --cert-identity "$signer" \
      --source-ref refs/heads/main --deny-self-hosted-runners >&2
  done
  rm "$out/SHA256SUMS"
  recorded=$(tar -xzOf "$out/$src_name.tar.gz" "$src_name/source.json" | jq -er .identity)
  current=$(identity)
  [ "$recorded" = "$current" ] ||
    die "envoy-infra release $prior holds pulumi-resource-aws $version built from other inputs (identity $recorded, this checkout's $current); give pins.json a version no release holds"
  echo "build.sh: envoy-infra release $prior holds pulumi-resource-aws $version from these inputs" >&2
  echo mode=reuse
  echo "tag=$prior"
}

command=${1:-}
[ $# -eq 0 ] || shift
case $command in
  prepare) prepare_cmd "$@" ;;
  build) build_cmd "$@" ;;
  verify) verify_cmd "$@" ;;
  record) record_cmd "$@" ;;
  identity)
    [ $# -eq 0 ] || usage
    echo "version=$version"
    echo "identity=$(identity)"
    ;;
  reuse) reuse_cmd "$@" ;;
  *) usage ;;
esac
