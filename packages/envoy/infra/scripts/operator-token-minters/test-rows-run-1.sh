# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # the world, its names, its helpers and the output and status a run sets are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-run-1.sh: the rows of operator-token-minters.test.sh on the run
# as a whole: a clean world, a standing person, the permission names, reads that saw nothing, each
# step's witness, a refused identity, the admin tag, and the report and its fixture. Sourced by the
# test after its world and helpers; its header says what the fakes model. The rows:
#
#   (a)  a world where no person holds anything, the system namespaces, Google's service agents and
#        the Workload Identity member alone exits 0 with no FINDING and no UNKNOWN, and a project with
#        the operator's cluster alone prints that it has no other;
#   (sp) a standing person is a finding: a person holding a checked right in IAM (on the operator's
#        account, on the organization, through an expanded group, on a hold writer's resource, in a
#        preview) or in RBAC (bound to cluster-admin) is a FINDING naming the person, the right and
#        where it was granted, and the run exits 1; the same world with those grants removed exits
#        0; a person bound to a right no review asks is counted among the binding subjects, never as
#        none; controls: a copy that passes every `user:` member (checks.sh) prints no IAM finding
#        for them, and a copy that allows an email User subject (principals.sh) prints no RBAC one;
#   (sb) a standing person bound in a cluster is a finding: someone@example.com, an email-shaped
#        User subject, bound by a RoleBinding and by a ClusterRoleBinding to rights the check asks,
#        on the operator's cluster and on another cluster of the pool, is a FINDING naming the
#        person and each right, granted at that binding (--report), and the run exits 1; control: a
#        copy that allows an email User subject (principals.sh) misses each and exits 0;
#   (h)  a permission name missing from roles/container.admin's list fails the run, naming it;
#   (i)  an empty listing exits 2 with UNKNOWN: agent namespaces holding no ServiceAccount, a Policy
#        Analyzer answer listing no one, an analysis not fully explored;
#   (j)  each live step's witness: the operator account's analysis without its Workload Identity
#        member, and an RBAC read whose cluster-admin binding does not answer, each read UNKNOWN;
#   (k)  with no identity that may run the live steps, each prints UNKNOWN naming the permission it
#        needs, and the run exits 2; a refused analysis names the three Cloud Asset permissions
#        Google requires on the scope and keeps Google's own line, and a copy dropping one fails;
#   (l)  the admin tag, read from the secret's Secret Manager annotations: ENVOY_OPERATOR at human
#        tier with --admin is a finding, each release waiting on one person's approval and no second
#        person's; without the admin annotation, at agent tier, and the scratch secret
#        ENVOY_OPERATOR_CONTROL at human tier without --admin each exit 1 naming the field; admin
#        held beside the annotations instead of in them is a finding too (the read's control); no
#        such secret passes, naming the secret and the secrets the prefix's project lists under it,
#        and reads UNKNOWN where that project lists none under the prefix (a mistyped prefix beside
#        the real secret, a project holding none, a prefix naming another project), where it lists
#        a secret whose id ends with the secret's slug under another prefix (a shorter prefix,
#        agent-, beside the real agent-secrets-envoy-operator) or the list is refused; controls: a
#        copy without the list check passes the mistyped prefix, a copy counting the prefix's
#        secrets alone (startswith) passes the shorter one, and a copy listing --project instead
#        passes another project's prefix; a refused describe, and a run with no --secrets-prefix,
#        read UNKNOWN;
#   (m)  --report writes run_at, findings, credited and residuals ([] each for a run that credits
#        nothing; row fa holds their entries), unknown, allowances ([] for a run given none) and
#        steps (the step census, row sc), with a stubbed UNKNOWN step listed under unknown;
#   (v)  the report's findings carry role, resource, permissions and granted_at beside principal
#        and right, on an IAM finding and on an RBAC finding;
#   (z)  the fixture testdata/operator-token-minters-report.json is the --report of fence_check (the
#        script whose contract holds the test's example workload policies) in the broker's pod
#        fence's world (fence_world) with an IAM finding, grade-ci's RBAC findings, the fence's
#        credits and residuals and an UNKNOWN, run_at fixed; the row fails when the committed file
#        differs (OPERATOR_MINTERS_WRITE_FIXTURE=1 rewrites it, and OPERATOR_MINTERS_FIXTURE names
#        another file to compare, as the row's control does);
#   (al) a run that stops mid-way leaves an UNKNOWN report, never the old one, and a usage error
#        leaves none.

if row a; then
  base_world
  run
  want_status 0 "a clean world"
  [ "$(count_prefix 'FINDING ')" -eq 0 ] && [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] || fail "a clean world printed a FINDING or an UNKNOWN"
  want_line "PASS live: Workload Identity: the project runs the operator's cluster operator-cluster alone" "a clean world"
  for step in "permission names" "code: RBAC" "code: IAM" "live: RBAC on operator-cluster" "live: GKE IAM on project $project" \
    "live: minters of $gsa" "live: minters of the broker account $broker" "live: hold writers: Cloud SQL users of example-instance" \
    "live: hold writers: Secret example-db/broker-db-login" "live: hold writers: the broker program's state in gs://example-state" \
    "live: hold writers: the signing key hold-signing-example" "admin tag of ENVOY_OPERATOR" \
    "live: who can register a cluster to, or write namespaces and RBAC on, the fleet of project $project" "live: who can set IAM on organizations/100"; do
    want_text "PASS $step: " "a clean world's $step"
  done
  want_line "PASS live: Workload Identity: the fleet of project $project: 1 membership(s) listed, every location reached: 1 the operator's cluster, 0 read above as clusters of the project, 0 read here, and the fleet holds no scope" \
    "a clean world's fleet"
  passed "(a) a world where no person holds anything, the system namespaces, Google's service agents and the Workload Identity member alone exit 0, and a project with the operator's cluster alone says so"
