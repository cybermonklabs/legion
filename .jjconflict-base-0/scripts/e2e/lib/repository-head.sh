# shellcheck shell=bash

repository_head() {
  local symref
  symref=$(git ls-remote --symref "https://github.com/$1" HEAD) || fail "git ls-remote of https://github.com/$1 failed"
  default_branch=$(awk '$1 == "ref:" && $3 == "HEAD" { sub("^refs/heads/", "", $2); print $2; exit }' <<<"$symref")
  review_head=$(awk '$1 != "ref:" && $2 == "HEAD" { print $1; exit }' <<<"$symref")
  [ -n "$default_branch" ] && [[ $review_head =~ ^[0-9a-f]{40}$ ]] ||
    fail "git ls-remote --symref https://github.com/$1 HEAD named no default branch and head: $symref"
}
