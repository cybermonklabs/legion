#!/usr/bin/env bash
# image_notices' action (notices.bzl): writes <out>, the worker image's
# /usr/share/doc/legion/THIRD_PARTY_NOTICES, with scripts/assemble-third-party-notices.sh, which
# fails on a missing or empty text. Each input is name=path, the names this script reads below:
#
# - the Debian list: each package that :dpkg_db's status records as installed, which is what the
#   image ships;
# - each text a release's source repository holds at the tag its tool's pin names, and each
#   lockfile or module file a section names: an http_file row of notices.MODULE.bazel, whose tag is
#   that row's VERSION (<name>_tag);
# - each text a release archive or npm package ships, the licences gcloud_install and azure_venv
#   copy out, the Go modules' notices, and, read out of the tars the image ships, Node's LICENSE
#   (layer 5's /opt/node), the three plugins' dist/THIRD_PARTY_NOTICES (layer 19) and the language
#   servers' licences and versions (their install);
# - GNU tar's source paragraph from its two files, which it names with their SHA-256, and the
#   COPYING of its orig tarball.
#
# Usage: notices.sh <assemble> <bsdtar> <azure-cli's CPython version> <out> <name>=<path>...
set -euo pipefail
umask 022

assemble=$1 bsdtar=$2 python_version=$3 out=$4
shift 4
work=$(mktemp -d "${TMPDIR:-/tmp}/notices.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() {
  echo "image_notices: $1" >&2
  exit 1
}

names=(
  dpkg_status tar_orig tar_orig_tag tar_debian acl_license acl_version musl_copyright musl_version
  go_notices_legion go_notices_agent_secrets go_notices_legion_carry plugins
  bun_license bun_tag omp_license omp_coding_agent omp_natives omp_tag
  jj_license jj_cargo_lock jj_tag gh_license gh_tag gh_stack_license gh_stack_go_mod gh_stack_tag
  mise_license mise_cargo_lock mise_tag uv_license_apache uv_license_mit uv_cargo_lock uv_tag
  node_layer aws_license aws_third_party aws_tag gcloud_license gcloud_python_license gcloud_tag
  azure_license azure_python_license azure_requirements_in azure_requirements_txt
  kubectl_license kubectl_go_mod kubectl_tag yq_license yq_go_mod yq_tag jq_copying jq_tag
  agent_browser_license agent_browser_axe agent_browser_axe_third_party agent_browser_cargo_lock
  agent_browser_install_hook agent_browser_pnpm_lock agent_browser_tag codegraph_license codegraph_tag
  go_license go_tag gopls_license gopls_go_mod gopls_tag bazelisk_license bazelisk_go_mod bazelisk_tag
  bazel_license bazel_maven_install bazel_third_party_build bazel_tag language_servers
)
declare -A in
for pair in "$@"; do
  name=${pair%%=*}
  [[ " ${names[*]} " == *" $name "* ]] || fail "no input is named $name"
  [ -z "${in[$name]:-}" ] || fail "two inputs are named $name"
  in[$name]=${pair#*=}
done
for name in "${names[@]}"; do
  [ -n "${in[$name]:-}" ] || fail "the input $name is missing"
done

# tag <name>: the one line of the VERSION file <name>_tag, which must start with the prefix $2.
tag() {
  local value
  value=$(cat "${in[${1}_tag]}")
  case $value in
    "$2"?*) printf '%s\n' "$value" ;;
    *) fail "the $1 row's tag is '$value', which does not start with '$2'" ;;
  esac
}
bun_tag=$(tag bun bun-v)
omp_tag=$(tag omp v)
jj_tag=$(tag jj v)
gh_tag=$(tag gh v)
stack_tag=$(tag gh_stack v)
mise_tag=$(tag mise v)
uv_tag=$(tag uv '')
aws_tag=$(tag aws '')
gcloud_version=$(tag gcloud '')
kubectl_tag=$(tag kubectl v)
yq_tag=$(tag yq v)
jq_tag=$(tag jq jq-)
agent_browser_tag=$(tag agent_browser v)
codegraph_tag=$(tag codegraph v)
go_tag=$(tag go go)
gopls_tag=$(tag gopls gopls/v)
bazelisk_tag=$(tag bazelisk v)
bazel_tag=$(tag bazel '')
tar_version=$(tag tar_orig '')
acl_version=$(cat "${in[acl_version]}")
musl_version=$(cat "${in[musl_version]}")