fi

# --- (sp) A standing person is a finding, in IAM and in RBAC. Each person below holds a right the
# reading asks about, with no second person approving its use, so each is a standing holder of the
# operator identity (INFRA-840's R16) and a FINDING names the person, the right and where the right
# was granted. These are the shapes the base world's people held before R16, each planted here:
# mallory@ mints the operator's account's token; eve@ owns the organization; admin@ holds
# roles/container.admin through the group cluster-admins; dba@ writes the broker database's users;
# reader@ reads the broker program's state; declared@ is given roles/container.admin by a preview.
# The RBAC side reaches a person by each of k8s_subject's three paths: alice@ is bound to
# cluster-admin on the operator's cluster (bound_subjects, step-rbac.sh), carol@ to cluster-admin on
# another cluster of the pool (bound_subjects, step-workload-identity.sh), and bob@ may patch the
# Deployment envoy-operator by name (named_principal, live_named). The base world's RBAC lost no
# person to this row, as its IAM did: the only User subjects it binds are the operator's own Google
# service account and comment-delivery's, both service accounts. ---
readonly standing_people=(mallory@example.com eve@example.com admin@example.com dba@example.com reader@example.com declared@example.com
  alice@example.com carol@example.com bob@example.com)
# standing_people_world: the base world with each standing person planted.
standing_people_world() {
  base_world
  iam "$gsa_res" roles/iam.serviceAccountTokenCreator user:mallory@example.com
  iam "$org_res" roles/owner user:eve@example.com
  iam "$project_res" roles/container.admin group:cluster-admins@example.com
  iam "$project_res" roles/cloudsql.admin user:dba@example.com
  iam "$bucket_res" roles/storage.objectViewer user:reader@example.com
  edit "$world/preview.json" '.steps += [{op: "same", urn: "urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::declared-container",
    provider: "example-provider", newState: {urn: "urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::declared-container",
    custom: true, type: "gcp:projects/iAMMember:IAMMember", inputs: {project: $p, role: "roles/container.admin", member: "user:declared@example.com"}}}]' \
    --arg p "$project"
  cluster_admin operator-cluster "$(user_subject alice@example.com)"
  add_cluster other-cluster us-east1
  cluster_admin other-cluster "$(user_subject carol@example.com)"
  subject_grant operator-cluster "$(user_subject bob@example.com)" patch apps deployments "" envoy-operator envoy-operator
}
# standing_people_problems: each line or report entry the run of standing_people_world must hold
# that it does not, one a line: a FINDING line for each person, with the right and where it was
# granted, and a --report finding naming each with a granted_at.
standing_people_problems() {
  local want person
  for want in \
    "FINDING user:mallory@example.com: iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res through roles/iam.serviceAccountTokenCreator, granted at $gsa_res" \
    "FINDING user:eve@example.com: resourcemanager.organizations.setIamPolicy, iam.roles.update on $org_res through roles/owner, granted at $org_res" \
    "FINDING user:dba@example.com: cloudsql.users.create, cloudsql.users.update on $sql_res through roles/cloudsql.admin, granted at $project_res" \
    "FINDING user:reader@example.com: storage.objects.get on $bucket_res through roles/storage.objectViewer, granted at $bucket_res" \
    "FINDING user:alice@example.com: create serviceaccounts/token envoy-operator in envoy-operator" \
    "FINDING user:carol@example.com: create namespaces cluster-wide on cluster $project/us-east1/other-cluster"; do
    has_line "$want" || echo "no line '$want'"
  done
  has_prefix "FINDING user:bob@example.com: patch deployments.apps envoy-operator" ||
    echo "no FINDING of bob@example.com's patch of the Deployment envoy-operator by name"
  has_prefix "FINDING user:admin@example.com: container.serviceAccounts.createToken" ||
    echo "no FINDING of admin@example.com's container.serviceAccounts.createToken through the group cluster-admins"
  has_prefix "FINDING user:declared@example.com: container.serviceAccounts.createToken" ||
    echo "no FINDING of declared@example.com's container.serviceAccounts.createToken declared by the preview"
  for person in "${standing_people[@]}"; do
    jq -e --arg p "user:$person" 'any(.findings[]; .principal == $p and .granted_at != "")' "$temporary_dir/sp-report.json" >/dev/null ||
      echo "no --report finding of user:$person with where it was granted"
  done
}
if row sp; then
  standing_people_world
  run --report "$temporary_dir/sp-report.json"
  problems="$(standing_people_problems)"
  [ -z "$problems" ] || fail "a standing person is a finding: ${problems//$'\n'/; }"
  want_status 1 "a standing person in IAM and in RBAC"
  ! has_prefix "PASS live: minters of $gsa: " || fail "a standing person: the minters of the operator's account passed"
  ! has_prefix "PASS live: RBAC on operator-cluster: " || fail "a standing person: the RBAC step passed"
  # The person inside the group is named by the group's expansion: a stub that drops the expanded
  # members (as row gp's control does) misses admin@ and nothing else.
  OPERATOR_MINTERS_GROUP_STUB=drop run --report "$temporary_dir/sp-report.json"
  problems="$(standing_people_problems)"
  [[ "$problems" == *"through the group cluster-admins"* && "$problems" != *"mallory@"* && "$problems" != *"alice@"* ]] ||
    fail "the stub dropping expanded group members read as: ${problems:-nothing}"
  # The same world with each person's grant removed exits 0.
  edit "$world/iam.json" 'map(.members -= ($ARGS.positional | map("user:" + .)) | select(.members | length > 0)
    | select(.members != ["group:cluster-admins@example.com"]))' --args "${standing_people[@]}"
  edit "$world/preview.json" '.steps |= map(select(.urn | endswith("::declared-container") | not))'
  edit "$world/clusters/operator-cluster/grants.json" 'map(select(.subject.kind != "User" or ((.subject.name == "alice@example.com" or .subject.name == "bob@example.com") | not)))'
  edit "$world/clusters/other-cluster/grants.json" 'map(select(.subject != {kind: "User", name: "carol@example.com"}))'
  run
  want_status 0 "the standing people's world with their grants removed"
  [ "$(count_prefix 'FINDING ')" -eq 0 ] || fail "the standing people's world with their grants removed printed a FINDING"
  # A person bound to a right no review asks is reviewed and counted, never read as no subject.
  subject_grant operator-cluster "$(user_subject alice@example.com)" get "" configmaps "" legion ""
  run
  want_status 0 "a person bound to get configmaps alone"
  want_text ", 1 binding subjects, and anyone unauthenticated), " "a person bound to get configmaps alone"
  # Controls: a copy that passes every user: member, as the reading did before R16, prints no IAM
  # finding for them, and a copy that allows an email User subject prints no RBAC finding for alice@,
  # carol@ or bob@.
  copy="$(script_copy person-ok-iam)"
  plant "$(dirname "$copy")/operator-token-minters/checks.sh" '  case "$member" in' $'  case "$member" in\n    user:*) VERDICT=ok; return ;;'
  standing_people_world
  run_script="$copy" run --report "$temporary_dir/sp-report.json"
  problems="$(standing_people_problems)"
  [[ "$problems" == *"no line 'FINDING user:mallory@example.com: "* && "$problems" == *"no --report finding of user:eve@example.com "* &&
    "$problems" == *"through the group cluster-admins"* && "$problems" != *"alice@"* && "$problems" != *"carol@"* && "$problems" != *"bob@"* ]] ||
    fail "the control copy passing every user: member read as: ${problems:-nothing}"
  copy="$(script_copy person-ok-rbac)"
  plant "$(dirname "$copy")/operator-token-minters/principals.sh" '        *) SUBJECT="user:$name" ;;' \
    $'        *)\n          SUBJECT="user:$name"\n          if [[ "$name" =~ ^[^@/:[:space:]]+@[^@/:[:space:]]+\\.[^@/:[:space:]]+$ ]]; then SUBJECT_OK=true; fi\n          ;;'
  standing_people_world
  run_script="$copy" run --report "$temporary_dir/sp-report.json"
  problems="$(standing_people_problems)"
  [[ "$problems" == *"no line 'FINDING user:alice@example.com: "* && "$problems" == *"no line 'FINDING user:carol@example.com: "* &&
    "$problems" == *"bob@example.com's patch"* && "$problems" != *"mallory@"* ]] ||
    fail "the control copy allowing an email User subject read as: ${problems:-nothing}"
  passed "(sp) a standing person is a finding, in IAM (the operator's account, the organization, a group, a hold writer, a preview) and in RBAC (the operator's cluster, another cluster of the pool, a right limited by name), naming the right and where it was granted; the same world without the grants exits 0; a bound person is counted; controls: copies passing a user: member or an email User each miss them"
