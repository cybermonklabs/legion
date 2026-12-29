include "rec";
include "broker-fence";
        def has_($list; $x): any(($list // [])[]; . == $x);
        def matches_but_name($r): (has_(.verbs; $r.verb) or has_(.verbs; "*"))
          and (has_(.apiGroups; $r.group) or has_(.apiGroups; "*"))
          and (has_(.resources; "*") or has_(.resources; $r.resource + (if $r.sub != "" then "/" + $r.sub else "" end))
               or ($r.sub != "" and has_(.resources; "*/" + $r.sub)));
        def matches($r): matches_but_name($r)
          and (((.resourceNames // []) | length) == 0 or ($r.name != "" and has_(.resourceNames; $r.name)));
        def named($r): $r.name == "" and (($r.verb == "create" and $r.sub == "") or $r.verb == "deletecollection" | not)
          and ((.resourceNames // []) | length) > 0 and matches_but_name($r);
        def creates_on_update($r): $r.group == "rbac.authorization.k8s.io";
        def applies($r): $r.verb == "create" and $r.sub == "" and $r.name == "" and $r.group != "certificates.k8s.io";
        def rules_of($b; $objects): ($b.metadata.namespace // "") as $bns
          | ([$objects[] | select(.kind == ($b.roleRef.kind // "") and .metadata.name == $b.roleRef.name
                                  and (.kind == "ClusterRole" or (.metadata.namespace // "") == $bns))]) as $found
          | if ($found | length) > 0 then (if $found[0].aggregationRule and ($live | not) then null else ($found[0].rules // []) end)
            elif $b.roleRef.kind == "ClusterRole" and $b.roleRef.name == "cluster-admin" then [{verbs: ["*"], apiGroups: ["*"], resources: ["*"]}]
            elif $b.roleRef.kind == "ClusterRole" and $b.roleRef.name == "view" then []
            else null end;
        def subject_of($s; $bns): [$s.kind, ($s.namespace // (if $s.kind == "ServiceAccount" then $bns else "" end)), $s.name];
        def may_write($held; $subject; $r; $verb; $n): any($held[]; .subject == $subject and (.cluster or ($r.ns != "" and .bns == $r.ns))
          and any(.rules[]; matches_but_name($r + {verb: $verb})
                            and (((.resourceNames // []) | length) == 0 or has_(.resourceNames; $n))));
        def named_label($r; $names): "\($r.verb) \($r.resource)\(if $r.sub != "" then "/" + $r.sub else "" end)\(if $r.group != "" then "." + $r.group else "" end)"
          + " \($names | join(", "))" + (if $r.ns != "" then " in " + $r.ns else " cluster-wide" end)
          + (if ($r.why // "") != "" then ", " + $r.why else "" end);
        one_array($rights; "the rights") as $rights | one_array($named_rights; "the rights read by name") as $named_rights |
        ($rights | map(.key)) as $plain
        | ([$rights[], $named_rights[]] | once_by_key) as $all
        | [inputs | objs] as $objects
        | [$objects[] | select(.kind == "RoleBinding" or .kind == "ClusterRoleBinding")] as $bindings
        | [$bindings[] as $b | rules_of($b; $objects) as $rules | select($rules != null) | ($b.metadata.namespace // "") as $bns
           | ($b.subjects // [])[] | {subject: subject_of(.; $bns), cluster: ($b.kind == "ClusterRoleBinding"), bns: $bns, rules: $rules}] as $held
        | if ($bindings | length) == 0 then (if $live then empty else ["empty", ($objects | length)] | rec end)
          else $bindings[] as $b
          | ($b.metadata.namespace // "") as $bns
          | (if $b.kind == "RoleBinding" then "RoleBinding \($bns)/\($b.metadata.name)" else "ClusterRoleBinding \($b.metadata.name)" end) as $id
          | rules_of($b; $objects) as $rules
          | ($b.subjects // [])[] as $s
          | subject_of($s; $bns) as $subject
          | if $rules == null then (if $live then empty else (["role", $id, "\($b.roleRef.kind) \($b.roleRef.name)"] + $subject) | rec end)
            else $all[] as $r
            | select($b.kind == "ClusterRoleBinding" or ($r.ns != "" and $r.ns == $bns))
            | ([$rules[] | select(named($r)) | .resourceNames[]] | unique) as $names
            | (if applies($r) then
                 [$rules[] | select(((.resourceNames // []) | length) > 0 and matches_but_name($r)) | .resourceNames[]] | unique
                 | map(select(. as $n | may_write($held; $subject; $r; "patch"; $n)
                                         or (creates_on_update($r) and may_write($held; $subject; $r; "update"; $n))))
               else [] end) as $applied
            | fence_fields($fence; $r) as $fields
            | if any($plain[]; . == $r.key) and any($rules[]; matches($r)) then (["grant", $id, $r.label] + $subject + $fields) | rec
              elif ($names | length) > 0 then (["grant", $id, named_label($r; $names)] + $subject + $fields) | rec
              elif ($applied | length) > 0 then (["grant", $id, named_label($r; $applied) + ", which its patch or update of that name makes"] + $subject + $fields) | rec
              else empty end
            end
          end
