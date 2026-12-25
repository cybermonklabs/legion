#!/usr/bin/env bash
# The released-interfaces check of the early provider: scripts/e2e/docs/early-provider-release-check.md.
#
#   EARLY_PROVIDER_RELEASE=envoy-infra-v<X.Y.Z> \
#   EARLY_PROVIDER_MERGE_COMMIT=<40-hex merge commit> \
#   EARLY_PROVIDER_ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@sha256:<64 hex> \
#     packages/envoy/infra/scripts/early-provider-release-check.sh --out <new directory> [--staged-dir <directory>]
#
# Exit 0 passed, 1 failed, 2 refused its input, 3 pending: the release does not publish its
# archives yet. --staged-dir checks local archives instead, and its pass never qualifies.

set -euo pipefail
set -o errtrace

me=early-provider-release-check
repo=cybermonklabs/legion
repo_url="https://github.com/$repo"
infra_signer="$repo_url/.github/workflows/release-envoy-infra.yaml@refs/heads/main"
image_signer="$repo_url/.github/workflows/release-envoy-listener.yaml@refs/heads/main"
# The image ci.yaml's Postgres service runs, which the broker's own tests migrate.
postgres_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6

out=""
staged=""
scratch=""
verdict=""
release_commit=""
image_commit=""
plugin_digest=""
verified_commit=""
cli_digest=""
failed_line=""

say() { printf '%s: %s\n' "$me" "$*"; }

refuse() {
	verdict=refused
	printf '%s: %s\n' "$me" "$*" >&2
	exit 2
}

record() {
	verdict=$1
	[ -n "$out" ] && [ -d "$out" ] || return 0
	jq -n --arg verdict "$1" --arg reason "$2" --argjson qualifying "$([ -z "$staged" ] && echo true || echo false)" \
		--arg release "${EARLY_PROVIDER_RELEASE:-}" --arg merge "${EARLY_PROVIDER_MERGE_COMMIT:-}" --arg image "${EARLY_PROVIDER_ENVOY_IMAGE:-}" \
		--arg releaseCommit "$release_commit" --arg imageCommit "$image_commit" \
		--arg pluginSha256 "$plugin_digest" --arg cliSha256 "$cli_digest" --arg postgres "$postgres_image" \
		--rawfile versions "$scratch/versions" \
		'{verdict: $verdict, reason: $reason, qualifying: $qualifying, release: $release, mergeCommit: $merge,
		  releaseCommit: $releaseCommit, image: $image, imageCommit: $imageCommit, pluginSha256: $pluginSha256,
		  cliSha256: $cliSha256, postgresImage: $postgres, versions: ($versions | split("\n") | map(select(. != "")))}' \
		>"$out/evidence.json"
}

fail() {
	record fail "$*" || true
	printf '%s: FAIL: %s\n' "$me" "$*"
	exit 1
}

pending() {
	record pending "$*" || true
	printf '%s: PENDING: %s\n' "$me" "$*"
	exit 3
}

finish() {
	local status=$?
	if [ "$status" -ne 0 ] && [ -z "$verdict" ]; then
		record fail "a command failed at line ${failed_line:-?} (exit $status)" || true
		printf '%s: FAIL: a command failed at line %s (exit %s)\n' "$me" "${failed_line:-?}" "$status"
		status=1
	fi
	if [ -n "$scratch" ]; then
		rm -rf -- "$scratch"
	fi
	exit "$status"
}
trap finish EXIT
trap 'failed_line=$LINENO' ERR

show_file() {
	local line
	say "  $1:"
	while IFS= read -r line || [ -n "$line" ]; do
		printf '    | %s\n' "$line"
	done <"$2"
}

while [ "$#" -gt 0 ]; do
	case "$1" in
	--out | --staged-dir)
		[ "$#" -ge 2 ] || refuse "$1 needs a value"
		if [ "$1" = --out ]; then out=$2; else staged=$2; fi
		shift 2
		;;
	*) refuse "unknown argument $1 (the script's header says what it takes)" ;;
	esac
done

missing=""
for input in EARLY_PROVIDER_RELEASE EARLY_PROVIDER_MERGE_COMMIT EARLY_PROVIDER_ENVOY_IMAGE; do
	[ -n "${!input:-}" ] || missing="$missing $input"
