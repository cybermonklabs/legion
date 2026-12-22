#!/usr/bin/env bash
# The check of a published envoy-infra release's `roles generation` commands against real Cloud
# Storage. It proves that the release tag GENERATION_TEST_RELEASE contains the commit
# GENERATION_TEST_MERGE_COMMIT; that this machine's command archive in that release is the one its
# SHA256SUMS lists and the one release-envoy-infra.yaml, run on main, attested at the tag's commit;
# that the binary in it prints the tag's version; and that its `advance` and `show` create, advance,
# repeat and refuse to create again the object GENERATION_TEST_OBJECT as README.md
# ("envoy-infra roles generation") says. gcloud reads the object on its own after the first show,
# the repeated advance and the create, and the script compares each read with what the command
# printed and with the first read. It builds nothing from source.
#
# Inputs, all required, from the environment:
#   GENERATION_TEST_RELEASE       the release's tag, envoy-infra-v<X.Y.Z>.
#   GENERATION_TEST_OBJECT        gs://<bucket>/<name>, an object that does not exist yet: each run
#                                 names a new object, and the script leaves it in place.
#   GENERATION_TEST_MERGE_COMMIT  the full 40-hex commit that the release must contain.
#
# It runs in a Kubernetes Job in namespace builds, after release-envoy-infra.yaml has published a
# release that contains the commit; it never runs in CI. It reaches GitHub with no token: it unsets
# every GitHub token, gives gh an empty configuration directory and reads git with no
# configuration. It reaches Cloud Storage with the Job's Application Default Credentials (Workload
# Identity), which gcloud and envoy-infra both use. It needs git, gh, curl, jq, sha256sum, tar,
# gcloud and cmp, and python3 when an attestation has only a bundle_url.
#
# `gh attestation verify` fetches attestations only with a token, so the script fetches the
# archive's attestations from GitHub's public endpoint with curl. It uses each inline bundle or
# downloads and decodes its raw Snappy bundle_url, with no token, then verifies the archive with
# --bundle, under the signer README.md ("Install") pins and the tag's commit.
#
# Negative controls, each of which fails the check:
# - an archive whose SHA-256 is not the one its SHA256SUMS line gives fails before anything
#   extracts or runs it;
# - a release without the generation commands fails the sequence's first command;
# - a repeated advance that changes the object's bytes or its generation fails the comparisons of
#   the unchanged object;
# - a create with no condition overwrites the B object with C at generation 1, so the command
#   prints 1 and fails the check that it printed 2, before the comparisons of the unchanged object;
# - a create with empty conditions, which the Cloud Storage client refuses, exits 1 and fails the
#   check that the command succeeded.
#
# Output: an evidence block on stdout, one fact a line: the merge commit, the release tag and its
# commit, the archive's SHA-256, the attestation verification's result, the binary's version, the
# object, each command with its exit status, stdout and stderr, each independent read's generation
# and bytes (the object holds no secret), and each comparison's result. It prints no credential
# and no token.
#
# Exits 0 when every step held, 1 with `generation-release-check: FAIL: <reason>` when one did not,
# and 2 when it could not start: a missing or malformed input, a missing tool or a platform with no
# archive.
set -euo pipefail
# So the ERR trap records the line of a failure inside a function too.
set -o errtrace

me=generation-release-check
repo=cybermonklabs/legion
repo_url="https://github.com/$repo"
signer="https://github.com/$repo/.github/workflows/release-envoy-infra.yaml@refs/heads/main"

scratch=""
refused=0
failed=0
failed_line=""

say() { printf '%s: %s\n' "$me" "$*"; }
refuse() {
	refused=1
	printf '%s: %s\n' "$me" "$*" >&2
	exit 2
}
fail() {
	failed=1
	printf '%s: FAIL: %s\n' "$me" "$*"
	exit 1
}