# The Debian packages the status records as installed, as `dpkg-query -W` lists them.
awk 'BEGIN { RS = ""; FS = "\n" }
{
  name = ""; installed = 0
  for (i = 1; i <= NF; i++) {
    if ($i ~ /^Package: /) name = substr($i, 10)
    if ($i ~ /^Status: [^ ]+ [^ ]+ installed$/) installed = 1
  }
  if (installed && name != "") print name
}' "${in[dpkg_status]}" | LC_ALL=C sort -u > "$work/debian-packages"

orig=${in[tar_orig]}
debian=${in[tar_debian]}
copying=$("$bsdtar" -tf "$orig" | grep -x '[^/]*/COPYING' || true)
[ "$(printf '%s\n' "$copying" | grep -c .)" = 1 ] || fail "$orig holds ${copying:-no} <top>/COPYING, not one"
{
  printf '/usr/bin/tar is GNU tar, which this image builds from the Ubuntu tar source package %s\n(https://launchpad.net/ubuntu/+source/tar/%s) and these two files of it, each checked against its SHA-256:\n\n' "$tar_version" "$tar_version"
  printf '  %s  %s\n' "${orig##*/}" "$(sha256sum < "$orig" | cut -d ' ' -f 1)" "${debian##*/}" "$(sha256sum < "$debian" | cut -d ' ' -f 1)"
  printf '\nLaunchpad serves each at https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/%s/<file>. The build\napplies the patches that debian/patches/series of that source lists, in its order, then the patches under\npackages/daemon/docker/tar/patches, and builds tar as packages/daemon/image/tar/BUILD.bazel says, linked\nstatically with musl and libacl, whose sections follow this one. The patches and that file are in\nhttps://github.com/cybermonklabs/legion at the commit that the org.opencontainers.image.revision label of this\nimage names. GNU tar is under the GNU General Public License, version 3 or later; the COPYING of that source\nfollows.\n\n' "$tar_version"
  "$bsdtar" -xOf "$orig" "$copying"
} > "$work/tar-source"

# member <tar> <path> <out>: the one entry of <tar> at <path>, with or without a leading ./.
member() {
  local entries
  entries=$("$bsdtar" -tf "$1" | grep -xF -e "$2" -e "./$2" || true)
  [ "$(printf '%s\n' "$entries" | grep -c .)" = 1 ] || fail "$1 holds ${entries:-no entry} at $2, not one"
  "$bsdtar" -xOf "$1" "$entries" > "$3"
}
member "${in[node_layer]}" opt/node/LICENSE "$work/node-LICENSE"
for plugin in pi-envoy pi-legion claude-envoy; do
  member "${in[plugins]}" "opt/legion/$plugin/dist/THIRD_PARTY_NOTICES" "$work/$plugin-notices"
done
servers=$work/language-servers
for file in typescript/LICENSE.txt typescript/ThirdPartyNoticeText.txt typescript/package.json \
  typescript-language-server/LICENSE typescript-language-server/package.json pyright/LICENSE.txt \
  pyright/dist/typeshed-fallback/LICENSE pyright/package.json; do
  mkdir -p "$servers/${file%/*}"
  member "${in[language_servers]}" "node_modules/$file" "$servers/$file"
