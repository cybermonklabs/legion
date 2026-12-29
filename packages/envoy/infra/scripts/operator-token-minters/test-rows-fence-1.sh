# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # the world, its names, its helpers and the output and status a run sets are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

if row fa; then
  jq -e '.namespace == "dispatch" and .account == "envoy-broker" and .prefix == "envoy-broker-"
    and [.objects[] | "\(.kind) \(.name)"] == [("broker-pod-connect", "broker-pod-update", "broker-pod-create", "broker-workload-create", "broker-workload-update")
      | "ValidatingAdmissionPolicy \(.)", "ValidatingAdmissionPolicyBinding \(.)"]
    and [.objects[] | select(.digest) | .name] == ["broker-workload-create", "broker-workload-update"]
    and all(.objects[] | select(.digest); (.digest | test("^sha256:[0-9a-f]{64}$")) and .spec == null)
    and all(.objects[] | select(.digest | not); .spec != null)
    and .residual.tracked_by == "INFRA-4604" and (.residual.text | test("INFRA-4604"))' "$fence_contract" >/dev/null ||
    fail "broker-fence.json does not hold the broker's fence in dispatch, each object by its spec but the workload policies by a sha256, and its residual"
  jq -e -n -L "$(dirname "$check")/operator-token-minters" --slurpfile c "$fence_contract" 'include "rec"; include "broker-fence";
    $c[0] as $c | all($c.objects[] | select(.spec != null); . as $o | ($o.spec | fence_shape($o.kind; $c.namespace; $o.name)) == "")' >/dev/null ||
    fail "a spec broker-fence.json holds is not in the fence's shape"
  fence_world
  report="$temporary_dir/fence-report.json"
  fence_run --report "$report"
  want_status 0 "the fence as reviewed"
  want_fence_credits "the fence as reviewed"
  [ "$(count_prefix "FINDING ")" -eq 0 ] || fail "the fence as reviewed: a FINDING line"
  want_text "PASS code: RBAC: the renders give the rights" "the fence as reviewed"
  want_text ", beside 2 grants whose use on the broker's pods its pod fence refuses, declared and live alike" "the fence as reviewed"
  want_text "PASS live: RBAC on operator-cluster: " "the fence as reviewed"
  want_text "PASS live: minters of $comment_delivery, whose credited grant reaches the broker's pod fence's residual: " "the fence as reviewed"
  jq -e --arg cd "serviceAccount:$comment_delivery" --arg residual "$fence_residual" '.findings == [] and (.credited | length) == 6
      and all(.credited[]; . as $c | keys == ["declared", "granted_at", "live", "policy", "principal", "resource", "right"]
              and ($c.declared | test("^sha256:[0-9a-f]{64}$")) and ($c.live | startswith($c.declared + "; "))
              and ($c.live | endswith("; ValidatingAdmissionPolicy \($c.policy) generation 3 resourceVersion 7001; ValidatingAdmissionPolicyBinding \($c.policy) generation 1 resourceVersion 7001")))
      and any(.credited[]; .principal == $cd and .right == "get pods/exec in dispatch" and .policy == "broker-pod-connect"
              and .resource == "cluster:operator-cluster" and (.granted_at | startswith("RBAC: allowed by ")))
      and any(.credited[]; .principal == $cd and .granted_at == "RoleBinding dispatch/comment-delivery")
      and ([.residuals[] | {principal, right, resource, granted_at}] == [.credited[] | {principal, right, resource, granted_at}])
      and all(.residuals[]; keys == ["granted_at", "principal", "residual", "resource", "right", "tracked_by"]
              and .residual == $residual and .tracked_by == "INFRA-4604")' "$report" >/dev/null ||
    fail "the fence as reviewed: --report's credited and residuals are not the six credits and their residuals: $(jq -c '{credited, residuals}' "$report")"
  passed "(fa) the fence as reviewed, declared and live, credits comment-delivery's exec, dispatch-measure's exec and legion/worker's port forward on the broker's pods, allows their use on dispatch's other pods as INFRA-4604's residual, and reports each with its evidence"
fi

