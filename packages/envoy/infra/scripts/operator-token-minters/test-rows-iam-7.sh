# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

uid_follow_unknown() {
  printf '%s\n' "UNKNOWN live: minters of $grade_ci, which an RBAC finding names: $1 can act as $grade_ci through Workload Identity, and who can become the ServiceAccount it names is not followed: $2"
}

if row vd; then
  each uid_follow_run vd-name vd-uid vd-numeric
  uid_follow_load vd-name
  want_status 1 "ci/runner's name member on grade-ci's account"
  want_line "$uid_wf" "ci/runner's name member on grade-ci's account"
  want_lines "ci/runner's name member on grade-ci's account" UNKNOWN
  uid_follow_load vd-uid
  want_status 1 "a member by a UID no listed ServiceAccount holds"
  ! has_line "$uid_wf" || fail "a member by a UID no listed ServiceAccount holds: ci/runner is followed"
  uid_twin vd-name "$uid_ci_name" "$(uid_follow_member vd-uid)" "$(uid_become ci:runner)" "$(uid_become ci:runner "$uid_grade_cluster")"
  want_lines "a member by a UID no listed ServiceAccount holds" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}" \
    "$(uid_follow_unknown "$(uid_follow_member vd-uid)" "no ServiceAccount that the run listed on the clusters of the pool holds UID $unlisted_uid")"
  uid_follow_load vd-numeric
  uid_what="a member by UID 1e3, ci/runner's UID 1000"
  want_status 1 "$uid_what"
  ! has_line "$uid_wf" || fail "$uid_what: ci/runner is followed"
  uid_twin vd-name "$uid_ci_name" "$(uid_follow_member vd-numeric)" "$(uid_become ci:runner)" "$(uid_become ci:runner "$uid_grade_cluster")"
  want_lines "$uid_what" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}" \
    "$(uid_follow_unknown "$(uid_follow_member vd-numeric)" "no ServiceAccount that the run listed on the clusters of the pool holds UID 1e3")"
  passed "(vd) a member by a UID no listed ServiceAccount holds reads UNKNOWN on grade-ci's minters step, naming it and the UID, and nothing is followed from it, a member by UID 1e3 beside ci/runner's UID 1000 too"
fi

if row ve; then
  each uid_follow_run ve-name ve-uid
  uid_follow_load ve-name
  want_status 1 "ci/runner's name member, the pool project's number unread"
  want_line "$uid_wf" "ci/runner's name member, the pool project's number unread"
  want_lines "ci/runner's name member, the pool project's number unread" UNKNOWN "$uid_signing_unknown"
  uid_follow_load ve-uid
  want_status 1 "ci/runner's member by UID, the pool project's number unread"
  ! has_line "$uid_wf" || fail "ci/runner's member by UID, the pool project's number unread: ci/runner is followed"
  uid_twin ve-name "$uid_ci_name" "$(uid_follow_member ve-uid)" "$(uid_become ci:runner)" "$(uid_become ci:runner "$uid_grade_cluster")"
  want_lines "ci/runner's member by UID, the pool project's number unread" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}" \
    "$(uid_follow_unknown "$(uid_follow_member ve-uid)" "$uid_number_reason")"
  passed "(ve) with the pool project's number unread, ci/runner's member by UID reads UNKNOWN naming that, and nothing is followed from it"
fi

if row vf; then
  each uid_follow_run vf-pool vf-number vf-name
  uid_follow_load vf-name
  want_status 1 "another pool's name member of ci/runner"
  ! has_prefix "$(uid_become ci:runner)" || fail "another pool's name member of ci/runner: ci/runner is followed"
  want_lines "another pool's name member of ci/runner" UNKNOWN
  for item in vf-pool vf-number; do
    uid_follow_load "$item"
    want_status 1 "a member by UID of another ${item#vf-}"
    ! has_line "$uid_wf" || fail "a member by UID of another ${item#vf-}: ci/runner is followed"
    uid_twin vf-name "$(uid_follow_member vf-name)" "$(uid_follow_member "$item")"
    want_lines "a member by UID of another ${item#vf-}" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}"
  done
  passed "(vf) a member by UID of another pool, or of another project number, is not followed, as another pool's name member is not"
fi
