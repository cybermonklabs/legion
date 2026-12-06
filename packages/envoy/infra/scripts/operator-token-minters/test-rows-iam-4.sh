# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-iam-4.sh: the rows of operator-token-minters.test.sh on Google
# IAM: the broker's ServiceAccount named by its UID on its own account and the operator's, and its
# UID unread. Sourced by the test after its world and helpers; its header says what the fakes model.
# The rows:
#
#   (ua) the broker's name member alone, the broker's UID read on the operator's cluster, exits 0,
#        and the broker step's PASS names the member by UID it allows and the cluster it read;
#   (ub) the broker's name member and its member by UID, both on the broker account's workload
#        binding, exit 0, the broker, gsa and signing steps each passing;
#   (uc) the member by UID alone there exits 0, it being the broker step's witness;
#   (ud) the gsa and signing steps count the chain through the broker's member by UID as designed,
#        naming no member by UID beside the broker's minting grant's own findings, and print it as a
#        finding once the broker's UID is another, so the member names another;
#   (ue) a member by UID of another ServiceAccount (legion/worker) beside the name member is a
#        finding on the broker, gsa and signing steps, each in the report with its parts;
#   (uf) that member alone gives the same three findings, and the broker step's UNKNOWN names both
#        of the broker's members as the witness the analysis does not list;
#   (ug) the broker's subject-form name member, its name member and its member by UID, each holding
#        roles/iam.serviceAccountTokenCreator on the operator's account, are each the same finding,
#        the broker's minting grant, which names the open route until INFRA-840's grant door exists;
#   (uh) the broker's UID unread (the read refused, the ServiceAccount missing, each shape of an
#        answer that is no list, a UID that is no UUID): the member by UID beside the name member
#        reads UNKNOWN on the broker, gsa and signing steps, each naming why;
#   (ui) the member by UID alone, its UID unread, reads those three and the broker step's UNKNOWN
#        naming the name member alone as its witness.
#
# The gsa and signing steps' lines of a member on the broker account's workload binding are chains
# through the broker's minting grant on the operator's account, which the base world no longer holds
# (it is a standing route since INFRA-840's R16): each row that holds such a chain plants it
# (uid_mints) and wants the grant's own two findings beside its lines (uid_mints_lines), so its run
# exits 1 where only the member's UNKNOWNs would exit 2.

uid_S="principal://iam.googleapis.com/projects/$number/locations/global/workloadIdentityPools/$project.svc.id.goog/subject/ns/secrets-broker/sa/secrets-broker"
# uid_t: the minting grant's right on the operator's account, as row ug's three members of the
# broker each hold it: the broker's own grant, which names its open route (row wp).
uid_t() {
  printf '%s\n' "iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res through roles/iam.serviceAccountTokenCreator, granted at $gsa_res, the secrets broker's minting grant: it mints the operator's token with no second person approving each use, an open route until INFRA-840's grant door exists"
}
uid_t2() {
  printf '%s\n' "secretmanager.versions.access on $signing_res: $1 -> impersonates serviceAccount:$gsa (roles/iam.serviceAccountTokenCreator) -> roles/secretmanager.secretAccessor, granted at $signing_res"
}
uid_bgk_unknown() {
  uid_unknown "$uid_broker_step" "$(uid_b)" "$1" "$2"
  uid_unknown "$uid_gsa_step" "$(uid_g "$1")" "$1" "$2"
  uid_unknown "$uid_signing_step" "$(uid_k "$1")" "$1" "$2"
}
uid_not_n="UNKNOWN $uid_broker_step: the analysis does not list $uid_N, which holds a permission on it by design, so it cannot be read as complete"
uid_unread_reason() {
  local why="the UID of secrets-broker/secrets-broker is not read:"
  case "$1" in
    refused) printf '%s\n' "$uid_refused" ;;
    missing | emptylist) printf '%s\n' "$why cluster operator-cluster holds no ServiceAccount secrets-broker/secrets-broker" ;;
    garbage) printf '%s\n' "$why the API server's answer to the list of ServiceAccounts named secrets-broker in secrets-broker could not be read: " ;;
    empty) printf '%s\n' "$why the API server's answer to the list of ServiceAccounts named secrets-broker in secrets-broker could not be read: the answer was empty" ;;
    object) printf '%s\n' "$why the API server's answer to the list of ServiceAccounts named secrets-broker in secrets-broker could not be read: the answer is JSON, but not one object with a list of items" ;;
    default) printf '%s\n' "$why its metadata.uid on cluster operator-cluster is no UUID, as every Kubernetes UID is" ;;
  esac
}

