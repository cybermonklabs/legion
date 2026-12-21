#!/usr/bin/env bash
# worker-image-named.sh: release.yaml's worker_image_named step. With no argument, it reads from
# GitHub and from the registry whether the legion release of $GITHUB_SHA has a worker image the
# worker-pin route takes, and fails the run where it does not. It reads no job's result, no job's
# output and nothing of the release's notes: a release that exists without such an image fails this
# run whatever the jobs before it reported.
#
# The worker-pin route, agent-infra's, takes the highest X.Y.Z tag of the worker image, and pins it
# only where the image's revision label is a commit on main and its attestation verifies as this
# repository's worker-image.yaml on main, built from that commit. .github/worker-image-route.json
# states that rule once, for this script and for agent-infra's copy of it.
#
# Every read it makes answers yes, answers no, or answers nothing, and an answer of nothing is an
# ::error:: and exit 1 naming the read, never a pass. Each read in turn:
#
#   * $GITHUB_SHA's legion release, through `release-push.sh released` beside this file. No
#     published release of this commit: it prints that and exits 0.
#   * The route's rule, at ../worker-image-route.json from this file: its versions, workflow, ref
#     and revision_label, each a non-empty string of one line. A release version its versions do
#     not match fails: the route never takes an image of that version.
#   * The digest of this repository's worker image (`repo-paths.sh worker_image`) under the tag of
#     the release's version. A tag the registry does not hold fails: the route has no image of this
#     release to take.
#   * That digest's own version and revision labels, which worker-image.yaml's build writes: they
#     must be the release's version and this commit, since a tag names some image and only these
#     say it is this release's. They are read by digest, so the tag cannot move between the reads.
#   * That digest's attestation, verified as worker_image_release verifies it before it names the
#     image, and as the route requires: signed by the rule's workflow at the rule's ref of this
#     repository, for that ref and this commit, on a GitHub-hosted runner.
#
# Every read is sent TERM at $WORKER_IMAGE_NAMED_READ_LIMIT seconds (55 when unset) and KILL 5
# seconds later, so the four reads any one run makes end within 4 of the step's 5 minutes, and a
# read that stalls is this script's ::error:: rather than the runner's timeout line, which names
# no release and no repair. Every error names the commit, and the release once it is known.
#
# Each error names its repair. A read that answered nothing names a re-run of the failed jobs,
# which runs this job again and reads again. A release with no such image names a re-run of every
# job: a re-run of the failed jobs keeps the outputs of every job that succeeded, so where one of
# those is the cause it would repair nothing, and this step reads nothing that tells the two apart.
# An attestation that does not verify names the first, then the second: gh's failure does not tell
# an attestation that does not pass from a GitHub that did not answer. A version the route does not
# take names no re-run, which would release the same version.
# why: .github/ci-notes/release.md#what-fails-a-run-whose-legion-release-names-no-worker-image
set -euo pipefail

repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
commit=${GITHUB_SHA:?GITHUB_SHA must name the commit of this run}
rerun="gh run rerun ${GITHUB_RUN_ID:-} --repo $repository"
rerun_failed="gh run rerun ${GITHUB_RUN_ID:-} --failed --repo $repository"
here=$(dirname -- "${BASH_SOURCE[0]}")
error_file=$(mktemp)
answer_file=$(mktemp)
trap 'rm -f -- "$error_file" "$answer_file"' EXIT

