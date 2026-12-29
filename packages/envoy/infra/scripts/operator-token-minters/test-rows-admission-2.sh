# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

webhook_facts() {
  local service='{"service": {"namespace": "hooks", "name": "hook"}}' backs="backing the webhook MutatingWebhookConfiguration" rules
  local dir="$world/clusters/operator-cluster" step="UNKNOWN live: RBAC on operator-cluster:"
  local hook="the webhook MutatingWebhookConfiguration $1/pods.example.com"
  case "$1" in
    deployments | jobs | cronjobs | replicationcontrollers | exec | attach | ephemeralcontainers | configmaps)
      local -A rights=(
        [deployments]="patch|apps|deployments||hooks|=patch deployments.apps"
        [jobs]="create|batch|jobs||hooks|=create jobs.batch"
        [cronjobs]="create|batch|cronjobs||hooks|=create cronjobs.batch"
        [replicationcontrollers]="create||replicationcontrollers||hooks|=create replicationcontrollers"
        [exec]="create||pods|exec|hooks|=create pods/exec"
        [attach]="create||pods|attach|hooks|=create pods/attach"
        [ephemeralcontainers]="patch||pods|ephemeralcontainers|hooks|=patch pods/ephemeralcontainers"
        [configmaps]="update||configmaps||hooks|=update configmaps"
      )
      hook_config "" "$service" >"$dir/webhooks.json"
      holds operator-cluster apps "${rights[$1]%%=*}"
      finds "${rights[$1]#*=} in hooks, $backs hook-config/pods.example.com"
      ;;
    other-cluster)
      holds other-cluster ci "update||services||other-hooks|"
      item_hook other-cluster "" '{"service": {"namespace": "other-hooks", "name": "other-hook"}}'
      finds "update services in other-hooks, $backs other-cluster/pods.example.com"
      ;;
    excluded)
      item_hook operator-cluster exclude '{"service": {"namespace": "excluded", "name": "hook"}}'
      holds operator-cluster apps "patch|apps|deployments||excluded|"
      prints_nothing
      ;;
    cluster-rule | star-rule | crd-rule | namespaced-rule | star-namespaced)
      case "$1" in
        cluster-rule) rules='[{operations: ["CREATE", "UPDATE"], apiGroups: ["rbac.authorization.k8s.io"], apiVersions: ["v1"], resources: ["clusterrolebindings"]}]' ;;
        star-rule) rules='[{operations: ["*"], apiGroups: ["*"], apiVersions: ["*"], resources: ["*"]}]' ;;
        crd-rule)
          rules='[{operations: ["CREATE"], apiGroups: ["", "example.io"], apiVersions: ["*"], resources: ["secrets"]}]'
          echo secrets.example.io >"$dir/cluster-resources"
          ;;
        namespaced-rule) rules='[{operations: ["CREATE"], apiGroups: [""], apiVersions: ["v1"], resources: ["pods"]}]' ;;
        star-namespaced) rules='[{operations: ["*"], apiGroups: ["*"], apiVersions: ["*"], resources: ["*"], scope: "Namespaced"}]' ;;
      esac
      item_hook operator-cluster legion '{"service": {"namespace": "'"$1"'", "name": "hook"}}' "$(jq -n -c "$rules")"
      holds operator-cluster apps "patch|apps|deployments||$1|"
      if [[ $1 == *namespaced* ]]; then prints_nothing; else finds "patch deployments.apps in $1, $backs $1/pods.example.com"; fi
      ;;
    url | url-other)
      local cluster=operator-cluster
      if [ "$1" = url-other ]; then
        need_cluster other-cluster
        cluster=other-cluster step="UNKNOWN live: Workload Identity on $project/us-east1/other-cluster:"
      fi
      item_hook "$cluster" "" '{"url": "https://hooks.example.com/mutate"}'
      wants "$step $hook can match a guarded namespace or a cluster-scoped object and calls https://hooks.example.com/mutate, outside the cluster, whose holders this check cannot read"
      ;;
    external-name | no-selector | unreadable)
      item_hook operator-cluster "" '{"service": {"namespace": "hooks", "name": "'"$1"'"}}'
      [ -e "$dir/services.json" ] || echo '{}' >"$dir/services.json"
      case "$1" in
        external-name)
          edit "$dir/services.json" '. + {"hooks/external-name": {spec: {type: "ExternalName", externalName: "hooks.example.com"}}}'
          wants "$step $hook calls the Service hooks/$1, which is of type ExternalName (hooks.example.com), so admission calls leave the cluster, whose holders this check cannot read"
          ;;
        no-selector)
          edit "$dir/services.json" '. + {"hooks/no-selector": {spec: {type: "ClusterIP"}}}'
          wants "$step $hook calls the Service hooks/$1, which has no selector, so its endpoints can point anywhere, inside the cluster or out, whose holders this check cannot read"
          ;;
        unreadable)
          edit "$dir/services.json" '. + {"hooks/unreadable": {spec: {selector: true}}}'
          wants_unread "RBAC on operator-cluster" "$hook calls the Service hooks/$1, whose spec could not be read (jq: error"
          ;;
      esac
      ;;
    refused)
      : >"$dir/refuse-webhooks"
      wants_start "$step the API server refused the list of webhook configurations"
      ;;
    refused-discovery)
      : >"$dir/refuse-cluster-resources"
      wants_unread "RBAC on operator-cluster" "the API server's discovery of cluster-scoped resources could not be read whole, so a webhook rule on a resource it leaves out is judged as that resource's namespaced name alone: "
      ;;
  esac
}
if row ce; then
  shared 1 "a write to a webhook's backend" webhook_facts deployments jobs cronjobs replicationcontrollers exec attach ephemeralcontainers configmaps \
    other-cluster cluster-rule star-rule crd-rule
  passed "(ce) a write to a matching webhook's backend (a Deployment's patch, N2's jobs, cronjobs, replicationcontrollers, pods/exec, pods/attach and pods/ephemeralcontainers, and rv17's configmaps) exits 1 naming the webhook, on the operator's cluster or another, and so does one whose rule can match a cluster-scoped object whatever its selector"
fi

if row ce; then
  shared 0 "a write to the backend of a webhook that matches no guarded object" webhook_facts excluded namespaced-rule star-namespaced
  passed "(ce) a write to the backend of a webhook whose selector excludes the guarded namespaces, or names none of them and has rules on namespaced objects alone, exits 0"
fi

if row ce; then
  shared 2 "a webhook whose backend's holders cannot be read" webhook_facts url external-name no-selector unreadable
  passed "(ce) a URL webhook, an ExternalName or selector-less Service and one whose spec jq cannot read read UNKNOWN"
fi

if row ce; then
  shared 2 "webhook configurations that cannot be read, or name a URL alone" webhook_facts refused refused-discovery url-other
  passed "(ce) a refused list of webhook configurations and a cluster-scoped discovery that cannot be read whole read UNKNOWN, and so does a URL webhook on another cluster, where no webhook calls a Service"
fi
