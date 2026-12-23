include "rec";
one_array($principals; "the principals") as $principals | one_array($rights; "the rights") as $rights
| [$principals | to_entries[] | select((.key % $chunks) == $chunk) | .value] as $mine
| {apiVersion: "v1", kind: "List", items: (
    if ($mine | length) == 0 or ($rights | length) == 0 then []
    else
      def subj: (if .user != "" then {user: .user} else {} end)
                + (if (.groups | length) > 0 then {groups: .groups} else {} end);
      ($mine[0] | subj) as $s0
      | [$rights[] | {
          apiVersion: "authorization.k8s.io/v1", kind: "SubjectAccessReview",
          spec: {resourceAttributes: ({verb, resource} + (if .group != "" then {group} else {} end)
                                      + (if .sub != "" then {subresource: .sub} else {} end)
                                      + (if .ns != "" then {namespace: .ns} else {} end)
                                      + (if .name != "" then {name} else {} end))}}] as $base
      | [($s0, ($mine[1:][] | subj)) as $s
         | $base[] | . + {spec: (.spec + $s)}]
    end)}
