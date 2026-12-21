#!/usr/bin/env bash
# The packed tarball of an Oh My Pi plugin, read back before the publish job is handed it: its
# package/package.json must name the publishing repository as repository.url.
#
# Who runs it, and what it takes:
#
#   .github/scripts/release-check-packed-repository.sh <package-dir>
#
# <package-dir> is the package's directory from the repository root, where the step "Pack
# extension" left the one tarball, <package-dir>/*.tgz. It asks .github/scripts/repo-paths.sh for
# this repository's url, which that script derives from $GITHUB_REPOSITORY, and names it by its
# path from the repository root, so that is the working directory. jq -e prints whether the url
# matches, and the script fails when it does not or the tarball cannot be read.
#
# Run from the repository root: .github/scripts/release-check-packed-repository.sh packages/pi-envoy
# CI runs it in release.yaml's pi_envoy_build job over packages/pi-envoy and its pi_legion_build
# job over packages/pi-legion, each at the step "Check the packed tarball names the publishing
# repository".
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

if [ $# -ne 1 ]; then
  { printf '%s' 'release-check-packed-repository.sh takes one package directory; usage: release-check-packed-repository.sh <package-dir>' | ci_log_command error || exit "$?"; }
  exit 2
fi

# Read repository.url back out of the tarball the publish job will hand npm, not out of
# the working tree the step "Point the manifest at the publishing repository" wrote: npm refuses
# a publish with provenance whose url is not the publishing repository's, so this is the check
# that catches a regression at the moment it would refuse the publish, here in the build job
# rather than in the job holding the credentials.
url=$(.github/scripts/repo-paths.sh repository_url)
tar -xzOf "$1"/*.tgz package/package.json \
  | jq -e --arg u "$url" '.repository.url == $u'
