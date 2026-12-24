#!/usr/bin/env bash
# The pull request title rule (CONTRIBUTING.md): main takes squash merges, and the title becomes the
# commit's subject. ci.yaml's `ci` job runs this on the title of the event it runs for, and
# check-pr-text.sh on the title GitHub serves.
#
# Usage: check-pr-title.sh FILE, where FILE holds the title. Prints an error for each rule the
# title breaks and exits 1; exits 0, printing nothing, for a title that keeps both.
set -euo pipefail

title=${1:?usage: check-pr-title.sh FILE}
status=0
if ! grep -qE '^[a-z]+(\([^)]+\))?!?: .+' "$title"; then
  echo "::error::PR title must be a conventional commit subject (type(scope): summary). Squash merges use the PR title as the commit subject, and the release workflows version from conventional subjects — this repository's squash merges write an empty body, so the title is the only text they read."
  status=1
fi
# A squash merge into main, by the merge queue or by the merge bot's PUT /pulls/{n}/merge, which
# sends no commit_title, takes the title as main's commit subject, and GitHub starts no push run of
# a commit whose message holds a skip marker: a marker in a title would skip every workflow main's
# push starts.
if grep -qiE '\[(skip ci|ci skip|no ci|skip actions|actions skip)\]' "$title"; then
  echo "::error::PR title holds a CI skip marker ([skip ci], [ci skip], [no ci], [skip actions] or [actions skip]). A squash merge into main takes the title as the commit subject, and GitHub starts no push run of a commit that holds one, so main's own push workflows would not run for it."
  status=1
fi
exit "$status"