fence_facts() {
  local policies="validatingadmissionpolicies.admissionregistration.k8s.io" removes="which removes the broker's pod fence"
  case "$1" in
    patch-binding)
      subject_grant operator-cluster "$(sa_subject legion worker)" patch admissionregistration.k8s.io validatingadmissionpolicybindings "" "" ""
      wants "FINDING system:serviceaccount:legion:worker: patch validatingadmissionpolicybindings.admissionregistration.k8s.io cluster-wide"
      ;;
    delete-policy)
      subject_grant operator-cluster "$(sa_subject legion dispatch-measure)" delete admissionregistration.k8s.io validatingadmissionpolicies "" "" ""
      wants "FINDING system:serviceaccount:legion:dispatch-measure: delete $policies cluster-wide, $removes"
      ;;
    delete-named)
      add_sa operator-cluster legion delete-named
      subject_grant operator-cluster "$(sa_subject legion delete-named)" delete admissionregistration.k8s.io validatingadmissionpolicies "" "" broker-pod-connect
      wants "FINDING system:serviceaccount:legion:delete-named: delete $policies broker-pod-connect cluster-wide, $removes"
      ;;
    patch-pods) pod_change patch dispatch-measure ;;
    update-pods) pod_change update worker ;;
    patch-ephemeral) pod_change patch worker ephemeralcontainers ;;
    update-ephemeral) pod_change update dispatch-measure ephemeralcontainers ;;
    delivery-mints)
      iam "$broker_res" roles/iam.serviceAccountTokenCreator "serviceAccount:$comment_delivery"
      wants_with "FINDING serviceAccount:$comment_delivery: iam.serviceAccounts.getAccessToken," " on $broker_res through roles/iam.serviceAccountTokenCreator, granted at $broker_res"
      owns "FINDING serviceAccount:$comment_delivery: "
      ;;
    measure-patches)
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" serviceaccounts token legion dispatch-measure
      subject_grant operator-cluster "$(sa_subject legion dispatch-measure)" patch admissionregistration.k8s.io validatingadmissionpolicies "" "" ""
      wants "FINDING system:serviceaccount:legion:dispatch-measure: patch $policies cluster-wide"
      wants "FINDING system:serviceaccount:legion:worker: $become_measure patch $policies cluster-wide"
      ;;
    member-account)
      add_sa operator-cluster agent-sessions runner-w
      subject_grant operator-cluster "$(user_subject "fg@$project.iam.gserviceaccount.com")" patch admissionregistration.k8s.io validatingadmissionpolicies "" "" ""
      iam "$(gsa_res fg)" roles/iam.workloadIdentityUser "$runner_w_member"
      subject_grant operator-cluster "$(user_subject "g2@$project.iam.gserviceaccount.com")" create "" serviceaccounts token agent-sessions runner-w
      subject_grant operator-cluster "$(user_subject "g2@$project.iam.gserviceaccount.com")" create "" pods exec dispatch ""
      iam "$(gsa_res g2)" roles/iam.serviceAccountTokenCreator "serviceAccount:minter4@$project.iam.gserviceaccount.com"
      wants "FINDING serviceAccount:fg@$project.iam.gserviceaccount.com: patch $policies cluster-wide"
      wants_start "FINDING $runner_w_member: iam.serviceAccounts.getAccessToken"
      wants_start "FINDING serviceAccount:g2@$project.iam.gserviceaccount.com: create serviceaccounts/token runner-w in agent-sessions, so it can become system:serviceaccount:agent-sessions:runner-w, which can act as fg@$project.iam.gserviceaccount.com through Workload Identity"
      wants_start "FINDING serviceAccount:minter4@$project.iam.gserviceaccount.com: iam.serviceAccounts.getAccessToken"
      ;;
  esac
}
become_measure="create serviceaccounts/token dispatch-measure in legion, so it can become system:serviceaccount:legion:dispatch-measure, which can"
runner_w_member="serviceAccount:$project.svc.id.goog[agent-sessions/runner-w]"
gsa_res() { echo "//iam.googleapis.com/projects/$project/serviceAccounts/$1@$project.iam.gserviceaccount.com"; }
if row fc fk ff fh; then
  fence_shared 1 "a right that the fence does not credit" fence_facts patch-binding delete-policy delete-named \
    patch-pods update-pods patch-ephemeral update-ephemeral delivery-mints
  want_uncredited
  passed "(fc) a principal that can patch the fence's binding or delete its policy, outright or by name, stays a finding beside the credits"
  passed "(fk) patch or update of pods in dispatch, by which a label-only patch puts another pod behind the broker's Services, stays a finding beside the fence's credits"
  passed "(ff) a holder of roles/iam.serviceAccountTokenCreator on the broker's account stays a finding beside the fence's credits"
  passed "(fh) patch or update of pods/ephemeralcontainers in dispatch stays a finding beside the fence's credits"