fi

# --- (sb) A standing person bound in a cluster is a finding: an email-shaped User subject is a
# person, and nobody holds the operator identity standing, a person included (INFRA-840's R16), so
# someone@ bound to a right the check asks, by a RoleBinding or a ClusterRoleBinding, on the
# operator's cluster or on another cluster of the pool, is a FINDING naming the person and the right,
# granted where the binding says. The control puts back the reading before R16, which allowed an
# email User subject (principals.sh), and misses each. ---
readonly bound_person=someone@example.com
# bound_person_grant CLUSTER NAME ARGS...: subject_grant of ARGS to the person on CLUSTER, its binding
# and role named NAME, so the API server's reason names the binding's kind and name.
bound_person_grant() {
  subject_grant "$1" "$(user_subject "$bound_person")" "${@:3}"
  edit "$world/clusters/$1/grants.json" '.[-1] |= (del(.binding) + {binding_name: $n, role_name: $n})' --arg n "$2"
}
bound_person_world() {
  base_world
  bound_person_grant operator-cluster someone-token create "" serviceaccounts token envoy-operator envoy-operator
  bound_person_grant operator-cluster someone-impersonate impersonate "" users "" "" ""
  add_cluster other-cluster us-east1
  bound_person_grant other-cluster someone-pods create "" pods "" envoy-operator ""
  bound_person_grant other-cluster someone-namespaces create "" namespaces "" "" ""
}
# bound_person_lines: the FINDING lines of bound_person_world's person, one a line, each with the
# binding kind its granted_at names in the report, a tab before it.
bound_person_lines() {
  local other=" on cluster $project/us-east1/other-cluster"
  printf '%s\t%s\n' \
    "FINDING user:$bound_person: create serviceaccounts/token envoy-operator in envoy-operator" RoleBinding \
    "FINDING user:$bound_person: impersonate users cluster-wide" ClusterRoleBinding \
    "FINDING user:$bound_person: create pods in envoy-operator, guarding envoy-operator/envoy-operator$other" RoleBinding \
    "FINDING user:$bound_person: create namespaces cluster-wide$other" ClusterRoleBinding
}
if row sb; then
  bound_person_world
  run --report "$temporary_dir/sb-report.json"
  want_status 1 "a person bound in a cluster"
  while IFS=$'\t' read -r line kind; do
    want_line "$line" "a person bound by a $kind"
    jq -e --arg p "user:$bound_person" --arg r "${line#FINDING user:"$bound_person": }" --arg k "RBAC: allowed by $kind " \
      'any(.findings[]; .principal == $p and .right == $r and (.granted_at | startswith($k)))' "$temporary_dir/sb-report.json" >/dev/null ||
      fail "a person bound by a $kind: the report holds no finding of '$line' granted by a $kind: $(jq -c --arg p "user:$bound_person" '[.findings[] | select(.principal == $p) | {right, granted_at}]' "$temporary_dir/sb-report.json")"
  done < <(bound_person_lines)
  ! has_prefix "PASS live: RBAC on operator-cluster: " || fail "a person bound on the operator's cluster: the RBAC step passed"
  ! has_prefix "PASS live: Workload Identity on $project/us-east1/other-cluster: " || fail "a person bound on another cluster: its step passed"
  # Control: a copy that allows an email User subject, as the reading did before R16.
  copy="$(script_copy bound-person-ok)"
  plant "$(dirname "$copy")/operator-token-minters/principals.sh" '        *) SUBJECT="user:$name" ;;' \
    $'        *)\n          SUBJECT="user:$name"\n          if [[ "$name" =~ ^[^@/:[:space:]]+@[^@/:[:space:]]+\\.[^@/:[:space:]]+$ ]]; then SUBJECT_OK=true; fi\n          ;;'
  run_script="$copy" run
  want_status 0 "the copy allowing an email User subject"
  ! has_prefix "FINDING user:$bound_person: " || fail "the copy allowing an email User subject still found $bound_person"
  passed "(sb) a standing person bound in a cluster is a finding: $bound_person bound by a RoleBinding and by a ClusterRoleBinding on the operator's cluster and on another cluster of the pool is a FINDING naming the person and each right, granted at that binding, and the run exits 1; control: a copy allowing an email User subject misses each and exits 0"