# finish turns any other failure into a FAIL line and exit 1, and removes the scratch directory.
finish() {
	local status=$?
	if [ "$status" -ne 0 ] && [ "$refused" -eq 0 ] && [ "$failed" -eq 0 ]; then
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

# show_file prints the file $2 under the label $1, each line indented, or that it is empty.
show_file() {
	local line
	if [ ! -s "$2" ]; then
		say "  $1: (empty)"
		return 0
	fi
	say "  $1:"
	while IFS= read -r line || [ -n "$line" ]; do
		printf '    | %s\n' "$line"
	done <"$2"
}

missing=""
for input in GENERATION_TEST_RELEASE GENERATION_TEST_OBJECT GENERATION_TEST_MERGE_COMMIT; do
	if [ -z "${!input:-}" ]; then
		missing="$missing $input"
	fi
done
if [ -n "$missing" ]; then
	refuse "required inputs not set:$missing (the script's header says what each is)"
fi
tag=$GENERATION_TEST_RELEASE
object=$GENERATION_TEST_OBJECT
merge_commit=$GENERATION_TEST_MERGE_COMMIT
tag_form='^envoy-infra-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
# gcloud reads #, *, ?, [ and ] in an object's address as a generation or a wildcard.
object_form='^gs://[a-z0-9][a-z0-9._-]*/[^][#*?[:space:][:cntrl:]]+$'
[[ $tag =~ $tag_form ]] || refuse "GENERATION_TEST_RELEASE is not a release tag, envoy-infra-v<X.Y.Z>"
[[ $object =~ $object_form ]] || refuse "GENERATION_TEST_OBJECT is not gs://<bucket>/<name> with no #, *, ?, [, ] or white space in the name"
[[ $merge_commit =~ ^[0-9a-f]{40}$ ]] || refuse "GENERATION_TEST_MERGE_COMMIT is not a full 40-hex commit"
for tool in git gh curl jq sha256sum tar gcloud cmp; do
	command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
case "$(uname -s)" in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) refuse "no envoy-infra archive for the system $(uname -s)" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) refuse "no envoy-infra archive for the machine $(uname -m)" ;;
esac

unset GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN NATS_URL NATS_URLS
# --repo names github.com only while GH_HOST is unset.
unset GH_HOST GH_REPO
scratch=$(mktemp -d)
mkdir "$scratch/gh-config"
export GH_CONFIG_DIR="$scratch/gh-config" GH_PROMPT_DISABLED=1 GH_NO_UPDATE_NOTIFIER=1
# No configuration, so no credential helper hands git a token.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0

say "merge commit: $merge_commit"
say "release tag: $tag"

# The tag's history without trees, and its commit, peeled where the tag is annotated.
history="$scratch/history"
git init -q "$history"
if ! git -C "$history" fetch -q --filter=tree:0 --no-tags "$repo_url" "refs/tags/$tag:refs/tags/$tag" 2>"$scratch/fetch.stderr"; then
	show_file "git fetch stderr" "$scratch/fetch.stderr"
	fail "could not fetch $tag's history from $repo_url"
fi
release_commit=$(git -C "$history" rev-parse --verify -q "refs/tags/$tag^{commit}") || fail "the fetched $tag names no commit"
say "release commit: $release_commit"
ancestor=0
git -C "$history" merge-base --is-ancestor "$merge_commit" "$release_commit" 2>"$scratch/merge-base.stderr" || ancestor=$?
case "$ancestor" in
0) say "merge commit in the release's history: yes (git merge-base --is-ancestor)" ;;
1) fail "$merge_commit is not an ancestor of $tag's commit $release_commit" ;;
*)
	show_file "git merge-base stderr" "$scratch/merge-base.stderr"
	fail "$merge_commit is not a commit of $tag's history (git merge-base exited $ancestor)"
	;;
esac

