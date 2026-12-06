# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-iam-5.sh: the rows of operator-token-minters.test.sh on Google
# IAM: the broker's ServiceAccount named by its UID with the pool project's number unread, in another
# pool or another cluster, under --pool-project, and on every IAM check. Sourced by the test after
# its world and helpers; its header says what the fakes model. The rows:
#
#   (uj) the pool project's number unread: the member by UID reads UNKNOWN naming that, beside the
#        signing key's and the renders bucket's own UNKNOWNs, and a member by another UID stays a
#        finding; the organization's owner, a service agent of that unread number, is a finding on
#        each check it holds, and nothing else is;
#   (uk) neither of the broker's members on the broker's account reads UNKNOWN naming both;
#   (ul) a member by the broker's UID in another pool, the UID unread, is a finding;
#   (uo) the broker's UID is read on --cluster's cluster alone: the broker's pair on another cluster
#        of the pool, under another UID, makes that cluster reviewed with the operator's rights and
#        changes no verdict of the member by UID;
#   (ut) with --pool-project example-pool, the member by UID of the pool's project and number passes
#        and is named in the broker step's PASS, and one of --project's number or pool is a finding;
#        a member by UID of ci/runner on relay@'s account is followed by the pool's number, and one
#        by --project's number is not;
#   (um) on every IAM check the member by the broker's UID is judged as the name member: their
#        findings as holders on the organization are twins, their chains through the broker are
#        designed, the ALLOWANCE of a credited grant's account has a twin, code: IAM's findings are
#        twins, and the steps a clean run passes are the checks the row lists.

uid_lines_with() {
  awk -v m="$1" -v t="${2:-}" '/^(FINDING|UNKNOWN|ALLOWANCE) / && index($0, m) > 0 && (t == "" || index($0, t) > 0)' <<<"$output"
}
uid_naming() {
  local what="$1" member="$2" got
  shift 2
  got="$(grep -F -- "$member" <<<"$output" || true)"
  [ "$(LC_ALL=C sort <<<"$got")" = "$(printf '%s\n' "$@" | LC_ALL=C sort)" ] ||
    fail "$what: the lines naming $member are not the ones wanted, but: ${got//$'\n'/ | }"
}
# uid_parity WHAT KIND A B [TEXT]: each KIND line of the principal A (holding TEXT) has a twin, the
# same line with B in place of A wherever A is in it (a chain names its outermost principal twice),
# and each of B's the other way; A has at least one.
uid_parity() {
  local what="$1" kind="$2" a="$3" b="$4" text="${5:-}" line n=0
  while IFS= read -r line; do
    n=$((n + 1))
    has_line "${line//"$a"/"$b"}" || fail "$what: '$line' has no twin naming $b"
  done < <(awk -v p="$kind $a: " -v t="$text" 'index($0, p) == 1 && (t == "" || index($0, t) > 0)' <<<"$output")
  [ "$n" -gt 0 ] || fail "$what: no $kind line of $a${text:+ holding '$text'}"
  while IFS= read -r line; do
    has_line "${line//"$b"/"$a"}" || fail "$what: '$line' has no twin naming $a"
  done < <(awk -v p="$kind $b: " -v t="$text" 'index($0, p) == 1 && (t == "" || index($0, t) > 0)' <<<"$output")
}