fi

residual_facts() {
  case "$1" in
    credited)
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" serviceaccounts token legion dispatch-measure
      wants "$(allowance_line system:serviceaccount:legion:worker "$become_measure create pods/exec in dispatch")"
      ;;
    token)
      add_sa operator-cluster agent-sessions runner-x
      subject_grant operator-cluster "$(sa_subject agent-sessions runner-x)" create "" serviceaccounts token legion dispatch-measure
      wants "$(allowance_line system:serviceaccount:agent-sessions:runner-x "create serviceaccounts/token dispatch-measure in legion, so it can become system:serviceaccount:legion:dispatch-measure, which can create pods/exec in dispatch")"
      ;;
    minter)
      iam "$comment_delivery_res" roles/iam.serviceAccountTokenCreator "serviceAccount:minter@$project.iam.gserviceaccount.com"
      wants_with "ALLOWANCE serviceAccount:minter@$project.iam.gserviceaccount.com: iam.serviceAccounts.getAccessToken" \
        ", so it can act as serviceAccount:$comment_delivery, which can create pods/exec in dispatch, $fence_residual"
      ;;
    two-bindings)
      add_sa operator-cluster agent-sessions runner-u
      for _ in 1 2; do subject_grant operator-cluster "$(sa_subject agent-sessions runner-u)" create "" pods exec dispatch envoy-broker-0; done
      wants "$(credit_line system:serviceaccount:agent-sessions:runner-u "create pods/exec envoy-broker-0 in dispatch" broker-pod-connect)"
      wants "$(allowance_line system:serviceaccount:agent-sessions:runner-u "create pods/exec envoy-broker-0 in dispatch")"
      ;;
    member)
      add_sa operator-cluster agent-sessions runner-w
      add_sa operator-cluster agent-sessions runner-v
      iam "$comment_delivery_res" roles/iam.workloadIdentityUser "$runner_w_member"
      subject_grant operator-cluster "$(sa_subject agent-sessions runner-v)" create "" serviceaccounts token agent-sessions runner-w
      wants_start "ALLOWANCE $runner_w_member: "
      wants "$(allowance_line system:serviceaccount:agent-sessions:runner-v "create serviceaccounts/token runner-w in agent-sessions, so it can become system:serviceaccount:agent-sessions:runner-w, which can act as $comment_delivery (which can create pods/exec in dispatch) through Workload Identity")"
      ;;
  esac
}
if row fd fj; then
  fence_shared 0 "the residual reached from a principal of its own" residual_facts credited token minter two-bindings member
  [ "$(count_prefix 'CREDIT system:serviceaccount:agent-sessions:runner-u: ')" -eq 1 ] || fail "a credited right that two bindings give: not one CREDIT line"
  passed "(fd) who can become dispatch-measure is an ALLOWANCE naming the chain and the residual while dispatch-measure holds its credited exec alone"
  passed "(fj) an agent that can mint dispatch-measure's token, a Google account that can mint comment-delivery's, and an agent that can become comment-delivery's Workload Identity member each print an ALLOWANCE naming the chain and the residual"
  passed "(fj) a credited right that two bindings give by name prints one CREDIT"
fi

if row fd fl; then
  fence_shared 1 "a chain to an account that can patch the admission policies" fence_facts measure-patches member-account
  ! has_prefix "ALLOWANCE serviceAccount:minter4@" || fail "an account found through a member, holding a credited exec: minter4 is an ALLOWANCE"
  passed "(fd) who can become dispatch-measure is a finding once dispatch-measure can patch the admission policies"
  passed "(fl) a Google account found through a Workload Identity member, which also holds a credited exec, has its minters found, never allowed"
