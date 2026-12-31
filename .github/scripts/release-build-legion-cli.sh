#!/usr/bin/env bash
set -euo pipefail
umask 022

error() { printf 'release-build-legion-cli.sh: %s\n' "$*" >&2; exit 2; }
usage='usage: release-build-legion-cli.sh --version <V> --out <dir> [--target <goos>/<goarch>]... [--no-notices] [--no-pack]'
version_set=false
out=
targets=()
notices=true
pack=true
while (( $# > 0 )); do
  case $1 in
    --version) [[ $# -ge 2 ]] || error "$usage"; version=$2; version_set=true; shift 2 ;;
    --out) [[ $# -ge 2 ]] || error "$usage"; out=$2; shift 2 ;;
    --target) [[ $# -ge 2 ]] || error "$usage"; targets+=("$2"); shift 2 ;;
    --no-notices) notices=false; shift ;;
    --no-pack) pack=false; shift ;;
    *) error "$usage" ;;
  esac
done
[[ $version_set == true && -n $out ]] || error "$usage"

root=$(pwd -P)
list=.github/legion-cli.json
names=$(jq -er '.binaries | keys | join("\n")' "$list")
[[ -n $names ]] || error "$list lists no binaries"
malformed=$(jq -r '.binaries | to_entries | map(select(.value |
  type != "object" or (.package | type) != "string" or (.stamp | type) != "string" or
  (.plugins | type) != "array" or any(.plugins[]; type != "string") or
  (.image | type) != "boolean" or (.floating | type) != "boolean"
) | .key) | join(", ")' "$list")
[[ -z $malformed ]] || error "$list: $malformed needs a package, a stamp, a plugins list, and image and floating booleans"
mapfile -t names <<< "$names"
if (( ${#targets[@]} == 0 )); then
  configured=$(jq -er '.targets | keys | join("\n")' "$list")
  [[ -n $configured ]] || error "$list lists no targets"
  mapfile -t targets <<< "$configured"
fi
for target in "${targets[@]}"; do
  jq -e --arg target "$target" '.targets | has($target)' "$list" >/dev/null || error "$list does not list target $target"
done

modules=() packages=() stamps=()
for name in "${names[@]}"; do
  package=$(jq -er --arg name "$name" '.binaries[$name].package' "$list")
  package_dir=$(cd -- "$package" && pwd -P)
  module=$package_dir
  while [[ ! -f $module/go.mod ]]; do
    [[ $module != "$root" && $module != / ]] || error "$package is not in a Go module"
    module=$(dirname -- "$module")
  done
  modules+=("$module")
  if [[ $module == "$package_dir" ]]; then
    packages+=(.)
  else
    packages+=("./${package_dir#"$module"/}")
  fi
  stamps+=("$(jq -er --arg name "$name" '.binaries[$name].stamp' "$list")")
done
mapfile -t notice_modules < <(printf '%s\n' "${modules[@]}" | LC_ALL=C sort -u)
programs=$(jq -er '.binaries | keys | join(", ")' "$list")
npm_version=${version:-0.0.0-dev}

if [[ $pack == true ]]; then
  bun_version=$(bun --version)
  [[ $bun_version == "$(<.bun-version)" ]] || error "bun $bun_version is installed, use bun $(<.bun-version) to pack the packages"
fi

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
work=$(mktemp -d "$out/.legion-cli.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/npm"
if [[ $pack == true ]]; then
  mkdir "$work/assets"
fi

for target in "${targets[@]}"; do
  os=${target%/*}
  arch=${target#*/}
  cpu=$arch
  [[ $arch != amd64 ]] || cpu=x64
  package_dir="$work/npm/legion-cli-$os-$cpu"
  [[ ! -d $package_dir ]] || continue
  mkdir -p "$package_dir/bin"
  echo "Building $target ($programs)"

  for index in "${!names[@]}"; do
    name=${names[$index]}
    ldflags=()
    if [[ -n $version ]]; then
      ldflags=(-ldflags "-X ${stamps[$index]}=$version")
    fi
    (
      cd "${modules[$index]}"
      CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false \
        "${ldflags[@]}" -o "$package_dir/bin/$name" "${packages[$index]}"
    )
    chmod 0755 "$package_dir/bin/$name"
  done

  jq -n --arg name "@sjawhar/legion-cli-$os-$cpu" --arg version "$npm_version" \
    --arg description "Legion CLI binaries for $os/$cpu: $programs" --arg os "$os" --arg cpu "$cpu" \
    --arg repository "https://github.com/${GITHUB_REPOSITORY:-cybermonklabs/legion}" '
      {$name, $version, $description, license: "Apache-2.0", repository: {type: "git", url: $repository},
       os: [$os], cpu: [$cpu], files: ["bin", "THIRD_PARTY_NOTICES"]}
    ' > "$package_dir/package.json"
  printf "# Legion CLI for %s/%s\n\nThis package supplies %s in \`bin/\`.\n" \
    "$os" "$cpu" "$programs" > "$package_dir/README.md"
  cp -- "$root/LICENSE" "$package_dir/LICENSE"

  if [[ $notices == true ]]; then
    for module in "${notice_modules[@]}"; do
      module_packages=()
      for index in "${!packages[@]}"; do
        if [[ ${modules[$index]} == "$module" ]]; then
          module_packages+=("${packages[$index]}")
        fi
      done
      (
        cd "$module"
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "$root/scripts/go-third-party-notices.sh" \
          "$work/THIRD_PARTY_NOTICES" "${module_packages[@]}"
      )
      cat "$work/THIRD_PARTY_NOTICES" >> "$package_dir/THIRD_PARTY_NOTICES"
    done
  fi

  if [[ $pack == true ]]; then
    mkdir -p "$work/legion-cli"
    cp -pR "$package_dir/bin" "$work/legion-cli/"
    if [[ $notices == true ]]; then
      cp -- "$package_dir/THIRD_PARTY_NOTICES" "$work/legion-cli/"
    fi
    LC_ALL=C tar --sort=name --format=ustar --numeric-owner --owner=0 --group=0 --mtime=@0 \
      -czf "$work/assets/legion-cli-$os-$arch.tar.gz" -C "$work" legion-cli
    rm -rf "$work/legion-cli"
    (cd "$package_dir" && bun pm pack --ignore-scripts --quiet --destination "$work/assets")
  fi
done

if [[ $pack == true ]]; then
  (export LC_ALL=C; cd "$work/assets" && sha256sum -- *.tar.gz *.tgz > SHA256SUMS)
  rm -rf "$out/assets"
  mv "$work/assets" "$out/assets"
fi
rm -rf "$out/npm"
mv "$work/npm" "$out/npm"