done
# version <package dir>: the version its package.json names, the manifest's first "version" key,
# at whatever indentation the package was published with.
version() {
  local value
  value=$(sed -n '/^[[:space:]]*"version": *"/{s/^[[:space:]]*"version": *"\([^"]*\)".*/\1/p;q}' "$1/package.json")
  [ -n "$value" ] || fail "$1/package.json names no version"
  printf '%s\n' "$value"
}
typescript_version=$(version "$servers/typescript")
tsls_version=$(version "$servers/typescript-language-server")
pyright_version=$(version "$servers/pyright")

azure_cli_version=$(sed -n 's/^azure-cli==//p' "${in[azure_requirements_in]}")
[ -n "$azure_cli_version" ] || fail "${in[azure_requirements_in]} pins no azure-cli=="
distributions=$(sed -n 's/^\([A-Za-z0-9._-]*==[^ ]*\).*/\1/p' "${in[azure_requirements_txt]}")
[ -n "$distributions" ] || fail "${in[azure_requirements_txt]} pins no name==version"
printf 'azure-cli installs these Python distributions under /opt/azure-cli/env, each from its wheel, with the\nlicense file that wheel ships, where it ships one, and the METADATA that names its license, both in its\n*.dist-info directory under /opt/azure-cli/env/lib/%s/site-packages:\n%s\n' \
  "python${python_version%.*}" "$distributions" > "$work/azure-cli-distributions"

sed -n '1,/^ \*\/$/p' "${in[agent_browser_install_hook]}" > "$work/agent-browser-react-devtools-LICENSE"
grep -qx ' \*/' "$work/agent-browser-react-devtools-LICENSE" ||
  fail "agent-browser's installHook.js opens with no comment that closes on a ' */' line"
grep -q 'MIT license' "$work/agent-browser-react-devtools-LICENSE" ||
  fail "the comment that opens agent-browser's installHook.js names no MIT license"

# crates <tool> <repository> <tag> <lockfile>: the paragraph on the Rust crates a tool links.
crates() {
  printf '%s links Rust crates whose license texts its release does not ship. They are the packages listed in\nhttps://github.com/%s/blob/%s/%s, the lockfile of the release this image installs; the\nlicense of each is published with it on crates.io.\n' "$@"
}
# modules <tool> <repository> <tag> <module file>: the paragraph on the Go modules a tool links.
modules() {
  printf '%s links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/%s/blob/%s/%s, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$@"
}
crates jj sjawhar/jj "$jj_tag" Cargo.lock > "$work/jj-crates"
crates uv astral-sh/uv "$uv_tag" Cargo.lock > "$work/uv-crates"
crates mise jdx/mise "$mise_tag" Cargo.lock > "$work/mise-crates"
crates agent-browser vercel-labs/agent-browser "$agent_browser_tag" cli/Cargo.lock > "$work/agent-browser-crates"
modules gopls golang/tools "$gopls_tag" gopls/go.mod > "$work/gopls-modules"
modules yq mikefarah/yq "$yq_tag" go.mod > "$work/yq-modules"
modules gh-stack github/gh-stack "$stack_tag" go.mod > "$work/gh-stack-modules"
modules bazelisk bazelbuild/bazelisk "$bazelisk_tag" go.mod > "$work/bazelisk-modules"
printf 'agent-browser embeds a static build of its packages/dashboard web app. The npm packages it is built from are the\ndependencies listed under the packages/dashboard importer of\nhttps://github.com/vercel-labs/agent-browser/blob/%s/pnpm-lock.yaml, the lockfile of the release this image\ninstalls, and the packages that lockfile resolves them to; the license of each is published with it on npmjs.com.\n' \
  "$agent_browser_tag" > "$work/agent-browser-dashboard-npm"
