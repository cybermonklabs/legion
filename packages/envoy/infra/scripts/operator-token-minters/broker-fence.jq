include "rec";

def fence_strip: with_entries(select(.value != null and .value != [] and .value != {}));
def fence_selects($ns):
  ((.matchLabels // {}) | to_entries | all(.key == "kubernetes.io/metadata.name" and .value == $ns))
  and ((.matchExpressions // []) | all(.key == "kubernetes.io/metadata.name"
    and ((.operator == "In" and any(.values[]?; . == $ns)) or (.operator == "NotIn" and all(.values[]?; . != $ns))
         or .operator == "Exists")));
def fence_match($ns; $policy):
  def rule: (if .scope == "*" then del(.scope) else . end) | fence_strip;
  (. // {})
  | .resourceRules = [(.resourceRules // [])[] | rule]
  | .excludeResourceRules = [(.excludeResourceRules // [])[] | rule]
  | (if .matchPolicy == "Equivalent" then del(.matchPolicy) else . end)
  | (if $policy and .namespaceSelector != null and (.namespaceSelector | fence_selects($ns)) then del(.namespaceSelector) else . end)
  | fence_strip;
def fence_canon($ns):
  (.spec // {}) as $spec
  | if .kind == "ValidatingAdmissionPolicy" then
      $spec | .failurePolicy = (.failurePolicy // "Fail") | .matchConstraints = (.matchConstraints | fence_match($ns; true))
      | .validations = [(.validations // [])[] | fence_strip] | fence_strip
    else $spec | .matchResources = (.matchResources | fence_match($ns; false)) | fence_strip end;
def fence_shape($kind; $ns; $name):
  if $kind == "ValidatingAdmissionPolicy" then
    ([((.matchConstraints // {}) | keys - ["resourceRules"])[], (keys - ["failurePolicy", "matchConstraints", "validations"])[]]) as $beside
    | if .failurePolicy != "Fail" then "has failurePolicy \(.failurePolicy | tojson), not \"Fail\""
      elif $beside != [] then "is narrowed or widened beside its rules (\($beside | join(", ")))"
      else "" end
  else
    (keys - ["matchResources", "policyName", "validationActions"]) as $beside
    | if .validationActions != ["Deny"] then "binds with validationActions \(.validationActions | tojson), not [\"Deny\"]"
      elif .policyName != $name then "binds the policy \(.policyName | tojson), not its own"
      elif .matchResources != {namespaceSelector: {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "In", values: [$ns]}]}} then
        "does not select \($ns) alone by its name (matchResources \(.matchResources | tojson))"
      elif $beside != [] then "takes \($beside | join(", "))"
      else "" end
  end;
def fence_read($contract):
  . as $objects
  | [$contract.objects[] as $want
     | [$objects[] | select(.kind == $want.kind and .metadata.name == $want.name)] as $found
     | {kind: $want.kind, name: $want.name}
       + if ($found | length) == 0 then {state: "absent", why: "is not there"}
         elif ($found | length) > 1 then {state: "mismatch", why: "is there \($found | length) times"}
         else ($found[0] | fence_canon($contract.namespace)) as $spec
           | ($spec | fence_shape($want.kind; $contract.namespace; $want.name)) as $shape
           | (if $want.spec == null then $shape
              elif $spec == $want.spec then ""
              elif $shape != "" then $shape
              else [$spec, $want.spec | keys[]] | unique | map(select(. as $k | $spec[$k] != $want.spec[$k]))
                | "differs from the reviewed fence in \(join(", "))" end) as $why
           | {state: (if $why == "" then "read" else "mismatch" end), why: $why, spec: $spec, digest: ($want.digest // ""),
              generation: ($found[0].metadata.generation // ""), resourceVersion: ($found[0].metadata.resourceVersion // "")}
         end]
  | {state: (if all(.[]; .state == "read") then "read" elif all(.[]; .state == "absent") then "absent" else "mismatch" end), objects: .};
def fence_digest: [.objects[] | {kind, name, spec}];
def fence_secrets:
  [(.spec.volumes // [])[] | (.secret.secretName // empty), ((.projected.sources // [])[] | .secret.name // empty)]
  + [((.spec.containers // []) + (.spec.initContainers // []) + (.spec.ephemeralContainers // []))[]
     | ((.env // [])[] | .valueFrom.secretKeyRef.name // empty), ((.envFrom // [])[] | .secretRef.name // empty)]
  | unique;
def fence_pods($prefix; $account; $secrets):
  [objs | {name: .metadata.name, account: (.spec.serviceAccountName // .spec.serviceAccount // "default"), secrets: fence_secrets}] as $pods
  | [$pods[] | select((.name | startswith($prefix)) and .account == $account)] as $witness
  | ($secrets + [$witness[].secrets[]] | unique) as $held
  | [$pods[] | select(.name | startswith($prefix) | not)
     | . + {takes: [.secrets[] | select(. as $s | any($held[]; . == $s))]}
     | select(.account == $account or (.takes | length) > 0)
     | "\(.name) (runs as \(.account)\(if (.takes | length) > 0 then ", takes \(.takes | join(", "))" else "" end))"] as $outside
  | [($outside | join("; ")), ($witness | length)] | rec;
def fence_of($direct): {namespace, account, direct: $direct};
def fence_refuses($fence; $r):
  if $fence == null or ($r.group // "") != "" or $r.resource != "pods" or ($r.ns // "") != $fence.namespace then empty
  elif (if $r.targets then ($r.targets | length) > 0 and all($r.targets[]; . == "\($fence.namespace):\($fence.account)")
        else $fence.direct end) | not then empty
  elif ($r.verb == "create" or $r.verb == "get") and ($r.sub == "exec" or $r.sub == "attach" or $r.sub == "portforward") then "broker-pod-connect"
  else empty end;
def fence_fields($fence; $r):
  ([fence_refuses($fence; $r)] | first // "") as $policy
  | [$policy, (if $policy != "" and ($r.targets | not) then "residual" else "" end)];