if row ua; then
  uid_world
  run
  want_status 0 "the broker's name member alone, its UID read"
  want_lines "the broker's name member alone, its UID read" "FINDING UNKNOWN"
  uid_pass "$uid_broker_step" "$uid_pair_note $uid_N and, by its UID on cluster operator-cluster, as $uid_U" \
    "the broker's name member alone, its UID read"
  passed "(ua) the broker's name member alone exits 0, and the broker step's PASS names the member by UID it allows and the cluster whose UID it read"
fi

if row ub; then
  uid_world
  uid_workload "$uid_N" "$uid_U"
  run
  want_status 0 "the broker's name member and its member by UID"
  want_lines "the broker's name member and its member by UID" "FINDING UNKNOWN"
  for step in "$uid_broker_step" "$uid_gsa_step" "$uid_signing_step"; do
    want_text "PASS $step: " "the broker's name member and its member by UID"
  done
  passed "(ub) the broker's name member and its member by UID on the broker's account exit 0, the broker, gsa and signing steps each passing"
fi

if row uc; then
  uid_world
  uid_workload "$uid_U"
  run
  want_status 0 "the broker's member by UID alone"
  want_lines "the broker's member by UID alone" "FINDING UNKNOWN"
  for step in "$uid_broker_step" "$uid_gsa_step" "$uid_signing_step"; do
    want_text "PASS $step: " "the broker's member by UID alone"
  done
  passed "(uc) the broker's member by UID alone on the broker's account exits 0, the broker step taking it as its witness"
fi

# ud: the broker's member by UID alone on the broker's workload binding, the broker's minting grant
# planted: its chains to the operator's account and the signing key are the broker's (designed), so
# no line names the member and the run's lines are the grant's own; the control, the broker's UID
# another, makes the same chains the member's findings, which shows they are read.
uid_chain_row() {
  uid_world
  uid_workload "$uid_U"
  uid_mints
  case "$1" in
    designed)
      run
      want_status 1 "the chain through the broker's member by UID"
      want_lines "the chain through the broker's member by UID" "FINDING UNKNOWN" "${uid_mints_lines[@]}"
      ;;
    control)
      sa_uid operator-cluster secrets-broker secrets-broker "$other_uid"
      run
      want_status 1 "the chain through a member by UID that names another UID"
      mapfile -t want < <(uid_bgk "$uid_U")
      want_lines "the chain through a member by UID that names another UID" "FINDING UNKNOWN" "${want[@]}" "${uid_mints_lines[@]}" \
        "UNKNOWN $uid_broker_step: the analysis lists neither $uid_N nor $uid_U2, one of which holds a permission on it by design, so it cannot be read as complete"
      ;;
  esac
}
if row ud; then
  each uid_chain_row designed control
  passed "(ud) the chain through the broker's member by UID is the broker's own, naming no member by UID on the gsa and signing steps, and is printed as the member's finding once the broker's UID is another"
fi

if row ue; then
  uid_world
  sa_uid operator-cluster legion worker "$other_uid"
  uid_workload "$uid_N" "$uid_U2"
  uid_mints
  run --report "$temporary_dir/report.json"
  want_status 1 "legion/worker's member by UID beside the broker's name member"
  mapfile -t want < <(uid_bgk "$uid_U2")
  want_lines "legion/worker's member by UID beside the broker's name member" "FINDING UNKNOWN" "${want[@]}" "${uid_mints_lines[@]}"
  jq -e --arg p "$uid_U2" --arg broker_res "$broker_res" --arg gsa_res "$gsa_res" --arg signing_res "$signing_res" \
    --arg b "$(uid_b)" --arg g "$(uid_g "$uid_U2")" --arg k "$(uid_k "$uid_U2")" '
    .unknown == [] and (.findings | length) == 5 and ([.findings[] | select(.principal == $p)] | length) == 3
    and any(.findings[]; . == {principal: $p, right: $b, role: "roles/iam.workloadIdentityUser", resource: $broker_res,
      permissions: ["iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.getOpenIdToken"], granted_at: $broker_res})
    and any(.findings[]; . == {principal: $p, right: $g, role: "roles/iam.workloadIdentityUser", resource: $gsa_res,
      permissions: ["iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.getOpenIdToken", "iam.serviceAccounts.signJwt",
        "iam.serviceAccounts.signBlob", "iam.serviceAccounts.implicitDelegation"], granted_at: $broker_res})
    and any(.findings[]; . == {principal: $p, right: $k, role: "roles/iam.workloadIdentityUser", resource: $signing_res,
      permissions: ["secretmanager.versions.access"], granted_at: $broker_res})' "$temporary_dir/report.json" >/dev/null ||
    fail "legion/worker's member by UID: the report does not hold its three findings with their parts (beside the broker's two) and an empty unknown: $(jq -c '{findings, unknown}' "$temporary_dir/report.json")"
  passed "(ue) a member by UID of another ServiceAccount beside the broker's name member is a finding on the broker, gsa and signing steps, each in the report with its parts"