fi

if row h; then
  base_world
  edit_roles '.["roles/container.admin"] -= ["container.pods.exec"]'
  run
  want_status 2 "roles/container.admin without container.pods.exec"
  want_line "UNKNOWN permission names: container.pods.exec is not in roles/container.admin's includedPermissions, so no check that names it can find a holder" \
    "roles/container.admin without container.pods.exec"
  passed "(h) a permission name missing from roles/container.admin's list fails the run, naming it"
fi

if row i; then
  base_world
  mapfile -t args < <(args_without --agent-namespace)
  run_only "${args[@]}" --agent-namespace 'nobody-*'
  want_status 2 "agent namespaces holding no ServiceAccount"
  want_text "UNKNOWN live: RBAC on operator-cluster: the cluster lists no ServiceAccount in the agent namespaces" "agent namespaces holding no ServiceAccount"
  passed "(i) agent namespaces holding no ServiceAccount exit 2 with UNKNOWN"

  base_world
  : >"$world/empty-analysis"
  run
  want_status 2 "a Policy Analyzer that lists no one"
  want_text "UNKNOWN live: GKE IAM on project $project: the analysis lists no holder" "a Policy Analyzer that lists no one"
  passed "(i) a Policy Analyzer answer that lists no one exits 2 with UNKNOWN"

  base_world
  : >"$world/not-explored"
  run
  want_status 2 "an analysis not fully explored"
  want_text "UNKNOWN live: GKE IAM on project $project: the analysis was not fully explored" "an analysis not fully explored"
  passed "(i) an analysis not fully explored exits 2 with UNKNOWN"
fi

if row j; then
  base_world
  unbind "$gsa_res" roles/iam.workloadIdentityUser
  run
  want_status 2 "the operator's account without its Workload Identity member"
  want_text "UNKNOWN live: minters of $gsa: the analysis does not list $wi_member" "no Workload Identity member"
  passed "(j) the operator account's analysis without its Workload Identity member reads UNKNOWN"

  base_world
  : >"$world/clusters/operator-cluster/no-masters"
  run
  want_status 2 "an RBAC read whose cluster-admin binding does not answer"
  want_text "UNKNOWN live: RBAC on operator-cluster: the witness review, the cluster-admin binding's group system:masters, was not allowed" "no witness"
  passed "(j) an RBAC read whose cluster-admin binding does not answer reads UNKNOWN"
fi