# --- (uj) The pool project's number unread: the member by UID cannot be compared, and one of another
# UID still can. GKE's service agent is unbound, since its project's number is unread too; the
# organization's owner, the project's Compute Engine service agent, stays, and with that number
# unread it is the service agent of none of the projects the check reads, so it is a finding on each
# check it holds: each line naming it is such a finding (uid_agent_unread), and the row holds every
# other line to its set. The broker's minting grant is planted (uid_mints), the link of the gsa
# step's chains through the broker's members; the signing step reads UNKNOWN as a whole. ---
# uid_agent_unread WHAT: at least one line names the compute agent, each is a FINDING ending with
# the unread number's note, and output drops them, for want_lines over the rest.
uid_agent_unread() {
  local note=" (the service agent of project number $number, none of the projects this check reads)" odd
  [ "$(count_prefix "FINDING $compute_agent: ")" -gt 0 ] || fail "$1: the organization's owner, a service agent of the unread number, is no finding"
  odd="$(awk -v a="$compute_agent: " -v p="FINDING $compute_agent: " -v n="$note" 'index($0, a) > 0 && !(index($0, p) == 1 && index($0, n) > 0)' <<<"$output")"
  [ -z "$odd" ] || fail "$1: a line names the organization's owner otherwise than as the unread number's agent: $odd"
  output="$(awk -v p="FINDING $compute_agent: " 'index($0, p) != 1' <<<"$output")"
}
uid_number_row() {
  uid_world
  : >"$world/refuse-project-describe"
  unbind "$project_res" roles/container.serviceAgent
  uid_mints
  case "$1" in
    broker)
      uid_workload "$uid_N" "$uid_U"
      run
      want_status 1 "the pool project's number unread"
      uid_agent_unread "the pool project's number unread"
      want_lines "the pool project's number unread" "FINDING UNKNOWN" "$uid_signing_unknown" "$uid_renders_unknown" "$uid_mints_gsa" \
        "$(uid_unknown "$uid_broker_step" "$(uid_b)" "$uid_U" "$uid_number_reason")" \
        "$(uid_unknown "$uid_gsa_step" "$(uid_g "$uid_U")" "$uid_U" "$uid_number_reason")"
      ;;
    other)
      sa_uid operator-cluster legion worker "$other_uid"
      uid_workload "$uid_N" "$uid_U2"
      run
      want_status 1 "the pool project's number unread, a member by another UID"
      uid_agent_unread "the pool project's number unread, a member by another UID"
      want_lines "the pool project's number unread, a member by another UID" "FINDING UNKNOWN" "$uid_signing_unknown" "$uid_renders_unknown" \
        "$uid_mints_gsa" "FINDING $uid_U2: $(uid_b)" "FINDING $uid_U2: $(uid_g "$uid_U2")"
      ;;
  esac
}
if row uj; then
  each uid_number_row broker other
  passed "(uj) with the pool project's number unread, the broker's member by UID reads UNKNOWN naming it, and a member by another UID stays a finding"
fi

if row uk; then
  uid_world
  uid_workload
  run
  want_status 2 "neither of the broker's members on its account"
  want_lines "neither of the broker's members on its account" "FINDING UNKNOWN" "$uid_neither"
  passed "(uk) neither of the broker's members on the broker's account reads UNKNOWN naming both"
fi

if row ul; then
  uid_world
  : >"$world/clusters/operator-cluster/refuse-serviceaccount-read"
  member="$(uid_member "$broker_uid" other-project.svc.id.goog)"
  uid_workload "$uid_N" "$member"
  uid_mints
  run
  want_status 1 "a member by the broker's UID in another pool"
  mapfile -t want < <(uid_bgk "$member")
  want_lines "a member by the broker's UID in another pool" "FINDING UNKNOWN" "${want[@]}" "${uid_mints_lines[@]}"
  passed "(ul) a member by the broker's UID in another pool, the UID unread, is a finding on the broker, gsa and signing steps"
fi

# --- (uo) The broker's pair on another cluster of the pool, under another UID: the cluster, Autopilot
# so no node escape is read, is reviewed with the operator's cluster's rights and holds no holder,
# and the member by UID is still allowed by the UID of --cluster's cluster. ---
if row uo; then
  uid_world
  uid_workload "$uid_N" "$uid_U"
  add_cluster other-cluster us-east1
  edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {autopilot: {enabled: true}} else . end)'
  add_sa other-cluster secrets-broker secrets-broker
  sa_uid other-cluster secrets-broker secrets-broker "$other_uid"
  run
  want_status 0 "the broker's pair on another cluster under another UID"
  want_lines "the broker's pair on another cluster under another UID" "FINDING UNKNOWN"
  want_line "REVIEWED cluster:$project/us-east1/other-cluster: namespace secrets-broker exists there, so its ServiceAccount secrets-broker/secrets-broker acts as the broker account $broker through the workload pool $project.svc.id.goog; the cluster is reviewed with the operator's cluster's rights" \
    "the broker's pair on another cluster under another UID"
  uid_pass "$uid_broker_step" "$uid_pair_note $uid_N and, by its UID on cluster operator-cluster, as $uid_U" \
    "the broker's pair on another cluster under another UID"
  passed "(uo) the broker's UID is read on --cluster's cluster alone: its pair on another cluster under another UID makes that cluster reviewed, and its member by UID is allowed"