archive_name="envoy-infra-$os-$arch.tar.gz"
release_dir="$scratch/release"
say "platform: $os-$arch"
say "archive: $archive_name"
if ! gh release download "$tag" --repo "$repo" --pattern "$archive_name" --pattern SHA256SUMS --dir "$release_dir" >"$scratch/download.log" 2>&1; then
	show_file "gh release download output" "$scratch/download.log"
	fail "could not download $archive_name and SHA256SUMS from $tag"
fi
archive="$release_dir/$archive_name"

# The archive's SHA-256 against its one line of SHA256SUMS, before anything else reads it.
listed_count=0
listed=""
while read -r sum file || [ -n "${sum:-}" ]; do
	if [ "$file" = "$archive_name" ] || [ "$file" = "*$archive_name" ]; then
		listed_count=$((listed_count + 1))
		listed=$sum
	fi
done <"$release_dir/SHA256SUMS"
[ "$listed_count" -eq 1 ] || fail "SHA256SUMS has $listed_count lines for $archive_name, not one"
[[ $listed =~ ^[0-9a-f]{64}$ ]] || fail "SHA256SUMS's line for $archive_name holds no SHA-256"
digest=$(sha256sum <"$archive")
digest=${digest%% *}
say "archive sha256: $digest"
[ "$digest" = "$listed" ] || fail "$archive_name's SHA-256 is $digest, and SHA256SUMS lists $listed"
say "  check: SHA256SUMS lists $listed for $archive_name: held"

# Provenance, before extraction.
if ! curl -fsS --proto '=https' -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
	-o "$scratch/attestations.json" "https://api.github.com/repos/$repo/attestations/sha256:$digest" 2>"$scratch/curl.stderr"; then
	show_file "curl stderr" "$scratch/curl.stderr"
	fail "could not fetch the attestations of sha256:$digest"
fi
bundles="$scratch/bundles.jsonl"
jq -c '.attestations | if type == "array" then .[] else error("expected attestations array") end' \
	"$scratch/attestations.json" >"$scratch/attestations.jsonl" ||
	fail "the attestations endpoint answered no attestations list for sha256:$digest"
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
: >"$bundles"
while IFS= read -r attestation; do
	bundle=$(jq -c '.bundle | select(. != null)' <<<"$attestation") ||
		fail "could not read an attestation bundle for sha256:$digest"
	if [ -n "$bundle" ]; then
		printf '%s\n' "$bundle" >>"$bundles" || fail "could not save an inline attestation bundle"
		continue
	fi
	bundle_url=$(jq -r '.bundle_url | select(type == "string" and length > 0)' <<<"$attestation") ||
		fail "could not read an attestation bundle_url for sha256:$digest"
	[ -n "$bundle_url" ] || continue
	command -v python3 >/dev/null || refuse "python3 is not on PATH (required for bundle_url)"
	if ! curl -fsSL --proto '=https' --proto-redir '=https' --max-filesize 16777216 "$bundle_url" 2>"$scratch/bundle-curl.stderr" |
		python3 -I -c "$snappy_decoder" >"$scratch/bundle.json" 2>"$scratch/snappy.stderr"; then
		show_file "bundle_url curl stderr" "$scratch/bundle-curl.stderr"
		show_file "raw Snappy decoder stderr" "$scratch/snappy.stderr"
		fail "could not fetch or decode an attestation bundle_url within 16 MiB for sha256:$digest"
	fi
	jq -c -e -s 'if length == 1 and (.[0] | type == "object") then .[0] else error("expected one JSON object") end' \
		"$scratch/bundle.json" >>"$bundles" ||
		fail "the decoded attestation bundle is not one JSON object for sha256:$digest"
done <"$scratch/attestations.jsonl"
bundle_count=$(jq -s length "$bundles")
[ "$bundle_count" -ge 1 ] || fail "no attestation bundle for sha256:$digest"
say "attestation bundles for sha256:$digest: $bundle_count"
verified=0
# --format json prints what was verified; without a terminal, gh prints nothing else on success.
gh attestation verify "$archive" --bundle "$bundles" --repo "$repo" --cert-identity "$signer" \
	--source-ref refs/heads/main --deny-self-hosted-runners --source-digest "$release_commit" \
	--format json >"$scratch/verify.json" 2>"$scratch/verify.stderr" || verified=$?