# --- (k) No identity that may run the live steps. A refused analysis names the three permissions
# Google requires on the scope, cloudasset.assets.analyzeIamPolicy, searchAllResources and
# searchAllIamPolicies, and keeps Google's own line; control: a copy whose message drops
# searchAllResources fails the row's check. ---
analyze_names_all() {
  local step="$1" line needs name
  line="$(grep -F -- "UNKNOWN $step: Policy Analyzer refused the analysis (it needs " <<<"$output" || true)"
  [ -n "$line" ] || return 1
  # What the message says the analysis needs, apart from Google's own line after it.
  needs="${line#*"(it needs "}" needs="${needs%%"): "*}"
  for name in cloudasset.assets.analyzeIamPolicy cloudasset.assets.searchAllResources cloudasset.assets.searchAllIamPolicies; do
    [[ "$needs" == *"$name"* ]] || return 1
  done
  [[ "$needs" == *"on organizations/$org"* && "$line" == *"): ERROR: (gcloud.asset.analyze-iam-policy) PERMISSION_DENIED: $2" ]]
}
if row k; then
  base_world
  : >"$world/clusters/operator-cluster/refuse-sar"
  : >"$world/refuse-analyze"
  run
  want_status 2 "no identity that may run the live steps"
  want_text "UNKNOWN live: RBAC on operator-cluster: the API server refused the review (it needs create on subjectaccessreviews, container.subjectAccessReviews.create on GKE)" \
    "a refused review"
  for step in "live: GKE IAM on project $project" "live: minters of $gsa" "live: hold writers: Cloud SQL users of example-instance"; do
    want_text "UNKNOWN $step: Policy Analyzer refused the analysis (it needs cloudasset.assets.analyzeIamPolicy, cloudasset.assets.searchAllResources and cloudasset.assets.searchAllIamPolicies on organizations/$org, iam.roles.get for a custom role, and Google Workspace's groups.read to expand a group): ERROR: (gcloud.asset.analyze-iam-policy) PERMISSION_DENIED: Permission 'cloudasset.assets.analyzeIamPolicy' denied" \
      "a refused analysis"
  done
  [ "$(count_prefix 'FINDING ')" -eq 0 ] || fail "no identity that may run the live steps: a finding"
  passed "(k) with no identity that may run them, the live steps print UNKNOWN naming the permission, and the run exits 2"

  base_world
  : >"$world/refuse-analyze-search"
  run
  want_status 2 "an analysis refused for searchAllResources"
  analyze_names_all "live: minters of $gsa" "Caller doesn't have cloudasset.assets.searchAllResources permission on the requested scope" ||
    fail "the refused analysis does not name each of the three permissions and Google's own line: $(grep -F "UNKNOWN live: minters of $gsa" <<<"$output" || true)"
  copy="$(script_copy analyze-two-names)"
  plant "$(dirname "$copy")/operator-token-minters/iam-analysis.sh" 'cloudasset.assets.analyzeIamPolicy, cloudasset.assets.searchAllResources and cloudasset.assets.searchAllIamPolicies on $4' \
    'cloudasset.assets.analyzeIamPolicy and cloudasset.assets.searchAllIamPolicies on $4'
  run_script="$copy" run
  ! analyze_names_all "live: minters of $gsa" "Caller doesn't have cloudasset.assets.searchAllResources permission on the requested scope" ||
    fail "a copy whose message drops searchAllResources still passed the message check"
  passed "(k) a refused analysis names analyzeIamPolicy, searchAllResources and searchAllIamPolicies on the scope and keeps Google's line; a copy dropping searchAllResources fails the check"
fi

# --- (l) The admin tag, from the secret's annotations. A secret that releases the operator's
# credential is a standing route whatever its tags: with both, each release waits on one person's
# approval, the person an agent acts for included, and "An agent's request that is approved by the
# person the agent acts for has one person in it, not two, so it does not meet this rule either"
# (INFRA-840's c-operator-grant-door). The base world holds no ENVOY_OPERATOR, so each item that
# reads one stores it here. ---
readonly secret_id="projects/$number/secrets/agent-secrets-envoy-operator"
# What the step says it does not read, beside its PASS and its release finding.
readonly not_read="who can change the secret's annotations or create it (secretmanager.secrets.update on it, secretmanager.secrets.create on its project) is not read"
readonly no_route="PASS admin tag of ENVOY_OPERATOR: no such secret $secret_id, project $number lists 1 secret(s) whose id starts agent-secrets-, and none whose id ends with envoy-operator under any prefix: nothing releases the operator's credential through the broker; $not_read"
admin_tag_row() {
  local args script="$check" tag_step
  base_world
  case "$1" in
    present | no-admin | admin-outside | agent-tier | mistyped | mistyped-control | shorter | shorter-control) broker_secret ENVOY_OPERATOR true ;;
  esac
  case "$1" in
    mistyped-control)
      # The step before its list check: NOT_FOUND read as no route, whatever the list holds.
      script="$(script_copy "no-witness-$1")"
      tag_step="$(dirname "$script")/operator-token-minters/step-admin-tag.sh"
      plant "$tag_step" '    if [ "$listed" -eq 0 ]; then' '    if false; then'
      plant "$tag_step" '    elif [ -n "$slugged" ]; then' '    elif false; then'
      ;;
    shorter-control)
      # The step before the slug: the prefix's own secrets counted with startswith alone.
      script="$(script_copy "startswith-$1")"
      plant "$(dirname "$script")/operator-token-minters/step-admin-tag.sh" '    elif [ -n "$slugged" ]; then' '    elif false; then'
      ;;
    other-project-control)
      script="$(script_copy "list-project-$1")"
      plant "$(dirname "$script")/operator-token-minters/step-admin-tag.sh" 'gcloud secrets list --project="$prefix_project"' 'gcloud secrets list --project="$PROJECT"'
      ;;
  esac
  case "$1" in
    present)
      run
      want_status 1 "ENVOY_OPERATOR at human tier with --admin"
      want_line "FINDING secret:ENVOY_OPERATOR: admin is \"true\" and tier is \"human\": each release waits on one person's approval and no second person's, so whoever may ask for it holds the operator identity standing (INFRA-840's R16), an open route until R16's grant door exists; $not_read" \
        "ENVOY_OPERATOR with both annotations"
      ! has_prefix "PASS admin tag of ENVOY_OPERATOR: " || fail "ENVOY_OPERATOR with both annotations: the step passed"
      ;;
    no-admin)
      edit "$world/secrets/ENVOY_OPERATOR.json" '.admin = ""'
      run
      want_status 1 "ENVOY_OPERATOR without the admin annotation"
      want_line "FINDING secret:ENVOY_OPERATOR: admin is \"\", not \"true\": without the administrator tag a model judge may decide its release" "no admin annotation"
      ;;
    admin-outside)
      : >"$world/admin-outside-annotations"
      run
      want_status 1 "admin held beside the annotations"
      want_line "FINDING secret:ENVOY_OPERATOR: admin is \"\", not \"true\": without the administrator tag a model judge may decide its release" \
        "admin held beside the annotations"
      ;;
    agent-tier)
      edit "$world/secrets/ENVOY_OPERATOR.json" '.tier = "agent"'
      run
      want_status 1 "ENVOY_OPERATOR at agent tier"
      want_line "FINDING secret:ENVOY_OPERATOR: tier is \"agent\", not \"human\"" "agent tier"
      ;;
    missing)
      run
      want_status 0 "no ENVOY_OPERATOR, the prefix holding the scratch secret"
      want_line "$no_route" "no ENVOY_OPERATOR"
      ;;
    mistyped | mistyped-control)
      # The real secret is there; the prefix misses it by one letter, so describe answers NOT_FOUND
      # for a secret that exists.
      run_script="$script" run --secrets-prefix "projects/$number/secrets/agent-secret-"
      if [ "$1" = mistyped ]; then
        want_status 2 "a mistyped --secrets-prefix beside the real ENVOY_OPERATOR"
        want_text "UNKNOWN admin tag of ENVOY_OPERATOR: no such secret projects/$number/secrets/agent-secret-envoy-operator, and project $number lists no secret whose id starts agent-secret-: either the broker keeps no secret there or --secrets-prefix names the wrong place" \
          "a mistyped --secrets-prefix"
        ! has_prefix "PASS admin tag of ENVOY_OPERATOR: " || fail "a mistyped --secrets-prefix: the step passed"
      else
        want_text "PASS admin tag of ENVOY_OPERATOR: no such secret projects/$number/secrets/agent-secret-envoy-operator" "the copy without the list check"
      fi
      ;;
    shorter | shorter-control)
      # The real secret is there under the broker's agent-secrets-; the prefix agent- is shorter, so
      # describe answers NOT_FOUND for agent-envoy-operator while the list holds secrets under it.
      run_script="$script" run --secrets-prefix "projects/$number/secrets/agent-"
      if [ "$1" = shorter ]; then
        want_status 2 "a shorter --secrets-prefix beside the real ENVOY_OPERATOR"
        want_line "UNKNOWN admin tag of ENVOY_OPERATOR: no such secret projects/$number/secrets/agent-envoy-operator, but project $number lists agent-secrets-envoy-operator, whose id ends with envoy-operator, the slug of ENVOY_OPERATOR: --secrets-prefix may be shorter than the broker's own prefix, or another, so the absence is not read as no release route" \
          "a shorter --secrets-prefix"
        ! has_prefix "PASS admin tag of ENVOY_OPERATOR: " || fail "a shorter --secrets-prefix: the step passed"
      else
        want_text "PASS admin tag of ENVOY_OPERATOR: no such secret projects/$number/secrets/agent-envoy-operator, project $number lists 2 secret(s) whose id starts agent-" \
          "the copy counting the prefix's secrets alone"
      fi
      ;;
    empty)
      rm "$world/secrets/ENVOY_OPERATOR_CONTROL.json"
      echo other-program-key >"$world/other-secrets"
      run
      want_status 2 "a prefix whose project lists no secret under it"
      want_text "UNKNOWN admin tag of ENVOY_OPERATOR: no such secret $secret_id, and project $number lists no secret whose id starts agent-secrets-" \
        "a prefix whose project lists no secret under it"
      ;;
    other-project | other-project-control)
      run_script="$script" run --secrets-prefix "projects/999999999999/secrets/agent-secrets-"
      if [ "$1" = other-project ]; then
        want_status 2 "a prefix naming another project"
        want_text "UNKNOWN admin tag of ENVOY_OPERATOR: no such secret projects/999999999999/secrets/agent-secrets-envoy-operator, and project 999999999999 lists no secret whose id starts agent-secrets-" \
          "a prefix naming another project"
      else
        want_text "PASS admin tag of ENVOY_OPERATOR: no such secret projects/999999999999/secrets/agent-secrets-envoy-operator" "the copy listing --project"
      fi
      ;;
    list-refused)
      : >"$world/refuse-secret-list"
      run
      want_status 2 "a refused list of the prefix's secrets"
      want_text "UNKNOWN admin tag of ENVOY_OPERATOR: no such secret $secret_id, and gcloud secrets list --project=$number was refused (it needs secretmanager.secrets.list on the project)" \
        "a refused list of the prefix's secrets"
      ;;
    control-secret)
      run --secret ENVOY_OPERATOR_CONTROL
      want_status 1 "the scratch secret at human tier without --admin"
      want_line "FINDING secret:ENVOY_OPERATOR_CONTROL: admin is \"\", not \"true\": without the administrator tag a model judge may decide its release" \
        "the scratch secret"
      ;;
    refused)
      : >"$world/refuse-secret-show"
      run
      want_status 2 "a refused describe"
      want_text "UNKNOWN admin tag of ENVOY_OPERATOR: gcloud secrets describe $secret_id was refused (it needs secretmanager.secrets.get on the secret): ERROR: (gcloud.secrets.describe) PERMISSION_DENIED" \
        "a refused describe"
      ;;
    no-prefix)
      mapfile -t args < <(args_without --secrets-prefix)
      run_only "${args[@]}"
      want_status 2 "no --secrets-prefix"
      want_text "UNKNOWN admin tag of ENVOY_OPERATOR: no --secrets-prefix" "no --secrets-prefix"
      ;;
  esac
}
if row l; then
  each admin_tag_row present no-admin admin-outside agent-tier missing mistyped mistyped-control shorter shorter-control empty \
    other-project other-project-control list-refused control-secret refused no-prefix
  passed "(l) the admin tag is read from the secret's annotations: ENVOY_OPERATOR at human tier with --admin, a missing admin annotation, admin outside them, agent tier and the scratch secret each exit 1; no secret passes only where the prefix's project lists the broker's secrets and none of the secret's slug under another prefix, and a mistyped prefix, a shorter prefix beside the real secret, an empty project, another project and a refused list read UNKNOWN, which copies without that witness miss; a refused describe and no --secrets-prefix read UNKNOWN"