fi

# --- (ut) The member by UID names the pool's project and number, not --project's: the run with
# --pool-project example-pool (number 333333333333, no cluster of its own), the operator's and the
# broker's accounts bound to the pool's name members, and relay@ (a User) able to create pods in
# envoy-operator, so its minters are read too. The pool's other steps read UNKNOWN (its fleet is not
# listed, as row r shows), so each item holds the lines that name its member, the broker step's and,
# for the follow-* items, the follow's. ---
uid_np="serviceAccount:example-pool.svc.id.goog[secrets-broker/secrets-broker]"
uid_pool_row() {
  local member become up
  up="$(uid_member "$broker_uid" example-pool.svc.id.goog 333333333333)"
  uid_world
  mkdir -p "$world/numbers" "$world/pool-clusters"
  echo 333333333333 >"$world/numbers/example-pool"
  echo '[]' >"$world/pool-clusters/example-pool.json"
  unbind "$gsa_res" roles/iam.workloadIdentityUser
  iam "$gsa_res" roles/iam.workloadIdentityUser "serviceAccount:example-pool.svc.id.goog[envoy-operator/envoy-operator]"
  subject_grant operator-cluster "$(user_subject "$relay")" create "" pods "" envoy-operator ""
  case "$1" in
    pool) member="$up" ;;
    project-number) member="$(uid_member "$broker_uid" example-pool.svc.id.goog "$number")" ;;
    project-pool) member="$uid_U" ;;
    follow-pool) member="$(uid_member "$ci_uid" example-pool.svc.id.goog 333333333333)" ;;
    follow-project) member="$(uid_member "$ci_uid" example-pool.svc.id.goog "$number")" ;;
  esac
  case "$1" in
    follow-*)
      add_sa operator-cluster ci runner
      sa_uid operator-cluster ci runner "$ci_uid"
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" ci ""
      iam "$relay_res" roles/iam.workloadIdentityUser "$member"
      uid_workload "$uid_np"
      ;;
    project-*)
      uid_mints
      uid_workload "$uid_np" "$member"
      ;;
    *) uid_workload "$uid_np" "$member" ;;
  esac
  run --pool-project example-pool
  want_status 1 "the pool's member by UID ($1)"
  case "$1" in
    pool)
      uid_pass "$uid_broker_step" "$uid_pair_note $uid_np and, by its UID on cluster operator-cluster, as $member" "the pool's member by UID"
      [ -z "$(uid_lines_with "$member")" ] || fail "the pool's member by UID: a line names it: $(uid_lines_with "$member")"
      ;;
    project-*)
      mapfile -t want < <(uid_bgk "$member")
      uid_naming "a member by UID of --project's ${1#project-}" "$member" "${want[@]}"
      ! has_prefix "PASS $uid_broker_step: " || fail "a member by UID of --project's ${1#project-}: the broker step passed"
      ;;
    follow-*)
      uid_pass "$uid_broker_step" "$uid_pair_note $uid_np and, by its UID on cluster operator-cluster, as $up" "ci/runner's member by UID on relay@'s account ($1)"
      uid_naming "ci/runner's member by UID on relay@'s account ($1)" "$member" \
        "FINDING $member: iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken on $relay_res through roles/iam.workloadIdentityUser, granted at $relay_res"
      become=""
      [ "$1" != follow-pool ] ||
        become="FINDING system:serviceaccount:legion:worker: create pods in ci, so it can become system:serviceaccount:ci:runner, which can act as $relay through Workload Identity"
      [ "$(uid_lines_with ", so it can become system:serviceaccount:ci:runner, which can act as $relay through Workload Identity")" = "$become" ] ||
        fail "ci/runner's member by UID on relay@'s account ($1): the lines that follow it are not '${become:-none}', but: $(uid_lines_with ", so it can become system:serviceaccount:ci:runner, which can act as $relay")"
      ;;
  esac
}
if row ut; then
  each uid_pool_row pool project-number project-pool follow-pool follow-project
  passed "(ut) with --pool-project example-pool, the broker's member by UID of the pool's project and number passes, named in the broker step's PASS, and one of --project's number or pool is a finding; a member by UID of ci/runner is followed by the pool's number and not by --project's"
