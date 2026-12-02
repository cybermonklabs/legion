# operator-token-minters/review-request.jq: review's question (reviews.sh), one List of a
# SubjectAccessReview for each principal of this chunk of $principals ({principal, user, groups})
# and each right of $rights, as RIGHTS_DB holds rights. review asks $chunks chunks at once, each
# by its own kubectl call: this writes chunk $chunk, the principals whose place in the array has
# that remainder, so the first chunk always holds the witness, the first principal of every review,
# and every principal is in exactly one chunk whatever $chunks is. $principals and $rights each come
# from a file (--slurpfile), and must hold one JSON array (one_array): a cluster's principals and
# rights are more than a command line's argument may hold.
# Each right's {apiVersion, kind, spec: {resourceAttributes}} is built once when both $mine and
# $rights are non-empty, and each principal's {user, groups} is added to its spec in the same key
# order (resourceAttributes, user, groups). The first principal's subject is evaluated before the
# rights are built, matching the unfactored `spec: ({resourceAttributes: ...} + user + groups)`
# expression where jq evaluates the right operand of `+` first, so every input produces the same
# JSON (same key order, same bytes without -c) and the same error when any entry is malformed.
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
      | [($base[] | . + {spec: (.spec + $s0)}),
         ($mine[1:][] | subj as $s | $base[] | . + {spec: (.spec + $s)})]
    end)}
