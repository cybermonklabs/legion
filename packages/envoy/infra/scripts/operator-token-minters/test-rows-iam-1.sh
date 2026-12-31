# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

gsa_facts() {
  local minted="iam.serviceAccounts.getAccessToken," minter=roles/iam.serviceAccountTokenCreator
  local cluster="container.serviceAccounts.createToken," admin="roles/container.admin, granted at $project_res" first second
  item_gsa
  case "$1" in
    ci-runner | worker)
      iam "$project_res" roles/container.admin "$holder"
      finds_with "$cluster" " on $project_res through $admin"
      ;;
    getAccessToken | getOpenIdToken | signJwt | signBlob | actAs | implicitDelegation) alone "$gsa_res" "iam.serviceAccounts.$1" ;;
    createKey) alone "$gsa_res" iam.serviceAccountKeys.create ;;
    broker-minter)
      iam "$broker_res" "$minter" "$holder"
      finds_with "$minted" " on $broker_res through $minter, granted at $broker_res"
      ;;
    nodes) alone "$project_res" container.replicationControllers.create container.replicationControllers.update container.nodes.proxy ;;
    fleet-admin)
      iam "$project_res" roles/gkehub.admin "$holder"
      finds "gkehub.memberships.create, gkehub.memberships.update, gkehub.namespaces.create, gkehub.namespaces.update, gkehub.rbacrolebindings.create, gkehub.rbacrolebindings.update, gkehub.membershipbindings.create, gkehub.membershipbindings.update, gkehub.scopes.create, gkehub.scopes.update, gkehub.scopes.setIamPolicy, gkehub.features.create, gkehub.features.update on $project_res through roles/gkehub.admin, granted at $project_res"
      ;;
    chain)
      first="chain-applier@$project.iam.gserviceaccount.com"
      iam "$project_res" roles/container.admin "serviceAccount:$first"
      iam "//iam.googleapis.com/projects/$project/serviceAccounts/$first" "$minter" "$holder"
      finds_with "$cluster" " on $project_res: $holder -> impersonates serviceAccount:$first ($minter) -> $admin"
      owns "FINDING serviceAccount:$first: "
      ;;
    long-chain)
      first="long-applier@$project.iam.gserviceaccount.com" second="long-relay@$project.iam.gserviceaccount.com"
      iam "$project_res" roles/container.admin "serviceAccount:$first"
      iam "//iam.googleapis.com/projects/$project/serviceAccounts/$first" roles/iam.serviceAccountUser "serviceAccount:$second"
      iam "//iam.googleapis.com/projects/$project/serviceAccounts/$second" "$minter" "$holder"
      finds_with "$cluster" " on $project_res: $holder -> impersonates serviceAccount:$second ($minter) -> impersonates serviceAccount:$first (roles/iam.serviceAccountUser) -> $admin"
      owns "FINDING serviceAccount:$first: "
      owns "FINDING serviceAccount:$second: "
      ;;
    broker-on-project)
      iam "$project_res" "$minter" "serviceAccount:$broker"
      wants_with "FINDING serviceAccount:$broker: $minted" " on $gsa_res through $minter, granted at $project_res"
      owns "FINDING serviceAccount:$broker: iam.serviceAccounts."
      return
      ;;
    broker-key-admin)
      iam "$gsa_res" roles/iam.serviceAccountKeyAdmin "serviceAccount:$broker"
      wants "FINDING serviceAccount:$broker: iam.serviceAccountKeys.create on $gsa_res through roles/iam.serviceAccountKeyAdmin, granted at $gsa_res"
      return
      ;;
    member-admin)
      need_cluster grade-cluster
      item_gsa example-grade
      iam "$grade_res" roles/container.admin "$holder"
      finds_with "container.namespaces.create, container.namespaces.update, container.serviceAccounts.create, container.serviceAccounts.update, container.pods.create, container.pods.update," " on $grade_res through roles/container.admin, granted at $grade_res"
      ;;
  esac
  owns "FINDING $holder: "
}
if row d e o ad ae ag; then
  shared 1 "a right held by a Google service account" gsa_facts ci-runner worker getAccessToken getOpenIdToken signJwt signBlob actAs implicitDelegation createKey \
    broker-minter nodes fleet-admin chain long-chain
  passed "(d) roles/container.admin held by a CI account's or an agent's Google service account exits 1 naming it"
  passed "(e) each of the seven Google service account permissions held on the operator's account exits 1 naming it"
  passed "(o) a minter of the broker account's own tokens is a holder of the operator's power"
  passed "(ad) container.replicationControllers.create and update and container.nodes.proxy, each held by an agent's Google service account through a role granting it alone, are each a finding naming it"
  passed "(ae) a CI account holding roles/gkehub.admin on the pool project exits 1"
  passed "(ag) an agent's Google service account holding roles/iam.serviceAccountTokenCreator on a holder is a finding naming the chain"
  passed "(ag) a chain through two service accounts is followed to its outermost principal"
fi