fi

if row m; then
  base_world
  iam "$project_res" roles/container.admin "serviceAccount:$ci_gsa"
  : >"$world/refuse-secret-show"
  before="$(date -u +%s)"
  run --report "$temporary_dir/report.json"
  want_status 1 "a run with a finding and an unknown step"
  report="$temporary_dir/report.json"
  [ -s "$report" ] || fail "--report wrote nothing"
  run_at="$(jq -r '.run_at' "$report")"
  [[ "$run_at" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] || fail "the report's run_at is '$run_at', not an RFC 3339 UTC time"
  at="$(date -u -d "$run_at" +%s)"
  [ "$at" -ge "$((before - 1))" ] && [ "$at" -le "$(date -u +%s)" ] || fail "the report's run_at $run_at is not the run's"
  jq -e --arg p "serviceAccount:$ci_gsa" 'any(.findings[]; .principal == $p and (.right | startswith("container.serviceAccounts.createToken")))' "$report" >/dev/null ||
    fail "the report's findings do not name serviceAccount:$ci_gsa: $(jq -c .findings "$report")"
  jq -e 'any(.unknown[]?; .step == "admin tag of ENVOY_OPERATOR" and (.reason | contains("PERMISSION_DENIED")))' "$report" >/dev/null ||
    fail "the report's unknown does not list the step 'admin tag of ENVOY_OPERATOR': $(jq -c '.unknown // "absent"' "$report")"
  jq -e --argjson ra "$(renders_allowances)" 'keys == ["allowances", "credited", "findings", "residuals", "run_at", "steps", "unknown"] and .allowances == $ra and .credited == []
    and .residuals == [] and all(.findings[]; keys == ["granted_at", "permissions", "principal", "resource", "right", "role"])
    and all(.unknown[]; keys == ["reason", "step"]) and (.steps | length) == 11 and all(.steps[]; keys == ["state", "step"])' "$report" >/dev/null ||
    fail "the report holds other fields than run_at, findings (principal, right, role, resource, permissions, granted_at), an empty credited and residuals, unknown, the renders' allowances and the 11 steps alone: $(jq -c . "$report")"
  passed "(m) --report writes run_at, findings, credited, residuals, unknown, allowances and steps, with the stubbed UNKNOWN step under unknown"
fi

# --- (v) The report's parts of each finding, for a reader matching principal and role. ---
if row v; then
  base_world
  iam "$project_res" roles/container.admin "serviceAccount:$ci_gsa"
  subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods exec envoy-operator ""
  run --report "$temporary_dir/report.json"
  want_status 1 "an IAM and an RBAC finding"
  report="$temporary_dir/report.json"
  missing="$(jq -r '.findings[] as $f
    | ((["principal", "right", "role", "resource", "granted_at"][] as $k
        | select(($f[$k] | type) != "string") | "\($f.principal) has no \($k)"),
       (select(($f.permissions | type) != "array") | "\($f.principal) has no permissions list"))' "$report" | paste -sd ';' | sed 's/;/; /g')"
  [ -z "$missing" ] || fail "the report's findings lack fields: $missing"
  jq -e --arg p "serviceAccount:$ci_gsa" --arg res "$project_res" 'any(.findings[]; .principal == $p and .role == "roles/container.admin"
      and .resource == $res and .granted_at == $res and (.permissions | index("container.serviceAccounts.createToken") != null))' "$report" >/dev/null ||
    fail "the IAM finding's parts are not principal, roles/container.admin, $project_res and its permissions: $(jq -c --arg p "serviceAccount:$ci_gsa" '[.findings[] | select(.principal == $p)]' "$report")"
  jq -e 'any(.findings[]; .principal == "system:serviceaccount:legion:worker" and .role == "create pods/exec in envoy-operator"
      and .resource == "cluster:example-project/us-central1/operator-cluster" and .permissions == ["create pods/exec in envoy-operator"]
      and (.granted_at | startswith("RBAC: allowed by")))' "$report" >/dev/null ||
    fail "the RBAC finding's parts are not its label, cluster:example-project/us-central1/operator-cluster and the API server's reason: $(jq -c '[.findings[] | select(.principal == "system:serviceaccount:legion:worker")]' "$report")"
  passed "(v) the report's findings carry role, resource, permissions and granted_at, on an IAM finding and on an RBAC finding"