if [ "$verified" -ne 0 ]; then
	say "attestation verification: failed (gh attestation verify exited $verified)"
	show_file "gh attestation verify stderr" "$scratch/verify.stderr"
	fail "$archive_name has no attestation from $signer on refs/heads/main at $release_commit"
fi
jq -c '.[] | .verificationResult.signature.certificate
	| {subjectAlternativeName, sourceRepositoryURI, sourceRepositoryRef, sourceRepositoryDigest, runnerEnvironment}' \
	"$scratch/verify.json" >"$scratch/verified.jsonl" || fail "gh attestation verify printed no verification result"
say "attestation verification: passed (gh attestation verify exited 0)"
show_file "verified certificates" "$scratch/verified.jsonl"

member="envoy-infra-$os-$arch/envoy-infra"
mkdir "$scratch/extract"
if ! tar -xzf "$archive" -C "$scratch/extract" "$member" 2>"$scratch/tar.stderr"; then
	show_file "tar stderr" "$scratch/tar.stderr"
	fail "could not extract $member from $archive_name"
fi
binary="$scratch/extract/$member"
if [ ! -f "$binary" ] || [ ! -x "$binary" ]; then
	fail "$archive_name holds no executable $member"
fi
say "binary: $member"

step=0
cli_exit=0
cli_out=""
# run_cli runs the binary with the words given, keeps its stdout in $cli_out and its exit status
# in $cli_exit, and prints the command, its exit status, its stdout and its stderr.
run_cli() {
	step=$((step + 1))
	cli_out="$scratch/step-$step.stdout"
	local err="$scratch/step-$step.stderr"
	cli_exit=0
	"$binary" "$@" >"$cli_out" 2>"$err" || cli_exit=$?
	say "step $step: envoy-infra $*"
	say "  exit: $cli_exit"
	show_file stdout "$cli_out"
	show_file stderr "$err"
}

# expect_line requires the last command to have exited 0 and printed exactly $1 and a newline.
expect_line() {
	[ "$cli_exit" -eq 0 ] || fail "step $step exited $cli_exit, not 0"
	printf '%s\n' "$1" | cmp -s - "$cli_out" || fail "step $step printed something other than the line $1"
	say "  check: exit 0 and stdout $1: held"
}

# expect_show requires the last command, a show, to have exited 0 and printed one JSON object on
# one line with exactly show's six keys: generation 2, recovery_id $1, state moving, from and stamp
# null, and object_generation a decimal string.
expect_show() {
	[ "$cli_exit" -eq 0 ] || fail "step $step exited $cli_exit, not 0"
	jq -e -R -s 'split("\n") | length == 2 and .[1] == ""' "$cli_out" >/dev/null ||
		fail "step $step printed something other than one line"
	jq -e -s --arg id "$1" '
		length == 1 and (.[0] | type == "object"
			and keys == ["from", "generation", "object_generation", "recovery_id", "stamp", "state"]
			and .generation == 2 and .recovery_id == $id and .state == "moving"
			and .from == null and .stamp == null
			and (.object_generation | type == "string" and test("^[1-9][0-9]*$")))' "$cli_out" >/dev/null ||
		fail "step $step printed something other than one JSON object with exactly generation 2, recovery_id \"$1\", state \"moving\", from null, stamp null and object_generation a decimal string"
	say "  check: one JSON object of exactly generation 2, recovery_id \"$1\", state \"moving\", from null, stamp null and object_generation a decimal string: held"
}