printf 'kubectl links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/kubernetes/kubernetes/blob/%s/go.mod, the module file of the release this image installs.\nThe k8s.io modules that file replaces with ./staging/src (kubectl itself, client-go, apimachinery, cli-runtime\nand component-base among them) are source of the Kubernetes release itself, each with its license file under\nhttps://github.com/kubernetes/kubernetes/tree/%s/staging/src/k8s.io; the license of every other module is in\nhttps://github.com/kubernetes/kubernetes/tree/%s/LICENSES/vendor.\n' \
  "$kubectl_tag" "$kubectl_tag" "$kubectl_tag" > "$work/kubectl-modules"
printf 'Bazel bundles a JDK and libraries whose license texts its binary does not all carry. Those of the JDK are in the\nbinary, under embedded_tools/jdk/legal of the zip archive appended to it. The Java libraries its server links are\nthe artifacts listed in https://github.com/bazelbuild/bazel/blob/%s/maven_install.json, the lockfile of the\nrelease this image installs, each with its license published beside it in its Maven repository; the sources it\nvendors are under https://github.com/bazelbuild/bazel/tree/%s/third_party, with the license files kept there.\n' \
  "$bazel_tag" "$bazel_tag" > "$work/bazel-libraries"

bash "$assemble" "$out" \
  "Third-party software in the Legion worker image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs, listed in the first section below, carry their terms in /usr/share/doc/<package>/copyright. /usr/bin/tar is not the binary of the Debian package tar, which that list still names: it is GNU tar, which this image builds from Ubuntu's tar source package and links statically with musl and libacl. Its section and theirs, next after that list, give their licenses and where that source is. The image ships only a chromium launcher and a download pin, not Chrome: a running pod fetches Chrome for Testing on first browser use. The downloaded browser's ABOUT and chrome://credits page stay with that runtime installation, not in these image notices. The CodeGraph plugin is patched (the patch is in /opt/omp-plugins/patches) and keeps its MIT license at /opt/omp-plugins/node_modules/@bopstack/pi-codegraph/LICENSE. npm packages installed unmodified carry their own license files beside them: the plugin's dependencies under /opt/omp-plugins/node_modules, the CodeGraph CLI's dependencies under /opt/codegraph/lib/node_modules, and the language servers under /opt/language-servers/node_modules (their sections below). azure-cli's Python distributions carry their own license files in their *.dist-info directories under /opt/azure-cli/env, where a wheel ships one (azure-cli's sections below)." \
  "Debian packages installed in the image, one per line, each with its terms in /usr/share/doc/<package>/copyright" "$work/debian-packages" \
  "GNU tar ${tar_version}, /usr/bin/tar, in place of the binary of the Debian package tar: where its source is, then the COPYING of that source" "$work/tar-source" \
  "libacl ${acl_version}, linked statically into /usr/bin/tar: the COPYING.LGPL of its source, https://download.savannah.nongnu.org/releases/acl/acl-${acl_version}.tar.xz" "${in[acl_license]}" \
  "musl ${musl_version}, which this image builds and links statically into /usr/bin/tar, and the musl of /usr/local/bin/jj, the jj release's x86_64 musl build: COPYRIGHT of musl's ${musl_version} release, https://musl.libc.org/releases/musl-${musl_version}.tar.gz" "${in[musl_copyright]}" \
  "Go modules compiled into /opt/legion/bin/legion" "${in[go_notices_legion]}" \
  "Go modules compiled into /opt/legion/bin/agent-secrets" "${in[go_notices_agent_secrets]}" \
  "Go modules compiled into /opt/legion/bin/legion-carry" "${in[go_notices_legion_carry]}" \
  "npm packages inlined into the pi-envoy plugin, /opt/legion/pi-envoy (also its dist/THIRD_PARTY_NOTICES)" "$work/pi-envoy-notices" \
  "npm packages inlined into the pi-legion plugin, /opt/legion/pi-legion (also its dist/THIRD_PARTY_NOTICES)" "$work/pi-legion-notices" \
  "npm packages inlined into the claude-envoy plugin, /opt/legion/claude-envoy (also its dist/THIRD_PARTY_NOTICES)" "$work/claude-envoy-notices" \
  "Bun ${bun_tag#bun-v}, /usr/local/bin/bun: LICENSE.md of github.com/oven-sh/bun at ${bun_tag}" "${in[bun_license]}" \
  "Oh My Pi, /opt/omp and the native module it extracted into /home/legion/.omp/natives: LICENSE of github.com/cybermonklabs/oh-my-pi at ${omp_tag}" "${in[omp_license]}" \
  "Oh My Pi, /opt/omp: packages/coding-agent/THIRD-PARTY-NOTICES.txt of github.com/cybermonklabs/oh-my-pi at ${omp_tag}" "${in[omp_coding_agent]}" \
  "Oh My Pi's native module, embedded in /opt/omp/bin/omp and extracted into /home/legion/.omp/natives: packages/natives/THIRD-PARTY-NOTICES.txt of github.com/cybermonklabs/oh-my-pi at ${omp_tag}" "${in[omp_natives]}" \
  "jj, /usr/local/bin/jj: LICENSE of github.com/sjawhar/jj at ${jj_tag}" "${in[jj_license]}" \
  "jj: the Rust crates it links" "$work/jj-crates" \
  "GitHub CLI, /usr/local/bin/gh: LICENSE of github.com/cli/cli at ${gh_tag}" "${in[gh_license]}" \
  "gh-stack, the gh stack extension, /opt/legion/gh-extensions/gh-stack: LICENSE of github.com/github/gh-stack at ${stack_tag}" "${in[gh_stack_license]}" \
  "gh-stack: the Go modules it links" "$work/gh-stack-modules" \
  "mise ${mise_tag}, /usr/local/bin/mise: LICENSE of github.com/jdx/mise at ${mise_tag}" "${in[mise_license]}" \
  "mise: the Rust crates it links" "$work/mise-crates" \
  "uv and uvx, /usr/local/bin/uv and uvx: LICENSE-APACHE of github.com/astral-sh/uv at ${uv_tag} (uv is offered under Apache-2.0 or MIT)" "${in[uv_license_apache]}" \
  "uv: LICENSE-MIT of github.com/astral-sh/uv at ${uv_tag}" "${in[uv_license_mit]}" \
  "uv: the Rust crates it links" "$work/uv-crates" \
  "Node.js, /opt/node (with npm and corepack), and /opt/codegraph/node, a link to its node: the LICENSE its release archive ships" "$work/node-LICENSE" \
  "AWS CLI v2, /opt/aws-cli: LICENSE.txt of github.com/aws/aws-cli at ${aws_tag}" "${in[aws_license]}" \
  "AWS CLI v2: the THIRD_PARTY_LICENSES its installer archive ships" "${in[aws_third_party]}" \
  "Google Cloud SDK ${gcloud_version}, /opt/google-cloud-sdk (gcloud and bq at /usr/local/bin): the LICENSE its release archive ships; the libraries it vendors under /opt/google-cloud-sdk/lib/third_party, platform/bq/third_party and platform/gsutil/third_party carry the license files the archive ships beside them" "${in[gcloud_license]}" \
  "Google Cloud SDK: the LICENSE.txt of the CPython it bundles, /opt/google-cloud-sdk/platform/bundledpythonunix" "${in[gcloud_python_license]}" \
  "azure-cli ${azure_cli_version}, /opt/azure-cli (az at /usr/local/bin): the LICENSE.txt its wheel ships" "${in[azure_license]}" \
  "azure-cli: the LICENSE.txt of CPython ${python_version}, /opt/azure-cli/python, which its environment runs on" "${in[azure_python_license]}" \
  "azure-cli: the Python distributions it installs" "$work/azure-cli-distributions" \
  "kubectl ${kubectl_tag}, /usr/local/bin/kubectl: LICENSE of github.com/kubernetes/kubernetes at ${kubectl_tag}" "${in[kubectl_license]}" \
  "kubectl: the Go modules it links" "$work/kubectl-modules" \
  "yq ${yq_tag}, /usr/local/bin/yq: LICENSE of github.com/mikefarah/yq at ${yq_tag}" "${in[yq_license]}" \
  "yq: the Go modules it links" "$work/yq-modules" \
  "jq ${jq_tag#jq-}, /usr/bin/jq: COPYING of github.com/jqlang/jq at ${jq_tag}" "${in[jq_copying]}" \
  "agent-browser ${agent_browser_tag}, /opt/agent-browser (/usr/local/bin/agent-browser): the LICENSE its npm package ships" "${in[agent_browser_license]}" \
  "agent-browser: the Rust crates it links" "$work/agent-browser-crates" \
  "agent-browser: the axe-core it embeds, the LICENSE-axe-core.txt its npm package ships (cli/src/native/a11y of github.com/vercel-labs/agent-browser at ${agent_browser_tag})" "${in[agent_browser_axe]}" \
  "agent-browser: axe-core's LICENSE-axe-core-THIRD-PARTY.txt, which its npm package ships beside that file" "${in[agent_browser_axe_third_party]}" \
  "agent-browser: the React DevTools installHook.js it embeds, vendored from github.com/facebook/react: the copyright and MIT license that head cli/src/native/react/installHook.js of github.com/vercel-labs/agent-browser at ${agent_browser_tag}" "$work/agent-browser-react-devtools-LICENSE" \
  "agent-browser: the npm packages of the dashboard it embeds" "$work/agent-browser-dashboard-npm" \
  "CodeGraph CLI, /opt/codegraph: LICENSE of github.com/colbymchenry/codegraph at ${codegraph_tag}" "${in[codegraph_license]}" \
  "Go ${go_tag#go}, /opt/go (go and gofmt at /usr/local/bin): LICENSE of github.com/golang/go at ${go_tag}" "${in[go_license]}" \
  "gopls ${gopls_tag#gopls/}, /usr/local/bin/gopls: LICENSE of github.com/golang/tools at ${gopls_tag}" "${in[gopls_license]}" \
  "gopls: the Go modules it links" "$work/gopls-modules" \
  "bazelisk ${bazelisk_tag}, /usr/local/bin/bazelisk (and /usr/local/bin/bazel, a link to it): LICENSE of github.com/bazelbuild/bazelisk at ${bazelisk_tag}" "${in[bazelisk_license]}" \
  "bazelisk: the Go modules it links" "$work/bazelisk-modules" \
  "Bazel ${bazel_tag}, /opt/bazelisk (the binary bazelisk runs as bazel): LICENSE of github.com/bazelbuild/bazel at ${bazel_tag}" "${in[bazel_license]}" \
  "Bazel: the JDK and the libraries it bundles" "$work/bazel-libraries" \
  "TypeScript ${typescript_version}, /opt/language-servers/node_modules/typescript (tsc and tsserver at /usr/local/bin): the LICENSE.txt its npm package ships" "$servers/typescript/LICENSE.txt" \
  "TypeScript: the ThirdPartyNoticeText.txt its npm package ships" "$servers/typescript/ThirdPartyNoticeText.txt" \
  "typescript-language-server ${tsls_version}, /opt/language-servers/node_modules/typescript-language-server (/usr/local/bin/typescript-language-server): the LICENSE its npm package ships" "$servers/typescript-language-server/LICENSE" \
  "pyright ${pyright_version}, /opt/language-servers/node_modules/pyright (pyright and pyright-langserver at /usr/local/bin): the LICENSE.txt its npm package ships" "$servers/pyright/LICENSE.txt" \
  "pyright: the LICENSE of the typeshed stubs it bundles, /opt/language-servers/node_modules/pyright/dist/typeshed-fallback" "$servers/pyright/dist/typeshed-fallback/LICENSE"
