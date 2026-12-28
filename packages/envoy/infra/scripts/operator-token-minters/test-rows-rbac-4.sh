# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

readonly csr_clause="cluster-wide, so it can have the cluster sign it a client certificate for a user, group or node it names"
writer_facts() {
  local rbac=rbac.authorization.k8s.io certs=certificates.k8s.io requests=certificatesigningrequests user
  local approval="certificates.k8s.io|certificatesigningrequests|approval||" client=kubernetes.io/kube-apiserver-client
  case "$1" in
    ghost)
      subject_grant operator-cluster "$(sa_subject ci ghost)" create "" pods "" envoy-operator ""
      wants "FINDING system:serviceaccount:ci:ghost: create pods in envoy-operator"
      ;;
    update)
      holds operator-cluster legion "update|$rbac|rolebindings||envoy-operator|" "bind|$rbac|clusterroles||envoy-operator|planted-0"
      finds "update rolebindings.$rbac in envoy-operator" "bind clusterroles.$rbac planted-0 in envoy-operator"
      ;;
    patch-named)
      holds operator-cluster legion "patch|$rbac|rolebindings||envoy-operator|planted-0" "bind|$rbac|clusterroles||envoy-operator|planted-0"
      finds "patch rolebindings.$rbac planted-0 in envoy-operator" "bind clusterroles.$rbac planted-0 in envoy-operator"
      ;;
    update-named)
      holds operator-cluster legion "update|$rbac|rolebindings||envoy-operator|planted-0"
      finds "update rolebindings.$rbac planted-0 in envoy-operator"
      ;;
    escalate-named)
      holds operator-cluster legion "escalate|$rbac|clusterroles|||planted-0"
      finds "escalate clusterroles.$rbac planted-0 cluster-wide"
      ;;
    wildcard-other)
      holds other-cluster ci "update|$approval" "approve|$certs|signers|||kubernetes.io/*"
      finds "update $requests/approval and approve signers kubernetes.io/* $csr_clause"
      ;;
    nodeclient | selfnodeclient)
      holds edge-cluster apps "create|$certs|$requests|$1||"
      finds "create $requests/$1.$certs cluster-wide, which kube-controller-manager approves by itself"
      ;;
    rv9)
      subject_grant operator-cluster "$(user_subject ops@example.com)" create "" serviceaccounts token envoy-operator envoy-operator
      holds operator-cluster legion "create|$certs|$requests|||" "update|$approval" "approve|$certs|signers|||$client"
      finds "create $requests, update $requests/approval and approve signers $client $csr_clause"
      ;;
    wildcard)
      holds operator-cluster legion "update|$approval" "approve|$certs|signers|||kubernetes.io/*"
      finds "update $requests/approval and approve signers kubernetes.io/* $csr_clause"
      ;;
    rv13)
      holds operator-cluster legion "create|$certs|$requests|||" "patch|$approval" "approve|$certs|signers|||$client"
      finds "create $requests, patch $requests/approval and approve signers $client $csr_clause"
      ;;
    rv12)
      holds operator-cluster legion "update|$approval" "approve|$certs|signers|||$client-kubelet"
      finds "update $requests/approval and approve signers $client-kubelet $csr_clause"
      ;;
    legacy)
      holds operator-cluster legion "update|$approval" "approve|$certs|signers|||kubernetes.io/legacy-unknown"
      finds "update $requests/approval and approve signers kubernetes.io/legacy-unknown $csr_clause"
      ;;
    any-signer)
      holds operator-cluster legion "update|$approval" "approve|$certs|signers|||"
      finds "update $requests/approval and approve signers of any name $csr_clause"
      ;;
    owner | admin)
      user="$1@example.com"
      holds operator-cluster legion "impersonate||users|||$user"
      finds "impersonate users $user cluster-wide"
      ;;
  esac
}
if row bb bd bj bo; then
  shared 1 "a write to a binding, a certificate chain or an impersonation" writer_facts ghost update patch-named \
    update-named escalate-named wildcard-other nodeclient selfnodeclient rv9 wildcard rv13 rv12 legacy any-signer owner admin
  passed "(bb) a ServiceAccount a binding names, which does not exist yet, is reviewed and exits 1"
  passed "(bd) update of rolebindings, patch or update of the operator's RoleBinding by name, and bind or escalate of its ClusterRole by name each exit 1 naming the rights"
  passed "(bj) who may write a certificate signing request's approval (update or patch) and approve a client, kubelet, legacy or any signer, on the operator's cluster or another, and who may create a node client request on a non-GKE member, exits 1 naming the chain"
  passed "(bo) a ServiceAccount that may impersonate, by name, a user holding the GKE IAM permissions exits 1 naming the user"
fi

if row bd; then
  base_world
  add_cluster other-cluster us-east1
  add_sa other-cluster ci runner
  subject_grant other-cluster "$(sa_subject ci runner)" patch rbac.authorization.k8s.io clusterrolebindings "" "" cluster-admin
  subject_grant other-cluster "$(sa_subject ci runner)" bind rbac.authorization.k8s.io clusterroles "" "" cluster-admin
  run
  want_status 1 "a write to cluster-admin's binding on another cluster"
  for right in "patch clusterrolebindings" "bind clusterroles"; do
    want_line "FINDING system:serviceaccount:ci:runner: $right.rbac.authorization.k8s.io cluster-admin cluster-wide on cluster $project/us-east1/other-cluster" \
      "a write to cluster-admin's binding on another cluster"
  done
  passed "(bd) patch of cluster-admin's binding with bind of its role by name on another cluster exits 1 naming the rights"
fi

if row bi; then
  base_world
  edge_member
  cluster_admin edge-cluster "$(user_subject ci-bot@corp.example)"
  run
  want_status 2 "ci-bot@corp.example bound to cluster-admin on a non-GKE member"
  want_text "UNKNOWN live: Workload Identity on fleet member edge: it takes its users from its own authenticator, not Google, so the User subjects bound here that look like emails (ci-bot@corp.example) are not known to be people" \
    "ci-bot@corp.example bound to cluster-admin on a non-GKE member"
  passed "(bi) an email-shaped User bound on a fleet member that is no GKE cluster reads UNKNOWN"
fi

csr_alone_row() {
  local subject
  base_world
  subject="$(sa_subject legion worker)"
  case "$1" in
    create-patch-named)
      subject_grant operator-cluster "$subject" create certificates.k8s.io certificatesigningrequests "" "" my-csr
      subject_grant operator-cluster "$subject" patch certificates.k8s.io certificatesigningrequests "" "" my-csr
      run
      want_status 0 "create and patch of the certificate signing request my-csr by name, alone"
      ;;
    create-only)
      subject_grant operator-cluster "$subject" create certificates.k8s.io certificatesigningrequests "" "" ""
      run
      want_status 0 "create certificatesigningrequests alone"
      ;;
  esac
}
if row bj; then
  each csr_alone_row create-only create-patch-named
  passed "(bj) create of a certificate signing request alone, or create and patch of one request by name (pn6), exits 0"
fi
