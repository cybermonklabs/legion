  [split("\n")[] | select(length > 0) | split("/") | {ns: .[0], sa: .[1]}] as $pairs
  | [("create", "patch") | {verb: ., group: "", resource: "namespaces", sub: "", ns: "", name: "", label: "\(.) namespaces cluster-wide"}]
    + ([["impersonate", "", "users", ""], ["impersonate", "", "groups", ""], ["impersonate", "", "serviceaccounts", ""],
        ["escalate", "rbac.authorization.k8s.io", "clusterroles", ""], ["bind", "rbac.authorization.k8s.io", "clusterroles", ""],
        ["create", "rbac.authorization.k8s.io", "clusterrolebindings", ""], ["patch", "rbac.authorization.k8s.io", "clusterrolebindings", ""],
        ["update", "rbac.authorization.k8s.io", "clusterrolebindings", ""],
        ["patch", "rbac.authorization.k8s.io", "clusterroles", ""], ["update", "rbac.authorization.k8s.io", "clusterroles", ""],
        ["create", "", "nodes", "proxy"], ["get", "", "nodes", "proxy"]]
       | map({verb: .[0], group: .[1], resource: .[2], sub: .[3], ns: "", name: "",
              label: "\(.[0]) \(.[2])\(if .[3] != "" then "/" + .[3] else "" end)\(if .[1] != "" then "." + .[1] else "" end) cluster-wide"}))
    + [([$pairs[].ns] | unique)[] as $n
       | ([$pairs[] | select(.ns == $n) | "\(.ns)/\(.sa)"] | join(", ")) as $guarding
       | (("create", "patch") as $verb | ("serviceaccounts", "pods") as $res
          | {verb: $verb, group: "", resource: $res, sub: "", ns: $n, name: "", label: "\($verb) \($res) in \($n), guarding \($guarding)"}),
         (["bind", "roles"], ["escalate", "roles"], ["patch", "roles"], ["update", "roles"],
          ["create", "rolebindings"], ["patch", "rolebindings"], ["update", "rolebindings"]
          | {verb: .[0], group: "rbac.authorization.k8s.io", resource: .[1], sub: "", ns: $n, name: "",
             label: "\(.[0]) \(.[1]).rbac.authorization.k8s.io in \($n), guarding \($guarding)"})]
  | map(. + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))})
  | . + $csr