tag=''
# unknown <what the read could not answer>: the words of the read above, then one ::error:: naming
# the read, the release where it is known, the commit and the re-run of the failed jobs, and exit 1.
unknown() {
  awk '!/^::error::/' "$error_file" >&2 || true
  echo "::error::$1. Whether the legion release ${tag:+$tag }of commit $commit names a worker image is unknown; re-run this run's failed jobs ($rerun_failed) once the read answers."
  exit 1
}
# unnamed <what the release lacks>: one ::error:: naming the release and the re-run, and exit 1.
unnamed() {
  echo "::error::$tag is released from commit $commit, and $1. Re-run all of this run's jobs ($rerun) to build the image and name it on $tag."
  exit 1
}
# bounded <command>...: the command, sent TERM at $read_limit seconds and KILL 5 seconds after,
# its stdout into $answer_file and its stderr into $error_file; returns its status, 124 or 137
# where the bound ended it. A file, not a pipe: a child of the command that outlives it holds no
# pipe this script waits on, so no read outlasts its bound, whatever ignores TERM.
read_limit=${WORKER_IMAGE_NAMED_READ_LIMIT:-55}
bounded() { timeout -k 5 "$read_limit" "$@" > "$answer_file" 2> "$error_file"; }
# timed_out <status>: true where that status is the bound's.
timed_out() { [ "$1" -eq 124 ] || [ "$1" -eq 137 ]; }
status=0
bounded "$here/release-push.sh" released || status=$?
read=$(<"$answer_file")
if timed_out "$status"; then
  # released names the tag it found before it reads that tag's release, so a stall in that read
  # still names the release.
  tag=$(sed -n 's/^release-push\.sh released: .* has the tag \(legion-v[0-9.]*\); reading .*/\1/p' "$error_file" | tail -n 1)
  if [ -n "$tag" ]; then
    unknown "GitHub did not answer the read of $tag's release within $read_limit seconds"
  fi
  unknown "release-push.sh released did not list this commit's tags within $read_limit seconds"
fi
if [ "$status" -ne 0 ]; then
  # released names its read in one ::error:: of its own, which this error carries, so the run's
  # annotations hold the read and the repair in one line.
  reason=$(awk '/^::error::/ { line = $0 } END { sub(/^::error::/, "", line); print line }' "$error_file") ||
    reason=''
  unknown "${reason:-release-push.sh released exited $status and named no read}"
fi
published=$(sed -n 's/^published=//p' <<<"$read")
tag=$(sed -n 's/^tag=//p' <<<"$read")
version=$(sed -n 's/^version=//p' <<<"$read")
if [ "$published" = false ]; then
  echo "GitHub holds no published legion release of commit $commit, so no worker image is to be named"
  exit 0
fi
[ "$published" = true ] ||
  unknown "release-push.sh released answered neither published=true nor published=false"

# The route's rule, from the checkout beside this file's directory. route_field <key>: that key's
# value, a non-empty string of one line, else jq's words in $error_file and a nonzero status.
route=$here/../worker-image-route.json
route_field() {
  jq -er --arg key "$1" '.[$key] | if type == "string" and . != "" and (contains("\n") | not) then . else error("\($key) is \(tojson), not a non-empty string of one line") end' "$route" 2> "$error_file"
}
# unread <key>: the error for a rule that gives no such key.
unread() { unknown "the worker-pin route's rule, .github/worker-image-route.json, gives no non-empty one-line $1 (jq's words are above)"; }
versions=$(route_field versions) || unread versions
workflow=$(route_field workflow) || unread workflow
ref=$(route_field ref) || unread ref
revision_label=$(route_field revision_label) || unread revision_label
# Renovate matches versions as a JavaScript regular expression; jq's test reads the rule's anchors,
# classes and escaped dots the same way.
matches=$(jq -n --arg version "$version" --arg versions "$versions" '$version | test($versions)' 2> "$error_file") ||
  unknown "jq cannot match the version $version against the route's versions $versions (its words are above)"
if [ "$matches" != true ]; then
  echo "::error::$tag is released from commit $commit, and its version $version does not match $versions, the versions the worker-pin route takes (.github/worker-image-route.json), so that route never takes its worker image. A re-run releases the same version and repairs nothing: release a version the route takes, or change the route's rule here and in agent-infra together."
  exit 1
fi

image=$("$here/repo-paths.sh" worker_image 2> "$error_file") ||
  unknown "repo-paths.sh cannot name this repository's worker image (its words are above)"
