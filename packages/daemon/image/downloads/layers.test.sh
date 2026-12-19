#!/usr/bin/env bash
# Tests the download layers of packages/daemon/image/downloads/BUILD.bazel against the paths,
# owners and modes the worker image main publishes holds for them (packages/daemon/docker/
# worker.Dockerfile's toolchain, tools and bazel stages and its runtime stage's copies of them).
#
# - Layer 4, /opt/go, holds the SDK's go, gofmt, pkg/, LICENSE and the whole of src/, the standard
#   library's tests, test data and test-only packages among them, and the image's go.env, whose
#   GOPROXY line is the warm module cache's and which ends with CGO_ENABLED=0. It drops api/, doc/,
#   lib/, misc/, test/, VERSION, CONTRIBUTING.md, PATENTS, README.md, SECURITY.md and
#   codereview.cfg.
# - Layer 5, /opt/node, holds the node row's archive with its bin/npm, bin/npx and bin/corepack
#   links, each to the script it names in lib/.
# - Layer 6, /opt/aws-cli, holds the layout aws/install writes under v2/<the row's version>, with
#   v2/current linked to that directory by its absolute path, and the install.json it writes.
# - Layer 9's tar holds uv, uvx, kubectl, yq, jq, agent-browser with its skills, the chromium
#   launcher and its pin, and the /usr/local/bin links of the tools under /opt.
# - Layer 11 holds Bun, jj, gh, gh-stack, mise and bazelisk with bazelisk's home and
#   ~/.bazeliskrc, and writes no parent directory, so /home/legion keeps its owner.
# - Layers 13, 14 and 17 hold /opt/omp, /usr/local/bin/legion-testpg at 0555 and Claude Code's pin.
#
# Every entry is root's; a tree from a pinned archive keeps the archive's 0755 and 0644.
#
# Usage: layers.test.sh <bsdtar> <aws version file> <bazel row file> <chromium version>
#   <chromium sha256> <go> <node> <aws> <small> <tools> <omp> <testpg> <claude code pin>,
#   bsdtar and the two files as rlocation paths, each layer from the harness's root.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1 aws_version_file=$TEST_SRCDIR/$2 bazel_row=$TEST_SRCDIR/$3
chromium_version=$4 chromium_sha256=$5
go=$PWD/$6 node=$PWD/$7 aws=$PWD/$8 small=$PWD/$9 tools=$PWD/${10} omp=$PWD/${11} testpg=$PWD/${12}
claude=$PWD/${13}
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/layers.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}

