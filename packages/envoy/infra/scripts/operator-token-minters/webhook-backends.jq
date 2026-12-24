include "custom";
def can_match($ns):
  (.namespaceSelector // {}) as $s
  | (($s.matchLabels // {}) | to_entries | all(.key != "kubernetes.io/metadata.name" or .value == $ns))
    and (($s.matchExpressions // []) | all(
      if .key != "kubernetes.io/metadata.name" then true
      elif .operator == "In" then any(.values[]; . == $ns)
      elif .operator == "NotIn" then all(.values[]; . != $ns)
      elif .operator == "Exists" then true
      else false end));
def in_groups($groups): .group as $g | any($groups[]; . == "*" or . == $g);
def cluster_rule($namespaced; $cluster):
  (.scope // "*") as $scope
  | (.apiGroups // ["*"]) as $groups
  | if $scope == "Namespaced" then false
    elif $scope == "Cluster" then true
    else any((.resources // [])[] | split("/")[0];
      . as $r | $r == "*"
        or any($cluster[]; .resource == $r and in_groups($groups))
        or (any($namespaced[]; .resource == $r and in_groups($groups)) | not))
    end;
discovered($names) as $namespaced | discovered($cluster_names) as $cluster
| ([$table[] | select(.named | not) | {verb, group, resource, sub}]
 + [custom_resources($names)[] | ("create", "update", "patch") as $verb | {verb: $verb, group, resource, sub: ""}]
 + [(["", "services"], ["", "endpoints"], ["discovery.k8s.io", "endpointslices"], ["", "secrets"], ["", "configmaps"]) as [$g, $res]
    | ("create", "update", "patch") | {verb: ., group: $g, resource: $res, sub: ""}]) as $ways
| [.items[] | (.kind // "") as $kind | .metadata.name as $config | .webhooks[]? | . as $w
  | "\($kind) \($config)/\(.name)" as $id
  | {id: $id, url: .clientConfig.url,
     backend: (.clientConfig.service | if . == null then null else {id: $id, ns: .namespace, name: .name} end),
     judged: (any(.rules[]?; cluster_rule($namespaced; $cluster)) or any($guarded[]; . as $ns | $w | can_match($ns)))}] as $hooks
| [$hooks[] | select(.judged)] as $judged
| {backends: [$hooks[] | .backend // empty],
   urls: [$judged[] | select(.backend == null) | {id, url: (.url // "no URL and no Service")}],
   services: [$judged[] | .backend // empty],
   rights: ([$judged[] | .backend // empty | . as $b | $ways[]
     | {verb, group, resource, sub, ns: $b.ns, name: "",
        label: "\(.verb) \(.resource)\(if .sub != "" then "/" + .sub else "" end)\(if .group != "" then "." + .group else "" end) in \($b.ns), backing the webhook \($b.id)"}]
     | unique_by([.verb, .group, .resource, .sub, .ns])
     | map(. + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}))}
