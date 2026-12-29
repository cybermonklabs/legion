#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

go_file() {
  mkdir -p "$(dirname "$work/$1")"
  {
    [ "$#" -eq 1 ] || printf '//go:build %s\n\n' "$2"
    echo 'package fixture'
  } > "$work/$1"
}

run() {
  local module=$1 goos=$2 goarch=$3
  shift 3
  status=0
  out=$(PYTHONDONTWRITEBYTECODE=1 python3 "$script_dir/go_build_tags.py" "$work/$module" "$goos" "$goarch" "$@" 2>&1) || status=$?
}

missing() {
  sed -n "s|^go_build_tags.py: no tag set of this vet builds $work/tagged/\(.*\), whose build constraint names .*|\1|p" <<<"$out"
}

surplus() {
  sed -n "s|^go_build_tags.py: this vet's tag sets name \(.*\), which no build constraint of the module names$|\1|p" <<<"$out"
}

for module in tagged many latin; do
  mkdir "$work/$module"
  printf 'module example.com/%s\n\ngo 1.21\n' "$module" > "$work/$module/go.mod"
done
go_file tagged/extra/off.go '!extra'
go_file tagged/extra/on.go extra
go_file tagged/feature/off.go '!feature'
go_file tagged/feature/on.go feature
go_file tagged/layout/layout.go
go_file tagged/layout/oracle_linux_test.go oracle
go_file tagged/plain/norace.go '!race'
go_file tagged/plain/plain.go
for file in feature/off.go plain/plain.go; do
  printf '\nimport _ "example.com/absent"\n' >> "$work/tagged/$file"
done
go_file many/g.go g
go_file many/many.go 'a && b && c && d && e && f && !g'
printf '// caf\351\npackage fixture\n' > "$work/latin/latin.go"

echo "case: the derived sets build each file that needs a tag on or off, also one with an import no module provides"
run tagged darwin arm64
check "prints one flag for each set" "$(is "$status:$out" $'0:-tags=extra,feature,oracle\n-tags=oracle')"

echo "case: configured sets that build every file pass"
run tagged darwin arm64 --covers extra,feature,oracle oracle
check "exits 0" "$(is "$status" 0)"

echo "case: configured sets that miss a file fail"
run tagged darwin arm64 --covers extra,feature,oracle feature,oracle
check "exits 1" "$(is "$status" 1)"
check "names the missed file alone" "$(is "$(missing)" feature/off.go)"
check "names no surplus tag" "$(is "$(surplus)" '')"
check "prints a set that builds the missed file" "$(contains "$out" '^  oracle$')"

echo "case: a file that the platform never builds is missed only where the platform builds it"
run tagged darwin arm64 --covers extra,feature ''
check "darwin exits 0 with no set for the Linux file" "$(is "$status" 0)"
run tagged linux amd64 --covers extra,feature ''
check "linux exits 1" "$(is "$status" 1)"
check "linux names the Linux file alone" "$(is "$(missing)" layout/oracle_linux_test.go)"

echo "case: a configured tag that no constraint names fails"
run tagged darwin arm64 --covers extra,feature,oracle oracle,unused
check "exits 1" "$(is "$status" 1)"
check "names the surplus tag alone" "$(is "$(surplus)" unused)"
check "names no missed file" "$(is "$(missing)" '')"

echo "case: a configured toolchain name fails and hides the file that needs it off"
run tagged darwin arm64 --covers extra,feature,oracle,race oracle,race
check "exits 1" "$(is "$status" 1)"
check "names the toolchain name as surplus" "$(is "$(surplus)" race)"
check "names the hidden file alone" "$(is "$(missing)" plain/norace.go)"

echo "case: no configured set misses every file that the platform builds"
run tagged darwin arm64 --covers
check "exits 1" "$(is "$status" 1)"
check "names the files with a tag and the files without one" "$(is "$(missing)" \
  $'extra/off.go\nextra/on.go\nfeature/off.go\nfeature/on.go\nlayout/layout.go\nplain/norace.go\nplain/plain.go')"

echo "case: a scan under other tags lists again only the directories whose files name a changed tag"
mkdir "$work/counting-go"
cat > "$work/counting-go/go" <<SH
#!/bin/sh
[ "\$1" != list ] || printf '%s\n' "\$@" >> "$work/listed"
exec "$(command -v go)" "\$@"
SH
chmod +x "$work/counting-go/go"
PATH="$work/counting-go:$PATH" run tagged linux amd64 --covers extra,feature,oracle oracle
check "exits 0" "$(is "$status" 0)"
check "lists extra and feature again, and neither layout nor plain" \
  "$(is "$(grep '^\./' "$work/listed" | sort | uniq -d)" $'./extra\n./feature')"

echo "case: a file with too many tags to search is refused even where the configured sets build it"
run many darwin arm64 --covers a,b,c,d,e,f a,b,c,d,e,f,g
check "exits 1" "$(is "$status" 1)"
check "names the file and its count of tags" "$(contains "$out" "^go_build_tags.py: $work/many/many.go names 7 tags,")"

echo "case: a file that is not UTF-8 is refused"
run latin darwin arm64 --covers ''
check "exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "^go_build_tags.py: $work/latin/latin.go is no UTF-8 Go source")"

summary "go_build_tags.py derives a module's tag sets and holds a vet's configured sets to them"