status=0
bounded docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$image:$version" || status=$?
digest=$(<"$answer_file")
! timed_out "$status" ||
  unknown "the registry did not answer the digest of $image:$version within $read_limit seconds"
if [ "$status" -ne 0 ]; then
  # buildx's last line for a tag the registry does not hold, the one refusal that means no image.
  [ "$(tail -n 1 "$error_file")" = "ERROR: $image:$version: not found" ] ||
    unknown "buildx cannot read $image:$version (its words are above)"
  unnamed "no worker image is tagged $version in $image"
fi
# The answer shown as JSON: no line of the registry's text can reach the runner as a workflow
# command.
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] ||
  unknown "buildx answered the digest of $image:$version with $(jq -cn --arg digest "$digest" '$digest'), which is no sha256:<64 hex>"
# The image's own labels, which worker-image.yaml's build writes: a tag names some image, and only
# these say it is this release's, built from this commit. Another release's image, or another
# commit's, is in the registry too.
status=0
bounded docker buildx imagetools inspect --format '{{json .Image.Config.Labels}}' "$image@$digest" || status=$?
labels=$(<"$answer_file")
! timed_out "$status" ||
  unknown "the registry did not answer the labels of $image@$digest within $read_limit seconds"
[ "$status" -eq 0 ] ||
  unknown "buildx cannot read the labels of $image@$digest, which $image:$version names (its words are above)"
# Both labels compared as the JSON strings they are, in one read: a shell substitution would drop
# a trailing newline of a label and call a label equal that is not.
matched=$(jq -er --arg version "$version" --arg commit "$commit" --arg revision "$revision_label" '
  if type != "object" then false else
  ((.["org.opencontainers.image.version"] == $version) and (.[$revision] == $commit)) end
' <<<"$labels" 2> "$error_file") ||
  [ "$matched" = false ] ||
  unknown "buildx answered the labels of $image@$digest, which $image:$version names, with no JSON (jq's words are above)"
if [ "$matched" != true ]; then
  # The labels are their builder's text, shown as JSON: no line of it can reach the runner as a
  # workflow command.
  shown=$(jq -c --arg revision "$revision_label" 'if type == "object" then [.["org.opencontainers.image.version"], .[$revision]] else . end' <<<"$labels" 2>/dev/null) ||
    shown='unreadable'
  unnamed "the worker image tagged $version, $image@$digest, carries the version and revision labels $shown, not [\"$version\",\"$commit\"]: it is another release's image, or another commit's"
fi
# The attestation, under the terms release.yaml's worker_image_release verifies before it names
# the image, with the rule's workflow and ref.
identity="${GITHUB_SERVER_URL:?GITHUB_SERVER_URL must name the GitHub server}/$repository/.github/workflows/$workflow@$ref"
status=0
bounded gh attestation verify "oci://$image@$digest" --repo "$repository" --source-digest "$commit" \
  --cert-identity "$identity" --source-ref "$ref" --deny-self-hosted-runners || status=$?
! timed_out "$status" ||
  unknown "GitHub did not answer the verify of the attestation of $image@$digest within $read_limit seconds"
if [ "$status" -ne 0 ]; then
  awk '!/^::error::/' "$error_file" >&2 || true
  echo "::error::$tag is released from commit $commit, and the attestation of $image:$version, $image@$digest, does not verify as signed by $identity for source ref $ref and source digest $commit on a GitHub-hosted runner (gh's words are above), so the worker-pin route would refuse it. Re-run this run's failed jobs ($rerun_failed) once GitHub answers; where it fails again, re-run all of this run's jobs ($rerun), which builds and attests the image again."
  exit 1
fi
echo "$tag's worker image is $image:$version, which the registry holds as $digest, labelled version $version of commit $commit, and whose attestation verifies as signed by $identity, as the worker-pin route requires"