read_generation=""
read_file=""
reads=0
# read_object reads the object with gcloud, not with envoy-infra: its generation, then the bytes
# of exactly that generation. It keeps them in $read_generation and $read_file and prints both.
read_object() {
	reads=$((reads + 1))
	local err="$scratch/read-$reads.stderr"
	read_file="$scratch/read-$reads.bytes"
	if ! read_generation=$(gcloud storage objects describe "$object" --format='value(generation)' 2>"$err"); then
		show_file "gcloud storage objects describe stderr" "$err"
		fail "independent read $reads: gcloud storage objects describe $object failed"
	fi
	[[ $read_generation =~ ^[1-9][0-9]*$ ]] || fail "independent read $reads: gcloud answered no object generation"
	if ! gcloud storage cat "$object#$read_generation" >"$read_file" 2>"$err"; then
		show_file "gcloud storage cat stderr" "$err"
		fail "independent read $reads: gcloud storage cat $object#$read_generation failed"
	fi
	say "independent read $reads: object generation $read_generation"
	show_file bytes "$read_file"
}

# expect_shown_object_generation requires the last show's object_generation to be $1, as a string.
expect_shown_object_generation() {
	local shown
	shown=$(jq -r .object_generation "$cli_out")
	[ "$shown" = "$1" ] || fail "show's object_generation is $shown, and gcloud read object generation $1"
	say "  compare: show's object_generation \"$shown\" equals the object generation gcloud read, $1: held"
}

# expect_unchanged requires the last independent read to be the first: the same object generation
# and the same bytes.
expect_unchanged() {
	[ "$read_generation" = "$g1" ] || fail "independent read $reads: object generation $read_generation, not $g1: the object changed"
	cmp -s "$read_file" "$bytes1" || fail "independent read $reads: the bytes differ from independent read 1's: the object changed"
	say "  compare: object generation $read_generation equals independent read 1's, and the bytes are identical (cmp): held"
}

run_cli --version
expect_line "${tag#envoy-infra-v}"
say "binary version: ${tag#envoy-infra-v}"

say "object: $object"
before_err="$scratch/before.stderr"
if before=$(gcloud storage objects describe "$object" --format='value(generation)' 2>"$before_err"); then
	fail "$object exists already, at object generation $before: each run names a new object"
fi
before_text=$(<"$before_err")
if [[ $before_text != *"not found: 404"* ]]; then
	show_file "gcloud storage objects describe stderr" "$before_err"
	fail "could not read $object to check that it does not exist yet"
fi
say "object before the sequence: absent (gcloud: not found: 404)"

run_cli roles generation advance --object "$object" --recovery-id A --create-at 1
expect_line 1

run_cli roles generation advance --object "$object" --recovery-id B
expect_line 2

run_cli roles generation show --object "$object"
expect_show B
read_object
g1=$read_generation
bytes1=$read_file
jq -e -s 'length == 1 and (.[0] | type == "object" and keys == ["from", "generation", "recovery_id", "stamp", "state"])' "$bytes1" >/dev/null ||
	fail "independent read 1: the bytes are not one JSON object of exactly generation, recovery_id, state, from and stamp"
say "  check: the bytes are one JSON object of exactly generation, recovery_id, state, from and stamp: held"
shown_fields=$(jq -c -S '{generation, recovery_id, state, from, stamp}' "$cli_out")
stored_fields=$(jq -c -S . "$bytes1")
[ "$shown_fields" = "$stored_fields" ] || fail "show printed $shown_fields, and the object holds $stored_fields"
say "  compare: show's five fields equal the bytes' ($stored_fields): held"
expect_shown_object_generation "$g1"

run_cli roles generation advance --object "$object" --recovery-id B
expect_line 2
run_cli roles generation show --object "$object"
expect_show B
read_object
expect_unchanged
expect_shown_object_generation "$g1"

run_cli roles generation advance --object "$object" --create-at 1 --recovery-id C
expect_line 2
read_object
expect_unchanged
run_cli roles generation show --object "$object"
expect_show B
expect_shown_object_generation "$g1"

say "PASS: $tag ($release_commit), which contains $merge_commit, created, advanced, repeated and refused to create again $object as its README says"