fi

if row uf; then
  uid_world
  sa_uid operator-cluster legion worker "$other_uid"
  uid_workload "$uid_U2"
  uid_mints
  run
  want_status 1 "legion/worker's member by UID alone on the broker's account"
  mapfile -t want < <(uid_bgk "$uid_U2")
  want_lines "legion/worker's member by UID alone on the broker's account" "FINDING UNKNOWN" "${want[@]}" "${uid_mints_lines[@]}" "$uid_neither"
  passed "(uf) a member by UID of another ServiceAccount alone is the same three findings, and the broker step's UNKNOWN names both of the broker's members"
fi

if row ug; then
  uid_world
  iam "$gsa_res" roles/iam.serviceAccountTokenCreator "$uid_S" "$uid_N" "$uid_U"
  run
  want_status 1 "the broker's three members holding roles/iam.serviceAccountTokenCreator on the operator's account"
  want=()
  for member in "$uid_S" "$uid_N" "$uid_U"; do
    want+=("FINDING $member: $(uid_t)" "FINDING $member: $(uid_t2 "$member")")
  done
  want_lines "the broker's three members holding roles/iam.serviceAccountTokenCreator on the operator's account" "FINDING UNKNOWN" "${want[@]}"
  passed "(ug) the broker's subject-form name member, its name member and its member by UID holding roles/iam.serviceAccountTokenCreator on the operator's account are each the same finding, the broker's minting grant naming its open route"
fi

uid_unread_row() {
  local dir reason line
  if [ "$1" = default ]; then base_world; else uid_world; fi
  dir="$world/clusters/operator-cluster"
  uid_workload "$uid_N" "$uid_U"
  uid_mints
  case "$1" in
    refused) : >"$dir/refuse-serviceaccount-read" ;;
    missing) edit "$dir/serviceaccounts.json" 'map(select(.namespace != "secrets-broker" or .name != "secrets-broker"))' ;;
    garbage | empty | object | emptylist) : >"$dir/$1-serviceaccount" ;;
  esac
  reason="$(uid_unread_reason "$1")"
  run
  want_status 1 "the broker's UID unread ($1)"
  if [ "$1" = garbage ]; then
    # The reason ends with jq's own error, which each jq words its own way.
    [ "$(count_prefix 'FINDING ')" -eq 2 ] && [ "$(count_prefix 'UNKNOWN ')" -eq 3 ] ||
      fail "the broker's UID unread ($1): not three UNKNOWN lines beside the broker's minting grant's two FINDING lines"
    for line in "${uid_mints_lines[@]}"; do want_line "$line" "the broker's UID unread ($1)"; done
    while IFS= read -r line; do
      awk -v p="$line" 'index($0, p) == 1 { found = 1 } END { exit !found }' <<<"$output" ||
        fail "the broker's UID unread ($1): no line starting '$line'"
    done < <(uid_bgk_unknown "$uid_U" "$reason")
  else
    mapfile -t want < <(uid_bgk_unknown "$uid_U" "$reason")
    want_lines "the broker's UID unread ($1)" "FINDING UNKNOWN" "${want[@]}" "${uid_mints_lines[@]}"
  fi
  ! has_prefix "PASS $uid_broker_step: " || fail "the broker's UID unread ($1): the broker step passed"
}
if row uh; then
  each uid_unread_row refused missing garbage empty object emptylist default
  passed "(uh) with the broker's UID unread (refused, missing, an answer that is no list, a UID that is no UUID), its member by UID reads UNKNOWN on the broker, gsa and signing steps, naming why"
fi

if row ui; then
  uid_world
  uid_workload "$uid_U"
  uid_mints
  : >"$world/clusters/operator-cluster/refuse-serviceaccount-read"
  run
  want_status 1 "the broker's member by UID alone, its UID unread"
  mapfile -t want < <(uid_bgk_unknown "$uid_U" "$uid_refused")
  want_lines "the broker's member by UID alone, its UID unread" "FINDING UNKNOWN" "${want[@]}" "${uid_mints_lines[@]}" "$uid_not_n"
  passed "(ui) the broker's member by UID alone, its UID unread, reads UNKNOWN on the broker, gsa and signing steps and for the name member as the witness"
fi
