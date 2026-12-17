#!/usr/bin/env bash
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "::error::release-check-packed-repository.sh takes one package directory; usage: release-check-packed-repository.sh <package-dir>" >&2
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
