def objs: if type == "array" then .[] | objs
          elif type == "object" and (.kind // "") == "List" then (.items // [])[] | objs
          elif type == "object" then . else empty end;
def right($verb; $resource; $ns):
  {verb: $verb, group: "rbac.authorization.k8s.io", resource: $resource, sub: "", ns: $ns, name: "",
   key: ([$verb, "rbac.authorization.k8s.io", $resource, "", $ns, ""] | join("|")),
   label: "\($verb) \($resource).rbac.authorization.k8s.io in \($ns)"};
[inputs | objs | select(.kind == "RoleBinding") | .metadata.namespace // empty] | unique
| [.[] as $ns
   | (["bind", "roles"], ["escalate", "roles"], ["bind", "clusterroles"], ["patch", "roles"], ["update", "roles"],
      ["patch", "rolebindings"], ["update", "rolebindings"])
   | right(.[0]; .[1]; $ns)]