fi

if row z; then
  fence_world
  iam "$project_res" roles/container.admin "serviceAccount:$ci_gsa"
  grade_member
  cluster_admin grade-cluster "$(user_subject "$grade_ci")"
  : >"$world/refuse-secret-show"
  fence_run --guarded "$route_pair" --report "$temporary_dir/fixture-run.json"
  want_status 1 "the fixture's world"
  # run_at is the one field a run's clock sets; the fixture fixes it at the epoch, so no reader
  # takes it for a time something happened.
  jq '.run_at = "1970-01-01T00:00:00Z"' "$temporary_dir/fixture-run.json" >"$temporary_dir/fixture-fresh.json"
  jq -e 'any(.findings[]; .role | startswith("roles/")) and any(.findings[]; (.principal | startswith("serviceAccount:grade-ci@")) and (.granted_at | startswith("RBAC: ")))
      and any(.credited[]; .policy == "broker-pod-connect") and any(.residuals[]; .tracked_by == "INFRA-4604")
      and (.unknown | length) > 0' "$temporary_dir/fixture-fresh.json" >/dev/null ||
    fail "the fixture's world gave no IAM finding, no RBAC finding of grade-ci, no credit, no residual or no UNKNOWN: $(jq -c . "$temporary_dir/fixture-fresh.json")"
  # An RBAC finding's permissions are its one label, whole, though a guarded label holds a comma.
  split="$(jq -r '.findings[] | select(.granted_at | startswith("RBAC: ")) | select(.permissions != [.role]) | "\(.role): \(.permissions)"' "$temporary_dir/fixture-fresh.json")"
  [ -z "$split" ] || fail "an RBAC finding's permissions are not its label, whole: $split"
  # Every cluster the report names, a declared finding's and a credit's among them, is named in full.
  [ -z "$(full_labels "$temporary_dir/fixture-fresh.json")" ] ||
    fail "the fixture's report names a cluster other than cluster:<project>/<location>/<name>: $(full_labels "$temporary_dir/fixture-fresh.json")"
  if [ "${OPERATOR_MINTERS_WRITE_FIXTURE:-}" = 1 ]; then
    mkdir -p "$(dirname "$fixture")"
    cp "$temporary_dir/fixture-fresh.json" "$fixture"
    echo "wrote $fixture"
  fi
  [ -f "$fixture" ] || fail "no fixture at $fixture: run with OPERATOR_MINTERS_WRITE_FIXTURE=1 to write it"
  cmp -s "$fixture" "$temporary_dir/fixture-fresh.json" ||
    fail "the fixture $fixture differs from a fresh run (OPERATOR_MINTERS_WRITE_FIXTURE=1 rewrites it): $(diff "$fixture" "$temporary_dir/fixture-fresh.json" | sed -n '1,20p' || true)"
  passed "(z) the committed report fixture equals a fresh --report of its world"