fi

# --- (um) The inventory of every IAM check: the member by the broker's UID is judged as the name
# member on each. The class is gke, dm, gsa, broker, sql, dbsecret, state, signing, fleet, renders, a fleet
# member's project (gke:<project>), an RBAC finding's account (rbac-account:<email>), a credited
# grant's account (residual-account:<email>), each ancestor (ancestor:<folder or organization>) and
# code: IAM. uid_checks lists each live one but residual-account as a holder of roles/owner on the
# organization is named on it, CHECK|STEP|the start of its right|the end of it, where STEP is the step
# of a check every run makes (empty for one that a world must make run) and a start that ends ", "
# leaves out the permissions after it. The items: direct (uid_N and uid_U hold roles/owner on the
# organization, which every check's analysis sees), chain (the broker account holds it, uid_U beside
# uid_N on its workload binding), residual (both hold Token Creator on comment-delivery's account in
# the broker's pod fence's world), completeness (the steps a clean run passes are the checks listed)
# and code (a preview gives both roles/owner on the project). ---
uid_minter_perms="iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.actAs, iam.serviceAccounts.implicitDelegation, iam.serviceAccountKeys.create, iam.serviceAccounts.setIamPolicy"
uid_owner_tail=" through roles/owner, granted at $org_res"
uid_checks=(
  "gke|live: GKE IAM on project $project|container.serviceAccounts.createToken, container.clusters.impersonate, | on $project_res$uid_owner_tail"
  "dm|live: Deployment Manager on project $project|deploymentmanager.deployments.create, deploymentmanager.deployments.update| on $project_res$uid_owner_tail, by which Deployment Manager creates a deployment's resources as the project's Google APIs service agent, which holds roles/editor there"
  "gsa|live: minters of $gsa|$uid_minter_perms| on $gsa_res$uid_owner_tail"
  "broker|$uid_broker_step|$uid_minter_perms| on $broker_res$uid_owner_tail"
  "sql|live: hold writers: Cloud SQL users of example-instance|cloudsql.users.create, cloudsql.users.update| on $sql_res$uid_owner_tail"
  "dbsecret|live: hold writers: Secret example-db/broker-db-login|container.secrets.get| on $project_res$uid_owner_tail"
  "state|live: hold writers: the broker program's state in gs://example-state|storage.objects.get| on $bucket_res$uid_owner_tail"
  "signing|$uid_signing_step|secretmanager.versions.access, secretmanager.secrets.setIamPolicy| on $signing_res$uid_owner_tail"
  "fleet|live: who can register a cluster to, or write namespaces and RBAC on, the fleet of project $project|gkehub.memberships.create, gkehub.memberships.update| on $project_res$uid_owner_tail"
  "renders|live: render writers of gs://$renders_bucket|storage.objects.create, storage.objects.delete| on $renders_res$uid_owner_tail"
  "ancestor:organizations/$org|live: who can set IAM on organizations/$org|resourcemanager.organizations.setIamPolicy, iam.roles.update| on $org_res$uid_owner_tail"
  "gke:example-grade||container.namespaces.create, container.namespaces.update, | on $grade_res$uid_owner_tail"
  "rbac-account:$grade_ci||$uid_minter_perms| on $grade_ci_res$uid_owner_tail"
)
uid_owner_lines() {
  local entry name start end
  for entry in "${uid_checks[@]}"; do
    IFS='|' read -r name _ start end <<<"$entry"
    [ "$name" != "${3:-}" ] || continue
    case "$start" in
      *", ") awk -v p="FINDING $2: $start" -v s="$end" 'index($0, p) == 1 && length($0) >= length(p) + length(s) &&
        substr($0, length($0) - length(s) + 1) == s { found = 1 } END { exit !found }' <<<"$output" ;;
      *) has_line "FINDING $2: $start$end" ;;
    esac || fail "$1: $2 has no FINDING on the check $name ('$start…$end')"
  done
}
uid_inventory_row() {
  local entry step line known listed=()
  case "$1" in
    direct)
      uid_world
      edit_roles '.["roles/owner"] += ["storage.objects.create", "storage.objects.delete"]'
      grade_member
      cluster_admin grade-cluster "$(user_subject "$grade_ci")"
      iam "$org_res" roles/owner "$uid_N" "$uid_U"
      run
      uid_parity "the broker's members holding roles/owner on the organization" FINDING "$uid_N" "$uid_U"
      [ -z "$(uid_lines_with "$uid_N" " on $broker_res")$(uid_lines_with "$uid_U" " on $broker_res")" ] ||
        fail "the broker's members holding roles/owner on the organization: a line on the broker's account names one: $(uid_lines_with "$uid_U" " on $broker_res")"
      uid_owner_lines "the broker's members holding roles/owner on the organization" "$uid_N" broker
      ;;
    chain)
      uid_world
      edit_roles '.["roles/owner"] += ["storage.objects.create", "storage.objects.delete"]'
      grade_member
      cluster_admin grade-cluster "$(user_subject "$grade_ci")"
      uid_workload "$uid_N" "$uid_U"
      iam "$org_res" roles/owner "serviceAccount:$broker"
      run
      [ -z "$(uid_lines_with "$uid_N")$(uid_lines_with "$uid_U")" ] ||
        fail "the broker account holding roles/owner on the organization: a line names one of its members: $(uid_lines_with "$uid_N")$(uid_lines_with "$uid_U")"
      uid_owner_lines "the broker account holding roles/owner on the organization" "serviceAccount:$broker"
      ;;
    residual)
      fence_world
      sa_uid operator-cluster dispatch envoy-broker "$broker_uid"
      iam "$comment_delivery_res" roles/iam.serviceAccountTokenCreator "$fence_wi_member" "$uid_U"
      fence_run
      ! has_prefix "UNKNOWN run: " || fail "the broker's members minting comment-delivery's token: the run stopped"
      uid_parity "the broker's members minting comment-delivery's token" ALLOWANCE "$fence_wi_member" "$uid_U" \
        " on $comment_delivery_res through roles/iam.serviceAccountTokenCreator, granted at $comment_delivery_res, so it can act as serviceAccount:$comment_delivery, "
      ;;
    completeness)
      uid_world
      run
      for entry in "${uid_checks[@]}"; do
        IFS='|' read -r _ step _ _ <<<"$entry"
        [ -z "$step" ] || listed+=("$step")
      done
      while IFS= read -r line; do
        known=false
        for step in "${listed[@]}"; do
          [[ "$line" != "PASS $step: "* ]] || known=true
        done
        [ "$known" = true ] || fail "a clean run's IAM checks: '$line' is the PASS of a check (um) does not list"
      done < <(grep -E '^PASS live: (GKE IAM|Deployment Manager|minters of|hold writers|who can register|who can set IAM on|render writers of) ' <<<"$output" || true)
      for step in "${listed[@]}"; do
        want_text "PASS $step: " "a clean run's IAM checks"
      done
      ;;
    code)
      uid_world
      refuse_live
      broker_member_step broker-by-uid "$uid_U"
      preview_step owners gcp:projects/iAMBinding:IAMBinding \
        "$(jq -nc --arg p "$project" --arg n "$uid_N" --arg u "$uid_U" '{project: $p, role: "roles/owner", members: [$n, $u]}')"
      run
      uid_parity "the broker's members given roles/owner by the code" FINDING "$uid_N" "$uid_U"
      [ -z "$(uid_lines_with "$uid_N" " on $broker_res")$(uid_lines_with "$uid_U" " on $broker_res")" ] ||
        fail "the broker's members given roles/owner by the code: a line on the broker's account names one: $(uid_lines_with "$uid_U" " on $broker_res")"
      ;;
  esac
}
if row um; then
  each uid_inventory_row direct chain residual completeness code
  passed "(um) on every IAM check the broker's member by UID is judged as its name member: twin findings as holders, designed chains through the broker, a twin ALLOWANCE on a credited grant's account, twin code findings, and a clean run passes the checks listed"
fi