fi

fixed_point_world() {
  fence_world
  edit "$world/clusters/operator-cluster/serviceaccounts.json" '. + [{namespace: "agent-sessions", name: "runner-w"}, {namespace: "agent-sessions", name: "runner-y"},
    {namespace: "agent-sessions", name: "runner-z"}]'
}
if row fn; then
  fixed_point_world
  subject_grant operator-cluster "$(sa_subject agent-sessions runner-z)" patch admissionregistration.k8s.io validatingadmissionpolicies "" "" ""
  subject_grant operator-cluster "$(sa_subject legion dispatch-measure)" create "" serviceaccounts token agent-sessions runner-z
  subject_grant operator-cluster "$(sa_subject agent-sessions runner-y)" create "" serviceaccounts token legion dispatch-measure
  fence_run
  want_status 1 "a target found partway through a round"
  want_line "FINDING system:serviceaccount:agent-sessions:runner-y: $become_measure create serviceaccounts/token runner-z in agent-sessions, so it can become system:serviceaccount:agent-sessions:runner-z, which can patch validatingadmissionpolicies.admissionregistration.k8s.io cluster-wide" \
    "a target found partway through a round"
  ! has_line "FINDING system:serviceaccount:agent-sessions:runner-y: $become_measure create pods/exec in dispatch" ||
    fail "a target found partway through a round: a FINDING names the chain to the residual alone"
  passed "(fn) a chain to an account found partway through a round is a finding by the found right, never by the residual's"
fi
runner_w_uid_member="$(uid_member "$runner_uid")"
fixed_point_uid_run() {
  local what="runner-w's name member on comment-delivery's account"
  fixed_point_world
  if [ "$1" = name ]; then
    iam "$comment_delivery_res" roles/iam.workloadIdentityUser "$runner_w_member"
  else
    what="runner-w's member by UID on comment-delivery's account"
    sa_uid operator-cluster agent-sessions runner-w "$runner_uid"
    iam "$comment_delivery_res" roles/iam.workloadIdentityUser "$runner_w_uid_member"
  fi
  subject_grant operator-cluster "$(user_subject "g3@$project.iam.gserviceaccount.com")" create "" serviceaccounts token agent-sessions runner-w
  iam "$(gsa_res g3)" roles/iam.serviceAccountTokenCreator "serviceAccount:minter5@$project.iam.gserviceaccount.com"
  fence_run
  want_status 0 "$what"
  want_lines "$what" "FINDING UNKNOWN"
  want_line "$(allowance_line "serviceAccount:g3@$project.iam.gserviceaccount.com" "create serviceaccounts/token runner-w in agent-sessions, so it can become system:serviceaccount:agent-sessions:runner-w, which can act as $comment_delivery (which can create pods/exec in dispatch) through Workload Identity")" \
    "$what"
  want_text "ALLOWANCE serviceAccount:minter5@$project.iam.gserviceaccount.com: iam.serviceAccounts.getAccessToken" "$what"
}
if row fm vb; then
  fixed_point_uid_run name
  want_text ", so it can act as serviceAccount:g3@$project.iam.gserviceaccount.com, which can create serviceaccounts/token runner-w in agent-sessions" \
    "runner-w's name member on comment-delivery's account"
  want_text "PASS live: minters of g3@$project.iam.gserviceaccount.com, whose credited grant reaches the broker's pod fence's residual: " \
    "runner-w's name member on comment-delivery's account"
  passed "(fm) a chain Google, Kubernetes, then Google to the residual names its last minter by an ALLOWANCE"
  vb_twins=()
  while IFS= read -r vb_line; do
    vb_twins+=("${vb_line//"$runner_w_member"/"$runner_w_uid_member"}")
  done < <(grep -E '^(FINDING|UNKNOWN|ALLOWANCE) ' <<<"$output" || true)
  fixed_point_uid_run uid
  want_lines "runner-w's member by UID on comment-delivery's account" "FINDING UNKNOWN ALLOWANCE" "${vb_twins[@]}"
  passed "(vb) (fm)'s chain with runner-w named by its UID on comment-delivery's account names the same ALLOWANCEs as through its name member, g3@'s and minter5@'s among them"
fi