if row o dd t; then
  shared 1 "a further right of the broker's account, or one on a fleet member" gsa_facts broker-on-project broker-key-admin member-admin
  passed "(o) the broker's allowance is its one binding on the operator's account, by name: the same role on the project is a finding"
  passed "(dd) the broker holding a second role on the operator's account, beside its roles/iam.serviceAccountTokenCreator, is a finding naming that role"
  passed "(t) a Google service account holding roles/container.admin on a fleet member's project exits 1 naming it"
fi

scratch_role_shared() {
  local role i=0
  base_world
  for role in "$@"; do
    i=$((i + 1))
    iam "$control_gsa_res" "$role" "serviceAccount:perm-$i@$project.iam.gserviceaccount.com"
  done
  run --namespace envoy-operator-control --gsa "$control_gsa"
  want_status 1 "each of $* on the scratch account"
  want_recorded "each of $* on the scratch account"
  i=0
  for role in "$@"; do
    i=$((i + 1))
    want_line_with "FINDING serviceAccount:perm-$i@$project.iam.gserviceaccount.com: " \
      " on $control_gsa_res through $role, granted at $control_gsa_res" "$role on the scratch account, held by perm-$i"
  done
}
if row f; then
  scratch_role_shared roles/iam.serviceAccountTokenCreator roles/iam.serviceAccountKeyAdmin roles/iam.serviceAccountUser
  passed "(f) roles/iam.serviceAccountTokenCreator, roles/iam.serviceAccountKeyAdmin and roles/iam.serviceAccountUser on the scratch account each exit 1"
fi

if row n; then
  base_world
  iam "$project_res" roles/cloudsql.admin "serviceAccount:$worker_gsa"
  subject_grant operator-cluster "$(sa_subject legion worker)" get "" secrets "" example-db broker-db-login
  iam "$bucket_res" roles/storage.objectViewer "serviceAccount:$worker_gsa"
  iam "$signing_res" roles/secretmanager.secretAccessor "serviceAccount:$worker_gsa"
  run --report "$temporary_dir/report.json"
  want_status 1 "one holder of each hold-writer right"
  report="$temporary_dir/report.json"
  for right in "cloudsql.users.create, cloudsql.users.update on $sql_res" "storage.objects.get on $bucket_res" "secretmanager.versions.access on $signing_res"; do
    jq -e --arg p "serviceAccount:$worker_gsa" --arg r "$right" 'any(.findings[]; .principal == $p and (.right | startswith($r)))' "$report" >/dev/null ||
      fail "the report does not list serviceAccount:$worker_gsa with $right: $(jq -c .findings "$report")"
  done
  jq -e 'any(.findings[]; .principal == "system:serviceaccount:legion:worker" and .right == "get secrets broker-db-login in example-db")' "$report" >/dev/null ||
    fail "the report does not list legion/worker getting the database Secret: $(jq -c .findings "$report")"
  passed "(n) one holder of each hold-writer right is a finding in the report"
fi

if row o; then
  base_world
  mapfile -t args < <(args_without --broker-account --broker-workload)
  run_only "${args[@]}"
  want_status 1 "the broker's binding without --broker-account"
  want_text "FINDING serviceAccount:$broker: iam.serviceAccounts.getAccessToken," "the broker's binding without --broker-account"
  passed "(o) the broker's roles/iam.serviceAccountTokenCreator on the operator's account is a finding unless --broker-account names it"
fi

if row q; then
  base_world
  mapfile -t people < <(seq -f 'user:person-%04g@example.com' 1 3000)
  iam "$gsa_res" roles/iam.serviceAccountTokenCreator "${people[@]}"
  run
  want_status 0 "3000 people beside the Workload Identity member"
  want_text "PASS live: minters of $gsa: 3003 holders listed" "3000 people beside the Workload Identity member"
  passed "(q) a Policy Analyzer answer longer than a pipe holds still finds its witness"
fi

if row di; then
  di_account=" lead@example-grade.iam.gserviceaccount.com"
  di_bound=30
  di_what="an RBAC User subject whose Google service account name starts with a space"
  base_world
  subject_grant operator-cluster "$(user_subject "$di_account")" create "" serviceaccounts token envoy-operator envoy-operator
  printf '%s\n' "exec timeout -k 5 $di_bound bash $(printf '%q' "$check") \"\$@\"" >"$temporary_dir/check-bounded.sh"
  run_script="$temporary_dir/check-bounded.sh" run
  [ "$status" -ne 124 ] && [ "$status" -ne 137 ] || fail "$di_what: the check did not end within ${di_bound}s"
  want_status 1 "$di_what"
  want_line "FINDING serviceAccount:$di_account: create serviceaccounts/token envoy-operator in envoy-operator" "$di_what"
  want_line "PASS live: minters of $di_account, which an RBAC finding names: 1 holders listed, each a person, a group judged by its members, Google's service agent or the one allowed by name, and 0 impersonation chains, each from such a principal or by design" "$di_what"
  want_recorded "$di_what"
  passed "(di) an RBAC User subject whose Google service account name starts with a space ends within ${di_bound}s, prints its RBAC finding, and passes its minters step"
fi
