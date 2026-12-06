# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-iam-6.sh: the rows of operator-token-minters.test.sh on Google
# IAM: the follow of the broker's ServiceAccount and of ci/runner named by their UIDs on grade-ci's
# account, on the one cluster or the two that hold them. Sourced by the test after its world and
# helpers; its header says what the fakes model. The rows:
#
#   (un) the broker's member by UID on grade-ci's account, an RBAC finding's, is followed on the
#        operator's cluster as its name member is: legion/worker, which may create pods in
#        secrets-broker, can become the broker's ServiceAccount and so act as grade-ci;
#   (va) ci/runner's member by UID on grade-ci's account is followed as its name member is: the
#        finding that legion/worker can become ci/runner and so act as grade-ci, and the same other
#        lines, but those of the clusters that do not hold the UID;
#   (vc) ci/runner on two clusters under two UIDs: each member by UID is followed on the cluster
#        that holds its UID alone, and the name member on both.

# --- (un), (va) and (vc): the follow of a ServiceAccount of the pool named by its UID, each item run
# by uid_follow_run and held against its control by uid_twin, which the test holds with what these
# rows share with those of test-rows-iam-7.sh (uid_follow_world, uid_become, uid_wf and the rest). ---
uid_other_cluster="$project/us-east1/other-cluster"
# The name member's follow line in uid_follow_world's world, as row cd prints it, once other-cluster
# holds ci/runner: apps/deployer's there (uid_df).
uid_df="FINDING system:serviceaccount:apps:deployer: create pods in ci$(uid_become ci:runner "$uid_other_cluster")"
# uid_ending END: the run's FINDING, UNKNOWN and ALLOWANCE lines that end with END.
uid_ending() {
  awk -v e="$1" '/^(FINDING|UNKNOWN|ALLOWANCE) / && length($0) >= length(e) && substr($0, length($0) - length(e) + 1) == e' <<<"$output"
}

# --- (un) The broker's ServiceAccount named by its UID on grade-ci's account is followed on the
# operator's cluster, which holds its UID, as its name member is: legion/worker, which may create pods
# in secrets-broker, can become it. The name member's run holds more lines, since a name member is
# followed on every remembered cluster: those that become the broker's ServiceAccount on
# grade-cluster, where grade-ci is cluster-admin, which the member by UID's leaves out alone. ---
uid_un_wf="FINDING system:serviceaccount:legion:worker: create pods in secrets-broker$(uid_become secrets-broker:secrets-broker)"
if row un; then
  each uid_follow_run un-name un-uid
  for item in un-name un-uid; do
    uid_follow_load "$item"
    want_status 1 "the broker's ${item#un-} member on grade-ci's account"
    [ "$(uid_ending "$(uid_become secrets-broker:secrets-broker)")" = "$uid_un_wf" ] ||
      fail "the broker's ${item#un-} member on grade-ci's account: its follow lines on the operator's cluster are not '$uid_un_wf', but: $(uid_ending "$(uid_become secrets-broker:secrets-broker)")"
  done
  uid_follow_load un-name
  want_lines "the broker's name member on grade-ci's account" UNKNOWN
  uid_follow_load un-uid
  uid_twin un-name "$uid_N" "$uid_U" "$(uid_become secrets-broker:secrets-broker "$uid_grade_cluster")"
  want_lines "the broker's member by UID on grade-ci's account" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}"
  passed "(un) the broker's member by UID on grade-ci's account is followed as its name member is, on the operator's cluster, which holds its UID: legion/worker can become the broker's ServiceAccount and so act as grade-ci"
fi

# --- (va) ci/runner named by its UID on grade-ci's account is followed as its name member is, on the
# operator's cluster, which holds the UID. The name member's run holds more lines, since a name member
# is followed on every remembered cluster: those that become ci/runner on grade-cluster, where
# grade-ci is cluster-admin, which the member by UID's leaves out alone. ---
if row va; then
  each uid_follow_run va-name va-uid
  uid_follow_load va-name
  want_status 1 "ci/runner's name member on grade-ci's account"
  want_line "$uid_wf" "ci/runner's name member on grade-ci's account"
  want_lines "ci/runner's name member on grade-ci's account" UNKNOWN
  uid_follow_load va-uid
  want_status 1 "ci/runner's member by UID on grade-ci's account"
  want_line "$uid_wf" "ci/runner's member by UID on grade-ci's account"
  uid_twin va-name "$uid_ci_name" "$(uid_follow_member va-uid)" "$(uid_become ci:runner "$uid_grade_cluster")"
  want_lines "ci/runner's member by UID on grade-ci's account" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}"
  passed "(va) ci/runner's member by UID on grade-ci's account is followed as its name member is, on the cluster that holds its UID: legion/worker can become ci/runner and so act as grade-ci"
fi

# --- (vc) ci/runner on two clusters under two UIDs, ci_uid on the operator's and ci_uid2 on
# other-cluster: each member by UID is followed on the cluster that holds its UID alone. The name
# member's run holds more lines, since a name member is followed on every remembered cluster: those
# that become ci/runner on the clusters that do not hold the UID (grade-cluster's, and the other
# cluster's of the two, whose lines on the operator's cluster name no cluster), which each member by
# UID's leaves out alone. ---
if row vc; then
  each uid_follow_run vc-uid2 vc-uid vc-name
  uid_follow_load vc-name
  uid_what="ci/runner's name member, ci/runner on two clusters"
  want_status 1 "$uid_what"
  want_line "$uid_wf" "$uid_what"
  want_line "$uid_df" "$uid_what"
  want_lines "$uid_what" UNKNOWN
  uid_follow_load vc-uid2
  uid_what="ci/runner's member by other-cluster's UID"
  want_status 1 "$uid_what"
  want_line "$uid_df" "$uid_what"
  ! has_line "$uid_wf" || fail "$uid_what: it is followed on the operator's cluster"
  uid_twin vc-name "$uid_ci_name" "$(uid_follow_member vc-uid2)" "$(uid_become ci:runner)" "$(uid_become ci:runner "$uid_grade_cluster")"
  want_lines "$uid_what" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}"
  uid_follow_load vc-uid
  uid_what="ci/runner's member by the operator's cluster's UID"
  want_status 1 "$uid_what"
  want_line "$uid_wf" "$uid_what"
  ! has_line "$uid_df" || fail "$uid_what: it is followed on other-cluster"
  uid_twin vc-name "$uid_ci_name" "$(uid_follow_member vc-uid)" "$(uid_become ci:runner "$uid_other_cluster")" "$(uid_become ci:runner "$uid_grade_cluster")"
  want_lines "$uid_what" "FINDING UNKNOWN ALLOWANCE" "${UID_TWIN[@]}"
  passed "(vc) ci/runner on two clusters under two UIDs: each member by UID is followed on the cluster that holds its UID alone, the name member on both"
fi