done
[ -z "$missing" ] || refuse "required inputs not set:$missing (the script's header says what each is)"
tag=$EARLY_PROVIDER_RELEASE
merge_commit=$EARLY_PROVIDER_MERGE_COMMIT
image=$EARLY_PROVIDER_ENVOY_IMAGE
[[ $tag =~ ^envoy-infra-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] ||
	refuse "EARLY_PROVIDER_RELEASE is not a release tag, envoy-infra-v<X.Y.Z>"
[[ $merge_commit =~ ^[0-9a-f]{40}$ ]] || refuse "EARLY_PROVIDER_MERGE_COMMIT is not a full 40-hex commit"
if [ -z "$staged" ]; then
	[[ $image =~ ^ghcr\.io/cybermonklabs/legion/envoy@sha256:[0-9a-f]{64}$ ]] ||
		refuse "EARLY_PROVIDER_ENVOY_IMAGE is not ghcr.io/cybermonklabs/legion/envoy@sha256:<64 hex>"
else
	[[ $image =~ ^([^[:space:]@]+@)?sha256:[0-9a-f]{64}$ ]] || refuse "EARLY_PROVIDER_ENVOY_IMAGE names no immutable sha256 digest"
	[ -d "$staged" ] || refuse "--staged-dir $staged is no directory"
fi
[ -n "$out" ] || refuse "--out <new directory> is required"
[ ! -e "$out" ] && [ ! -L "$out" ] || refuse "--out $out exists: each run writes a new evidence directory"
# The broker runs with host networking to reach this run's loopback issuer and database.
[ "$(uname -s)" = Linux ] || refuse "the check runs on Linux"
case "$(uname -m)" in
x86_64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) refuse "unsupported architecture $(uname -m)" ;;
esac
tools=(go jq tar cmp pulumi docker)
[ -n "$staged" ] || tools+=(git gh curl)
for tool in "${tools[@]}"; do
	command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done

# No ambient credential or test rule reaches gh, git, pulumi or the released binaries.
unset GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN GH_HOST GH_REPO
unset ENVOY_TEST_HUB_RULE KUBECONFIG GOOGLE_APPLICATION_CREDENTIALS CLOUDSDK_CONFIG NATS_URL NATS_URLS
scratch=$(mktemp -d)
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd)
mkdir "$scratch/gh-config" "$scratch/pulumi-home" "$scratch/release"
: >"$scratch/versions"
export GH_CONFIG_DIR="$scratch/gh-config" GH_PROMPT_DISABLED=1 GH_NO_UPDATE_NOTIFIER=1
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
export PULUMI_HOME="$scratch/pulumi-home" PULUMI_SKIP_UPDATE_CHECK=true PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true

version=${tag#envoy-infra-v}
plugin_name="pulumi-resource-envoy-infra-v$version-linux-$arch.tar.gz"
cli_name="envoy-infra-linux-$arch.tar.gz"
release="$scratch/release"
say "release tag: $tag"
say "merge commit: $merge_commit"
say "image: $image"
say "mode: $([ -z "$staged" ] && echo published || echo 'staged, which never qualifies')"
{
	pulumi version | sed 's/^/pulumi /'
	docker version --format 'docker server {{.Server.Version}}'
	go version
	[ -n "$staged" ] || gh --version | sed -n 1p
} >>"$scratch/versions" 2>&1 || fail "could not read the tools' versions"

# The driver is test fixture code; the plugin, the command and the broker are only ever the
# release's own.
fixture="$scratch/early-provider-fixture"
infra=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
if ! go -C "$infra" build -o "$fixture" ./scripts/early-provider-fixture >"$scratch/fixture-build.log" 2>&1; then
	show_file "go build" "$scratch/fixture-build.log"
	fail "could not build the fixture driver"
fi

if [ -n "$staged" ]; then
	for asset in "$plugin_name" "$cli_name" SHA256SUMS; do
		[ -f "$staged/$asset" ] || fail "$staged holds no $asset"
		cp -- "$staged/$asset" "$release/$asset"
	done
else
	for asset in SHA256SUMS "$plugin_name" "$cli_name"; do
		limit=$((1024 * 1024 * 1024))
		[ "$asset" != SHA256SUMS ] || limit=$((1024 * 1024))
		downloaded=0
		"$fixture" download --url "$repo_url/releases/download/$tag/$asset" --out "$release/$asset" \
			--max-bytes "$limit" 2>"$scratch/download.stderr" || downloaded=$?
		case "$downloaded" in
		0) ;;
		3) pending "$tag does not publish $asset yet" ;;
		*)
			show_file "download" "$scratch/download.stderr"
			fail "could not download $asset of $tag"
			;;
		esac
	done
fi
cp -- "$release/SHA256SUMS" "$out/SHA256SUMS"
plugin_digest=$("$fixture" check-checksum --archive "$release/$plugin_name" --sums "$release/SHA256SUMS") ||
	fail "$plugin_name does not match SHA256SUMS"
cli_digest=$("$fixture" check-checksum --archive "$release/$cli_name" --sums "$release/SHA256SUMS") ||
	fail "$cli_name does not match SHA256SUMS"