fi

# --- (al) A report is this run's or none. A copy whose webhook-backends.jq prints nothing stops the
# run mid-way (with_rights refuses the empty rights, as row (cx) shows); the old report is replaced
# by the run's own, which holds its UNKNOWN run. ---
if row al; then
  base_world
  report="$temporary_dir/old-report.json"
  echo '{"run_at": "2000-01-01T00:00:00Z", "findings": [], "unknown": []}' >"$report"
  script="$(script_copy al)"
  echo 'empty' >"$(dirname "$script")/operator-token-minters/webhook-backends.jq"
  run_script="$script" run --report "$report"
  want_status 2 "a run that stops mid-way"
  want_text "UNKNOWN run: the run stopped before its end" "a run that stops mid-way"
  [ -s "$report" ] || fail "a run that stops mid-way left no report"
  jq -e '.run_at != "2000-01-01T00:00:00Z" and any(.unknown[]; .step == "run")' "$report" >/dev/null ||
    fail "a run that stops mid-way left this report, not its own UNKNOWN one: $(jq -c . "$report")"
  passed "(al) a run that stops mid-way leaves its own UNKNOWN report, not the old one"

  echo '{"run_at": "2000-01-01T00:00:00Z", "findings": [], "unknown": []}' >"$report"
  run --report "$report" --no-such-flag
  want_status 2 "a usage error"
  [ ! -e "$report" ] || fail "a usage error left the old report: $(cat "$report")"
  passed "(al) a usage error leaves no report"
fi
