# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

GUARDED_NS_JSON=""
IFS= read -r -d '' WEBHOOK_BACKENDS_JQ <"$LIB/webhook-backends.jq" || true
WEBHOOK_BACKENDS_JQ="${WEBHOOK_BACKENDS_JQ//include \"custom\";/}"
webhook_url() {
  unknown "$1" "the webhook $2 can match a guarded namespace or a cluster-scoped object and calls $3, outside the cluster, whose holders this check cannot read"
}
webhook_service() {
  local why
  if ! kubectl --kubeconfig "$1" get service -n "$4" "$5" -o json >"$WORK/service.json" 2>"$WORK/service.err"; then
    unknown "$2" "the webhook $3 calls the Service $4/$5, which could not be read (it needs get on services there, container.services.get on GKE): $(first_line "$WORK/service.err")"
    return 0
  fi
  if ! is_object "$WORK/service.json" "$WORK/service.err"; then
    unknown "$2" "the webhook $3 calls the Service $4/$5, whose answer is not one JSON object ($(first_line "$WORK/service.err")), so where it sends admission calls is not read"
    return 0
  fi
  if ! why="$(jq -r 'if .spec.type == "ExternalName" then "is of type ExternalName (\(.spec.externalName // "")), so admission calls leave the cluster"
    elif ((.spec.selector // {}) | length) == 0 then "has no selector, so its endpoints can point anywhere, inside the cluster or out"
    else "" end' "$WORK/service.json" 2>"$WORK/service.err")"; then
    unknown "$2" "the webhook $3 calls the Service $4/$5, whose spec could not be read ($(first_line "$WORK/service.err")), so where it sends admission calls is not read"
    return 0
  fi
  [ -z "$why" ] || unknown "$2" "the webhook $3 calls the Service $4/$5, which $why, whose holders this check cannot read"
}
crd_reads() {
  if part_at crd_parts "$1"; then [ "${crd_parts[PART_AT]}" = true ]; else jq -e "$2" "$WORK/crds.json" >/dev/null; fi
}
admission_power() {
  local kube="$1" step="$2" guarded id url urls policies allowlist sns sname engines merged_st engines_jq backup_jq allowlists_jq crd_parts
  POWER_RIGHTS='[]'
  WEBHOOK_SERVICES=""
  if [ -z "$GUARDED_NS_JSON" ]; then
    printf -v guarded '%s\n' "${GUARDED[@]%%/*}"
    jq -R -s -c 'split("\n") | map(select(length > 0)) | unique' <<<"${guarded%$'\n'}" >"$WORK/guarded-namespaces.json"
    IFS= read -r GUARDED_NS_JSON <"$WORK/guarded-namespaces.json" || true
  fi
  guarded="$GUARDED_NS_JSON"
  kubectl --kubeconfig "$kube" api-resources --namespaced=false -o name >"$WORK/cluster-resources" 2>"$WORK/cluster-resources.err" ||
    unknown "$step" "the API server's discovery of cluster-scoped resources could not be read whole, so a webhook rule on a resource it leaves out is judged as that resource's namespaced name alone: $(first_line "$WORK/cluster-resources.err")"
  merged_st=0
  if ! kubectl --kubeconfig "$kube" get mutatingwebhookconfigurations,validatingwebhookconfigurations -o json >"$WORK/webhooks.json" 2>"$WORK/webhooks.err"; then
    unknown "$step" "the API server refused the list of webhook configurations (it needs list on mutatingwebhookconfigurations and validatingwebhookconfigurations, container.mutatingWebhookConfigurations.list and container.validatingWebhookConfigurations.list on GKE), so no webhook's backend is reviewed: $(first_line "$WORK/webhooks.err")"
  elif { jq -c -s -L "$LIB" --argjson guarded "$guarded" --argjson table "$TABLE_JSON" --rawfile names "$WORK/api-resources" \
      --rawfile cluster_names "$WORK/cluster-resources" \
      'include "custom"; '"$LIST_JQ"'list_merged('"$WEBHOOK_BACKENDS_JQ"$'\n'')' \
      "$WORK/webhooks.json" >"$WORK/webhooks.out"; } 2>"$WORK/webhooks.err" || merged_st=$?
    [ "$merged_st" -ne "$MERGED_OK" ] && { ! is_list "$WORK/webhooks.json" "$WORK/webhooks.err" ||
      ! jq -c -L "$LIB" --argjson guarded "$guarded" --argjson table "$TABLE_JSON" --rawfile names "$WORK/api-resources" \
        --rawfile cluster_names "$WORK/cluster-resources" -f "$LIB/webhook-backends.jq" "$WORK/webhooks.json" >"$WORK/webhooks.out" 2>"$WORK/webhooks.err"; }; then
    unknown "$step" "the API server's list of webhook configurations could not be read, so no webhook's backend is reviewed: $(first_line "$WORK/webhooks.err")"
  elif jq -n -r '[inputs] | if length == 1 then .[0] else error("not one value") end
    | (.rights | tojson), (.backends | tojson), (.urls | length), (.urls[] | [.id, .url] | @tsv),
      (.services | unique_by([.ns, .name])[] | [.id, .ns, .name] | @tsv)' "$WORK/webhooks.out" >"$WORK/webhooks.rec" 2>/dev/null; then
    {
      IFS= read -r -u 7 POWER_RIGHTS
      IFS= read -r -u 7 WEBHOOK_SERVICES
      read -r -u 7 urls
      for ((; urls > 0; urls--)); do
        IFS=$'\t' read -r -u 7 id url
        webhook_url "$step" "$id" "$url"
      done
      while IFS=$'\t' read -r -u 7 id sns sname; do webhook_service "$kube" "$step" "$id" "$sns" "$sname"; done
    } 7<"$WORK/webhooks.rec"
  else
    POWER_RIGHTS="$(jq -c .rights "$WORK/webhooks.out")"
    WEBHOOK_SERVICES="$(jq -c .backends "$WORK/webhooks.out")"
    while IFS=$'\t' read -r id url; do
      webhook_url "$step" "$id" "$url"
    done < <(jq -r '.urls[] | [.id, .url] | @tsv' "$WORK/webhooks.out")
    while IFS=$'\t' read -r -u 7 id sns sname; do
      webhook_service "$kube" "$step" "$id" "$sns" "$sname"
    done 7< <(jq -r '.services | unique_by([.ns, .name])[] | [.id, .ns, .name] | @tsv' "$WORK/webhooks.out")
  fi
  # shellcheck disable=SC2016 # jq programs, whose $g, $e and $p are jq's
  engines_jq='
      def engine: . as $g | any("kyverno.io", "gatekeeper.sh", "kubewarden.io"; . as $e | $g == $e or ($g | endswith("." + $e)))
        or test("polic(y|ies)"; "i");
      [.items[] | select(.spec.scope == "Cluster") | .spec.group as $g | select($g | engine)
      | .spec.names.plural as $p | ("create", "update", "patch")
      | {verb: ., group: $g, resource: $p, sub: "", ns: "", name: "", label: "\(.) \($p).\($g) cluster-wide, a policy engine'"'"'s resource"}
      | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]'
  backup_jq='any(.items[]; .spec.group == "gkebackup.gke.io")'
  allowlists_jq='any(.items[]; .spec.group == "auto.gke.io" and .spec.names.plural == "workloadallowlists")'
  crd_parts=() merged_st=0
  if ! kubectl --kubeconfig "$kube" get customresourcedefinitions -o json >"$WORK/crds.json" 2>"$WORK/crds.err"; then
    unknown "$step" "the API server refused the list of custom resource definitions (it needs list on customresourcedefinitions, container.customResourceDefinitions.list on GKE), so a policy engine's cluster-scoped resources are not reviewed: $(first_line "$WORK/crds.err")"
  elif { jq -r -c -s "$PART_JQ$LIST_JQ"'
      list_merged(
        part('"$engines_jq"'), part('"$backup_jq"'), part('"$allowlists_jq"')
      )' "$WORK/crds.json" >"$WORK/crds-parts.out"; } 2>"$WORK/crds.err" || merged_st=$?
    [ "$merged_st" -ne "$MERGED_OK" ] || mapfile -t crd_parts <"$WORK/crds-parts.out"
    ! part_at crd_parts 0 &&
      { ! is_list "$WORK/crds.json" "$WORK/crds.err" || ! jq -c "$engines_jq" "$WORK/crds.json" >"$WORK/engines.json" 2>"$WORK/crds.err"; }; then
    unknown "$step" "the API server's list of custom resource definitions could not be read, so a policy engine's cluster-scoped resources are not reviewed: $(first_line "$WORK/crds.err")"
  else
    if part_at crd_parts 0; then engines="${crd_parts[PART_AT]}"; else IFS= read -r engines <"$WORK/engines.json" || true; fi
    join_rights POWER_RIGHTS "$POWER_RIGHTS" "$engines"
    ! crd_reads 1 "$backup_jq" ||
      unknown "$step" "Backup for GKE is installed (the gkebackup.gke.io API), so a restore can recreate a backup's workloads and RBAC here, chosen in Google Cloud by a holder of its restore rights, which this check does not read"
    if [ "${3:-}" = operator ] && crd_reads 2 "$allowlists_jq"; then
      join_rights POWER_RIGHTS "$POWER_RIGHTS" "$(jq -n -c '[("create", "update", "patch")
        | {verb: ., group: "auto.gke.io", resource: "allowlistsynchronizers", sub: "", ns: "", name: "",
           label: "\(.) allowlistsynchronizers.auto.gke.io cluster-wide, which install the workload allowlists Autopilot admits privileged pods by"}
        | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]')"
      if ! kubectl --kubeconfig "$kube" get workloadallowlists.auto.gke.io -o json >"$WORK/allowlists.json" 2>"$WORK/allowlists.err"; then
        unknown "$step" "the API server refused the list of workload allowlists (it needs list on workloadallowlists.auto.gke.io), so whether Autopilot admits a privileged pod here is unknown: $(first_line "$WORK/allowlists.err")"
      elif ! is_list "$WORK/allowlists.json" "$WORK/allowlists.err" ||
        ! jq -r '.items[].metadata.name' "$WORK/allowlists.json" >"$WORK/allowlists.txt" 2>"$WORK/allowlists.err"; then
        unknown "$step" "the API server's list of workload allowlists could not be read, so whether Autopilot admits a privileged pod here is unknown: $(first_line "$WORK/allowlists.err")"
      else
        while IFS= read -r allowlist; do
          unknown "$step" "the workload allowlist $allowlist is installed, so Autopilot admits the privileged workloads it names, which this check does not read"
        done <"$WORK/allowlists.txt"
      fi
    fi
  fi
  policies="$(sed -n 's/^\([a-z]*admissionpolic\(y\|ies\)\(bindings\)\?\)\.admissionregistration\.k8s\.io$/\1/p' "$WORK/admission-resources" 2>/dev/null |
    sort -u)"
  policies="${policies//$'\n'/,}"
  [ -z "$policies" ] || param_rights "$kube" "$step" "$policies" "$guarded"
}

param_rights() {
  local policy kind api resource namespaced pns pname path namespaces more merged_st=0 policies_jq
  if ! kubectl --kubeconfig "$1" get "$3" -o json >"$WORK/policies.json" 2>"$WORK/policies.err"; then
    unknown "$2" "the API server refused the list of admission policies and their bindings (it needs list on $3), so a policy's parameter objects are not reviewed: $(first_line "$WORK/policies.err")"
    return
  fi
  # shellcheck disable=SC2016 # a jq program, whose $all, $b and $p are jq's
  policies_jq='.items as $all
    | $all[] | select(.kind | endswith("PolicyBinding")) | . as $b
    | first($all[] | select((.kind + "Binding") == $b.kind and .metadata.name == $b.spec.policyName)) as $p
    | select($p.spec.paramKind != null and $b.spec.paramRef != null)
    | ["\($p.kind) \($p.metadata.name)", $p.spec.paramKind.apiVersion, $p.spec.paramKind.kind,
       ($b.spec.paramRef.namespace // ""), ($b.spec.paramRef.name // "")] | join("\u001f")'
  { jq -r -s "$LIST_JQ"'list_merged('"$policies_jq"$'\n'')' \
    "$WORK/policies.json" >"$WORK/policies.rec"; } 2>"$WORK/policies.err" || merged_st=$?
  if [ "$merged_st" -ne "$MERGED_OK" ] && { ! is_list "$WORK/policies.json" "$WORK/policies.err" ||
    ! jq -r "$policies_jq" "$WORK/policies.json" >"$WORK/policies.rec" 2>"$WORK/policies.err"; }; then
    unknown "$2" "the API server's list of admission policies and their bindings could not be read, so a policy's parameter objects are not reviewed: $(first_line "$WORK/policies.err")"
    return
  fi
  while IFS="$US" read -r policy api kind pns pname; do
    case "$api" in */*) path="/apis/$api" ;; *) path="/api/$api" ;; esac
    if ! kubectl --kubeconfig "$1" get --raw "$path" >"$WORK/raw.json" 2>"$WORK/raw.err" ||
      ! IFS=$'\t' read -r resource namespaced < <(jq -r --arg k "$kind" 'first(.resources[] | select(.kind == $k and (.name | contains("/") | not))) | [.name, .namespaced] | @tsv' "$WORK/raw.json" 2>/dev/null); then
      unknown "$2" "the parameter kind $kind ($api) of the admission policy $policy is not resolved by the API server's discovery, so who may write its parameters is not reviewed"
      continue
    fi
    case "$api" in */*) resource="$resource.${api%/*}" ;; esac
    if [ "$namespaced" != true ]; then namespaces='[""]'; elif [ -n "$pns" ]; then namespaces="$(jq -n -c --arg n "$pns" '[$n]')"; else namespaces="$4"; fi
    if ! more="$(jq -n -c --arg res "$resource" --argjson namespaces "$namespaces" --arg name "$pname" --arg policy "$policy" '
      ($res | split(".")) as $parts | ($parts[0]) as $r | ($parts[1:] | join(".")) as $g
      | [$namespaces[] as $ns
         # Update and patch by the name a paramRef gives, or unnamed for a paramRef.selector.
         | ({verb: "create", name: ""}, {verb: ("update", "patch"), name: $name})
         | {verb, group: $g, resource: $r, sub: "", ns: $ns, name,
            label: "\(.verb) \($res)\(if .name != "" then " " + .name else "" end)\(if $ns != "" then " in " + $ns else " cluster-wide" end), a parameter of the admission policy \($policy)"}
         | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]' 2>"$WORK/param.err")"; then
      unknown "$2" "the writes to the parameters of the admission policy $policy could not be built, so who may write them is not reviewed: $(first_line "$WORK/param.err")"
      continue
    fi
    join_rights POWER_RIGHTS "$POWER_RIGHTS" "$more"
  done <"$WORK/policies.rec"
}