say "plugin archive sha256: $plugin_digest"
say "command archive sha256: $cli_digest"

# GitHub answers each attestation inline or as a bundle_url of raw Snappy, and gh attestation
# verify fetches only with a token, so the bundles are fetched here with none.
snappy_decoder='
import sys

limit = 16 * 1024 * 1024
data = sys.stdin.buffer.read(limit + 1)
pos = 0

def take(size):
    global pos
    if size > len(data) - pos:
        raise ValueError("truncated input")
    chunk = data[pos:pos + size]
    pos += size
    return chunk

try:
    if len(data) > limit:
        raise ValueError("compressed input exceeds 16 MiB")
    expected = 0
    for shift in range(0, 35, 7):
        byte = take(1)[0]
        expected |= (byte & 127) << shift
        if byte < 128:
            break
    else:
        raise ValueError("invalid length varint")
    if expected > limit:
        raise ValueError("declared length exceeds 16 MiB")
    output = bytearray()
    while pos < len(data):
        tag = take(1)[0]
        kind = tag & 3
        if kind == 0:
            length = tag >> 2
            if length < 60:
                length += 1
            else:
                length = int.from_bytes(take(length - 59), "little") + 1
        elif kind == 1:
            length = 4 + ((tag >> 2) & 7)
            offset = ((tag & 224) << 3) | take(1)[0]
        else:
            length = 1 + (tag >> 2)
            offset = int.from_bytes(take(2 if kind == 2 else 4), "little")
        if length > expected - len(output):
            raise ValueError("decoded length exceeds declared length")
        if kind == 0:
            output.extend(take(length))
        else:
            if offset == 0 or offset > len(output):
                raise ValueError("copy offset is zero or past output")
            start = len(output) - offset
            for i in range(length):
                output.append(output[start + i])
    if len(output) != expected:
        raise ValueError("decoded length differs from declared length")
    sys.stdout.buffer.write(output)
except ValueError as error:
    sys.exit("raw Snappy: " + str(error))
'

# verify <subject> <sha256 digest> <signer> <name> [<source commit>]: sets verified_commit to the
# one commit the subject's verified attestations name, and keeps gh's verified output as
# <name>-provenance.json.
verify() {
	local subject=$1 digest=$2 signer=$3 name=$4 source=${5:-}
	local bundles="$scratch/$name-bundles.jsonl" attestation bundle url verified=0
	if ! curl -fsS --proto '=https' -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
		-o "$scratch/$name-attestations.json" "https://api.github.com/repos/$repo/attestations/sha256:$digest" 2>"$scratch/curl.stderr"; then
		show_file "curl" "$scratch/curl.stderr"
		fail "could not fetch the attestations of $name sha256:$digest"
	fi
	jq -c '.attestations | if type == "array" then .[] else error("no attestations list") end' \
		"$scratch/$name-attestations.json" >"$scratch/$name-attestations.jsonl" ||
		fail "the attestations endpoint answered no attestations list for $name"
	: >"$bundles"
	while IFS= read -r attestation; do
		bundle=$(jq -c '.bundle | select(. != null)' <<<"$attestation") || fail "could not read an attestation of $name"
		if [ -n "$bundle" ]; then
			printf '%s\n' "$bundle" >>"$bundles"
			continue
		fi
		url=$(jq -r '.bundle_url | select(type == "string" and length > 0)' <<<"$attestation") ||
			fail "could not read an attestation bundle_url of $name"
		[ -n "$url" ] || continue
		command -v python3 >/dev/null || refuse "python3 is not on PATH (required for bundle_url)"
		if ! curl -fsSL --proto '=https' --proto-redir '=https' --max-filesize 16777216 "$url" 2>"$scratch/curl.stderr" |
			python3 -I -c "$snappy_decoder" >"$scratch/bundle.json" 2>>"$scratch/curl.stderr"; then
			show_file "bundle_url" "$scratch/curl.stderr"
			fail "could not fetch or decode an attestation bundle_url of $name within 16 MiB"
		fi
		jq -c -e -s 'if length == 1 and (.[0] | type == "object") then .[0] else error("not one JSON object") end' \
			"$scratch/bundle.json" >>"$bundles" || fail "a decoded attestation bundle of $name is not one JSON object"
	done <"$scratch/$name-attestations.jsonl"
	[ -s "$bundles" ] || fail "no attestation bundle for $name sha256:$digest"
	local flags=(--bundle "$bundles" --repo "$repo" --cert-identity "$signer" --source-ref refs/heads/main --deny-self-hosted-runners --format json)
	local policy=(--file "$out/$name-provenance.json" --identity "$signer")
	if [ -n "$source" ]; then
		flags+=(--source-digest "$source")
		policy+=(--source-digest "$source")
	fi
	gh attestation verify "$subject" "${flags[@]}" >"$out/$name-provenance.json" 2>"$scratch/verify.stderr" || verified=$?
	if [ "$verified" -ne 0 ]; then
		show_file "gh attestation verify" "$scratch/verify.stderr"
		fail "$name has no attestation from $signer on refs/heads/main${source:+ at $source}"
	fi
	verified_commit=$("$fixture" check-provenance "${policy[@]}") || fail "the verified attestations of $name break the release policy"
}