# listing <tar>: the tar's entries, sorted, one a line: `<type> <mode> <uid>:<gid> <path>`, with
# ` -> <target>` for a link, the type d, f or l, the mode in four octal digits, and the path with
# no leading ./ and mtree's escapes (a space is \040).
listing() {
  "$bsdtar" -cf - --format=mtree --options '!all,type,mode,uid,gid,link' "@$1" | awk '
    /^#/ || NF == 0 { next }
    {
      path = $1
      sub(/^\.\//, "", path)
      split("", v)
      for (i = 2; i <= NF; i++) {
        key = $i; sub(/=.*/, "", key)
        value = $i; sub(/^[^=]*=/, "", value)
        v[key] = value
      }
      type = v["type"] == "dir" ? "d" : v["type"] == "file" ? "f" : v["type"] == "link" ? "l" : v["type"]
      mode = v["mode"]
      while (length(mode) < 4) mode = "0" mode
      line = type " " mode " " v["uid"] ":" v["gid"] " " path
      if (type == "l") line = line " -> " v["link"]
      print line
    }' | LC_ALL=C sort
}

# exact <case> <file> <want>...: the file's lines are exactly the wanted ones.
exact() {
  local name=$1 file=$2 out
  shift 2
  printf '%s\n' "$@" | LC_ALL=C sort > "$work/want"
  if out=$(diff "$work/want" "$file"); then
    pass "$name"
  else
    fail "$name: the entries differ from the wanted ones (< wanted only, > layer only):"
    echo "$out"
  fi
}

# every <case> <file> <awk condition>: each line meets the condition, over the fields $1 type, $2
# mode, $3 owner, $4 path and $6 a link's target.
every() {
  local bad
  bad=$(awk "!($3)" "$2")
  if [ -z "$bad" ]; then pass "$1"; else
    fail "$1: these entries do not:"
    echo "$bad" | head -20
  fi
}

# none <case> <file> <regular expression>: no path matches it.
none() {
  local hits
  hits=$(awk -v re="$3" '$4 ~ re { print $4 }' "$2")
  if [ -z "$hits" ]; then pass "$1"; else
    fail "$1: $(echo "$hits" | wc -l) paths do, the first: $(echo "$hits" | head -3 | tr '\n' ' ')"
  fi
}

# matching <file> <regular expression>: the lines whose path matches it. awk reads the expression
# as a string, so a literal dot is written [.].
matching() { awk -v re="$2" '$4 ~ re' "$1"; }

# children <file> <directory>: the names directly under the directory, sorted, space-separated.
children() {
  awk -v dir="$2/" 'index($4, dir) == 1 { rest = substr($4, length(dir) + 1); if (rest !~ /\//) print rest }' "$1" |
    LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//'
}

# same <case> <want> <got>: the two strings are equal.
same() {
  if [ "$2" = "$3" ]; then pass "$1"; else fail "$1: want '$2', got '$3'"; fi
}

# holds <tar> <path>: that entry's bytes.
holds() { "$bsdtar" -xOf "$1" "$2"; }

root_tree='$3 == "0:0" && (($1 == "d" && $2 == "0755") || ($1 == "f" && ($2 == "0644" || $2 == "0755")))'

# Layer 4.
listing "$go" > "$work/go"
every "layer 4: every entry is root's, each directory 0755 and each file 0644 or 0755" "$work/go" "$root_tree"
same "layer 4: /opt/go holds the SDK's bin/, pkg/, src/ and LICENSE, and go.env" \
  "LICENSE bin go.env pkg src" "$(children "$work/go" opt/go)"
for dropped in api doc lib misc test VERSION CONTRIBUTING.md PATENTS README.md SECURITY.md codereview.cfg; do
  none "layer 4: /opt/go/$dropped is dropped" "$work/go" "^opt/go/$dropped(/|\$)"
done
matching "$work/go" '^opt/go/(bin/.*|go[.]env|LICENSE|pkg/tool/linux_amd64/compile|pkg/include/textflag[.]h|src/fmt/print[.]go|src/make[.]bash)$' > "$work/go-named"
exact "layer 4: go and gofmt, the compiler, make.bash and LICENSE keep their modes, and go.env is 0644" "$work/go-named" \
  'f 0755 0:0 opt/go/bin/go' 'f 0755 0:0 opt/go/bin/gofmt' 'f 0644 0:0 opt/go/go.env' \
  'f 0644 0:0 opt/go/LICENSE' 'f 0755 0:0 opt/go/pkg/tool/linux_amd64/compile' \
  'f 0644 0:0 opt/go/pkg/include/textflag.h' 'f 0644 0:0 opt/go/src/fmt/print.go' \
  'f 0755 0:0 opt/go/src/make.bash'
matching "$work/go" '^opt/go/src/(fmt/fmt_test[.]go|archive/tar/testdata/gnu[.]tar|embed/internal/embedtest/testdata/[.]hidden/fortune[.]txt|net/internal/socktest/switch[.]go)$' > "$work/go-tests"
exact "layer 4: src/ holds the standard library's tests, test data, hidden test data and test-only packages" "$work/go-tests" \
  'f 0644 0:0 opt/go/src/archive/tar/testdata/gnu.tar' \
  'f 0644 0:0 opt/go/src/embed/internal/embedtest/testdata/.hidden/fortune.txt' \
  'f 0644 0:0 opt/go/src/fmt/fmt_test.go' 'f 0644 0:0 opt/go/src/net/internal/socktest/switch.go'
holds "$go" opt/go/go.env > "$work/go.env"
same "layer 4: go.env's one GOPROXY line is the warm module cache's" \
  'GOPROXY=file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct' \
  "$(grep '^GOPROXY=' "$work/go.env")"
same "layer 4: go.env ends with CGO_ENABLED=0" CGO_ENABLED=0 "$(tail -n 1 "$work/go.env")"

# Layer 5.
listing "$node" > "$work/node"
every "layer 5: every entry is root's, each directory 0755 and each file 0644 or 0755, but the bin/ links" \
  "$work/node" "$root_tree"' || ($1 == "l" && $2 == "0777" && $3 == "0:0" && $4 ~ /^opt\/node\/bin\//)'
same "layer 5: /opt/node holds the archive's top level" "CHANGELOG.md LICENSE README.md bin include lib share" \
  "$(children "$work/node" opt/node)"
matching "$work/node" '^opt/node/bin/' > "$work/node-bin"
exact "layer 5: bin/ holds node and the archive's three links" "$work/node-bin" \
  'l 0777 0:0 opt/node/bin/corepack -> ../lib/node_modules/corepack/dist/corepack.js' \
  'f 0755 0:0 opt/node/bin/node' \
  'l 0777 0:0 opt/node/bin/npm -> ../lib/node_modules/npm/bin/npm-cli.js' \
  'l 0777 0:0 opt/node/bin/npx -> ../lib/node_modules/npm/bin/npx-cli.js'
matching "$work/node" '^opt/node/lib/node_modules/(npm/bin/np[mx]-cli[.]js|corepack/dist/(corepack|pnpm|pnpx|yarn|yarnpkg)[.]js)$' > "$work/node-scripts"
exact "layer 5: each script a link of layer 5 or 9 names is in the tree" "$work/node-scripts" \
  'f 0755 0:0 opt/node/lib/node_modules/corepack/dist/corepack.js' \
  'f 0755 0:0 opt/node/lib/node_modules/corepack/dist/pnpm.js' \
  'f 0755 0:0 opt/node/lib/node_modules/corepack/dist/pnpx.js' \
  'f 0755 0:0 opt/node/lib/node_modules/corepack/dist/yarn.js' \
  'f 0755 0:0 opt/node/lib/node_modules/corepack/dist/yarnpkg.js' \
  'f 0755 0:0 opt/node/lib/node_modules/npm/bin/npm-cli.js' \
  'f 0755 0:0 opt/node/lib/node_modules/npm/bin/npx-cli.js'

# Layer 6.
aws_version=$(cat "$aws_version_file")
v=opt/aws-cli/v2/$aws_version
listing "$aws" > "$work/aws"
every "layer 6: every entry is root's, each directory 0755 and each file 0644 or 0755, but the three links" \
  "$work/aws" "$root_tree"' || ($1 == "l" && $2 == "0777" && $3 == "0:0")'
awk -v dist="$v/dist/" 'index($4, dist) != 1' "$work/aws" > "$work/aws-layout"
exact "layer 6: aws/install's layout under v2/$aws_version, with v2/current linked to it" "$work/aws-layout" \
  'd 0755 0:0 opt' 'd 0755 0:0 opt/aws-cli' 'd 0755 0:0 opt/aws-cli/v2' "d 0755 0:0 $v" \
  "d 0755 0:0 $v/bin" "l 0777 0:0 $v/bin/aws -> ../dist/aws" \
  "l 0777 0:0 $v/bin/aws_completer -> ../dist/aws_completer" "d 0755 0:0 $v/dist" \
  "l 0777 0:0 opt/aws-cli/v2/current -> /$v"
matching "$work/aws" "^$v/dist/(aws|aws_completer|awscli/data/install[.]json)\$" > "$work/aws-named"
exact "layer 6: the two programs bin/ links name, and install.json" "$work/aws-named" \
  "f 0755 0:0 $v/dist/aws" "f 0755 0:0 $v/dist/aws_completer" "f 0644 0:0 $v/dist/awscli/data/install.json"
same "layer 6: install.json names /opt/aws-cli and /usr/local/bin, where aws/install would install and link" \
  "$(printf '{\n  "install_dir": "/opt/aws-cli",\n  "bin_dir": "/usr/local/bin"\n}')" "$(holds "$aws" "$v/dist/awscli/data/install.json")"

# Layer 9's tar.
listing "$small" > "$work/small"
awk '$4 !~ /^opt\/agent-browser\/skill(s|-data)(\/|$)/' "$work/small" > "$work/small-programs"
exact "layer 9: the downloads, the launcher and pin, and the links of the tools under /opt" "$work/small-programs" \
  'd 0755 0:0 opt' 'd 0755 0:0 opt/agent-browser' 'f 0644 0:0 opt/agent-browser/LICENSE' \
  'd 0755 0:0 opt/agent-browser/bin' 'f 0755 0:0 opt/agent-browser/bin/agent-browser' \
  'f 0755 0:0 opt/agent-browser/bin/agent-browser-linux-x64' \
  'd 0755 0:0 opt/chromium-launcher' 'd 0755 0:0 opt/chromium-launcher/bin' \
  'f 0755 0:0 opt/chromium-launcher/bin/chromium' 'f 0755 0:0 opt/chromium-launcher/bin/chromium-install' \
  'f 0444 0:0 opt/chromium-launcher/pin' \
  'd 0755 0:0 usr' 'd 0755 0:0 usr/bin' 'f 0755 0:0 usr/bin/jq' 'd 0755 0:0 usr/local' 'd 0755 0:0 usr/local/bin' \
  'l 0777 0:0 usr/local/bin/agent-browser -> /opt/agent-browser/bin/agent-browser' \
  'l 0777 0:0 usr/local/bin/aws -> /opt/aws-cli/v2/current/bin/aws' \
  'l 0777 0:0 usr/local/bin/aws_completer -> /opt/aws-cli/v2/current/bin/aws_completer' \
  'l 0777 0:0 usr/local/bin/bq -> /opt/google-cloud-sdk/bin/bq' \
  'l 0777 0:0 usr/local/bin/chromium -> /opt/chromium-launcher/bin/chromium' \
  'l 0777 0:0 usr/local/bin/corepack -> /opt/node/bin/corepack' \
  'l 0777 0:0 usr/local/bin/gcloud -> /opt/google-cloud-sdk/bin/gcloud' \
  'l 0777 0:0 usr/local/bin/go -> /opt/go/bin/go' \
  'l 0777 0:0 usr/local/bin/gofmt -> /opt/go/bin/gofmt' \
  'f 0755 0:0 usr/local/bin/kubectl' \
  'l 0777 0:0 usr/local/bin/node -> /opt/node/bin/node' \
  'l 0777 0:0 usr/local/bin/npm -> /opt/node/bin/npm' \
  'l 0777 0:0 usr/local/bin/npx -> /opt/node/bin/npx' \
  'l 0777 0:0 usr/local/bin/pnpm -> /opt/node/lib/node_modules/corepack/dist/pnpm.js' \
  'l 0777 0:0 usr/local/bin/pnpx -> /opt/node/lib/node_modules/corepack/dist/pnpx.js' \
  'f 0755 0:0 usr/local/bin/uv' 'f 0755 0:0 usr/local/bin/uvx' \
  'l 0777 0:0 usr/local/bin/yarn -> /opt/node/lib/node_modules/corepack/dist/yarn.js' \
  'l 0777 0:0 usr/local/bin/yarnpkg -> /opt/node/lib/node_modules/corepack/dist/yarnpkg.js' \
  'f 0755 0:0 usr/local/bin/yq'
matching "$work/small" '^opt/agent-browser/skill(s|-data)(/|$)' > "$work/small-skills"
every "layer 9: agent-browser's skills are root's, each directory 0755 and each file 0644" "$work/small-skills" \
  '$3 == "0:0" && (($1 == "d" && $2 == "0755") || ($1 == "f" && $2 == "0644"))'
for skill in skill-data/core/SKILL.md skills/agent-browser/SKILL.md; do
  if [ -n "$(holds "$small" "opt/agent-browser/$skill" 2> /dev/null)" ]; then
    pass "layer 9: /opt/agent-browser/$skill is there, beside bin/"
  else
    fail "layer 9: /opt/agent-browser/$skill is empty or absent"
  fi
done
same "layer 9: the pin holds constants.bzl's chromium version and sha256" \
  "$(printf 'CHROMIUM_VERSION=%s\nCHROMIUM_SHA256=%s' "$chromium_version" "$chromium_sha256")" \
  "$(holds "$small" opt/chromium-launcher/pin)"
same "layer 9: the pin ends with a newline" "0a" "$(holds "$small" opt/chromium-launcher/pin | tail -c 1 | od -An -tx1 | tr -d ' ')"

# Layer 11.
read -r _ bazel_version bazel_digest < "$bazel_row"
b=opt/bazelisk/downloads
listing "$tools" > "$work/tools"
exact "layer 11: the tools, bazelisk's home and ~/.bazeliskrc, and no parent directory" "$work/tools" \
  'f 0644 0:0 home/legion/.bazeliskrc' \
  "d 0755 0:0 opt/bazelisk" "d 0755 0:0 $b" "d 0755 0:0 $b/metadata" "d 0755 0:0 $b/metadata/bazelbuild" \
  "f 0644 0:0 $b/metadata/bazelbuild/bazel-$bazel_version-linux-x86_64" "d 0755 0:0 $b/sha256" \
  "d 0755 0:0 $b/sha256/$bazel_digest" "d 0755 0:0 $b/sha256/$bazel_digest/bin" \
  "f 0755 0:0 $b/sha256/$bazel_digest/bin/bazel" \
  'd 0755 0:0 opt/legion/gh-extensions' 'd 0755 0:0 opt/legion/gh-extensions/gh-stack' \
  'f 0755 0:0 opt/legion/gh-extensions/gh-stack/gh-stack' \
  'l 0777 0:0 usr/local/bin/bazel -> bazelisk' 'f 0755 0:0 usr/local/bin/bazelisk' \
  'f 0755 0:0 usr/local/bin/bun' 'l 0777 0:0 usr/local/bin/bunx -> bun' 'f 0755 0:0 usr/local/bin/gh' \
  'f 0755 0:0 usr/local/bin/jj' 'f 0755 0:0 usr/local/bin/mise'
same "layer 11: the metadata file holds the bazel row's sha256 alone" "$bazel_digest" \
  "$(holds "$tools" "$b/metadata/bazelbuild/bazel-$bazel_version-linux-x86_64")"
same "layer 11: the Bazel bazelisk runs has the bazel row's sha256" "$bazel_digest" \
  "$(holds "$tools" "$b/sha256/$bazel_digest/bin/bazel" | sha256sum | cut -d ' ' -f 1)"
same "layer 11: ~/.bazeliskrc names /opt/bazelisk as bazelisk's home" "BAZELISK_HOME=/opt/bazelisk" \
  "$(holds "$tools" home/legion/.bazeliskrc)"

# Layers 13, 14 and 17.
listing "$omp" > "$work/omp"
exact "layer 13: /opt/omp holds the archive's bin/omp" "$work/omp" \
  'd 0755 0:0 opt' 'd 0755 0:0 opt/omp' 'd 0755 0:0 opt/omp/bin' 'f 0755 0:0 opt/omp/bin/omp'
listing "$testpg" > "$work/testpg"
exact "layer 14: legion-testpg is root's and 0555" "$work/testpg" \
  'd 0755 0:0 usr' 'd 0755 0:0 usr/local' 'd 0755 0:0 usr/local/bin' 'f 0555 0:0 usr/local/bin/legion-testpg'
listing "$claude" > "$work/claude"
exact "layer 17: Claude Code's pin is root's" "$work/claude" \
  'd 0755 0:0 opt' 'd 0755 0:0 opt/legion' 'd 0755 0:0 opt/legion/claude-code' \
  'f 0644 0:0 opt/legion/claude-code/package-lock.json' 'f 0644 0:0 opt/legion/claude-code/package.json'

[ "$failures" = 0 ] || { echo "layers.test.sh: $failures case(s) failed"; exit 1; }
echo "layers.test.sh: every case passed"