# contains <commit> <name>: holds <commit> to having the merge commit in its history.
contains() {
	local ancestor=0
	git -C "$scratch/history" merge-base --is-ancestor "$merge_commit" "$1" 2>"$scratch/merge-base.stderr" || ancestor=$?
	case "$ancestor" in
	0) say "  check: $2 $1 contains $merge_commit: held" ;;
	1) fail "$merge_commit is not an ancestor of $2 $1" ;;
	*)
		show_file "git merge-base" "$scratch/merge-base.stderr"
		fail "$merge_commit is not a commit of $2 $1's history (git merge-base exited $ancestor)"
		;;
	esac
}

if [ -z "$staged" ]; then
	git init -q "$scratch/history"
	if ! git -C "$scratch/history" fetch -q --filter=tree:0 --no-tags "$repo_url" \
		"refs/tags/$tag:refs/tags/$tag" refs/heads/main:refs/remotes/origin/main 2>"$scratch/fetch.stderr"; then
		show_file "git fetch" "$scratch/fetch.stderr"
		fail "could not fetch $tag and main from $repo_url"
	fi
	release_commit=$(git -C "$scratch/history" rev-parse --verify -q "refs/tags/$tag^{commit}") || fail "$tag names no commit"
	contains "$release_commit" "$tag"
	verify "$release/$plugin_name" "$plugin_digest" "$infra_signer" plugin "$release_commit"
	verify "$release/$cli_name" "$cli_digest" "$infra_signer" command "$release_commit"
	say "  check: both archives carry $infra_signer provenance at $release_commit: held"
	verify "oci://$image" "${image##*@sha256:}" "$image_signer" image
	image_commit=$verified_commit
	say "image source commit: $image_commit"
	git -C "$scratch/history" merge-base --is-ancestor "$image_commit" refs/remotes/origin/main 2>/dev/null ||
		fail "the image's source commit $image_commit is not on main"
	contains "$image_commit" "the image's source commit"
fi

# As packages/envoy/infra/docs/install.md installs it; a staged archive has no release to name.
if [ -z "$staged" ]; then
	# shellcheck disable=SC2016 # ${VERSION} is Pulumi's own placeholder
	install=(--server 'https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}' --checksum "$plugin_digest")
else
	install=(--file "$release/$plugin_name")
fi
if ! pulumi plugin install resource envoy-infra "$version" "${install[@]}" >"$scratch/install.log" 2>&1; then
	show_file "pulumi plugin install" "$scratch/install.log"
	fail "could not install envoy-infra $version"
fi
plugin="$PULUMI_HOME/plugins/resource-envoy-infra-v$version/pulumi-resource-envoy-infra"
mkdir "$scratch/plugin" "$scratch/command"
tar -xzf "$release/$plugin_name" -C "$scratch/plugin" pulumi-resource-envoy-infra || fail "$plugin_name holds no plugin binary"
cmp -s "$plugin" "$scratch/plugin/pulumi-resource-envoy-infra" || fail "the installed plugin is not the binary of $plugin_name"
tar -xzf "$release/$cli_name" -C "$scratch/command" "envoy-infra-linux-$arch/envoy-infra" || fail "$cli_name holds no envoy-infra"
cli="$scratch/command/envoy-infra-linux-$arch/envoy-infra"
cli_version=$("$cli" --version) || fail "the released envoy-infra --version failed"
[ "$cli_version" = "$version" ] || fail "the released envoy-infra --version printed $cli_version, not $version"
printf 'envoy-infra %s\n' "$cli_version" >>"$scratch/versions"

run=(run --plugin "$plugin" --pulumi-home "$PULUMI_HOME" --cli "$cli" --image "$image" --postgres-image "$postgres_image"
	--version "$version" --commit "$merge_commit" --out "$out")
[ -n "$staged" ] || run+=(--qualifying)
"$fixture" "${run[@]}" || fail "the released interfaces failed their fixture checks ($out/fixture.json names each)"

record pass ""
if [ -z "$staged" ]; then
	say "PASS: $tag ($release_commit) and $image ($image_commit), each containing $merge_commit, passed every released-interface check; evidence in $out"
else
	say "STAGED PASS, not qualifying: the staged archives and $image passed every fixture check; evidence in $out"
fi
