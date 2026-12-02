# operator-token-minters/review-answer.jq: review's answer (reviews.sh). kubectl create prints one
# JSON document for each object it creates, never a List (kubectl 1.35.9's create.go flattens the
# List it is given and prints each object it made), so review reads that output with -s: an array of
# the documents, one SubjectAccessReview for each review asked. Each document must be a
# SubjectAccessReview whose status is an object with a boolean allowed, which a real API server
# always writes (so `{}` or `"allowed": "true"` is no answer), or the answer cannot be read, and the
# error names the first that is not. It gives a record per review of the principal, the right's
# label, allowed, refused or error, the evaluation error, the API server's reason, and, for an
# allowed review, the fence's verdict on the right (broker-fence.jq's fence_fields under $fence,
# the credited fence or null: the policy that refuses its use on the broker's pods, and `residual`
# when its use on the namespace's other pods carries the fence's residual; "" and "" for any other
# review), matched to its question by the subject and the attributes the answer echoes; or else one
# `short` record (the pairs answered, the reviews asked, the documents) unless every principal and
# right pair asked is answered, each once, in as many documents as reviews asked. $principals and
# $rights each come from a file (--slurpfile), and must hold one JSON array (one_array). The lookup
# tables of the rights by key and of the principals by subject are each built in one pass, each
# later entry of a key over an earlier one.
include "rec";
include "broker-fence";
one_array($principals; "the principals") as $principals | one_array($rights; "the rights") as $rights
| (reduce $rights[] as $r ({}; .[$r.key] = $r)) as $by_key
| (reduce $principals[] as $p ({}; .["\($p.user)|\($p.groups | join(","))"] = $p.principal)) as $names
| def unread: (.value | type) != "object" or .value.kind != "SubjectAccessReview" or (.value.status | type) != "object"
    or (.value.status.allowed | type) != "boolean";
  if any(.[] | {value: .}; unread) then
    (to_entries | map(select(unread)) | first) as $bad
    | error("document \($bad.key + 1) of the answer's \(length) is not a SubjectAccessReview with a status that says allowed true or false")
  else . end
| [.[]
   | (.spec.resourceAttributes // {}) as $a
   | ($a.verb // "") as $verb | ($a.group // "") as $group | ($a.resource // "") as $resource
   | ($a.subresource // "") as $subresource | ($a.namespace // "") as $namespace | ($a.name // "") as $object
   # join, a loop written in jq, is the dearest step of a document: six strings are joined by
   # interpolation, which gives join's text, and any other field by join, whose text or error it keeps.
   | (if ($verb | type) == "string" and ($group | type) == "string" and ($resource | type) == "string"
        and ($subresource | type) == "string" and ($namespace | type) == "string" and ($object | type) == "string"
      then "\($verb)|\($group)|\($resource)|\($subresource)|\($namespace)|\($object)"
      else [$verb, $group, $resource, $subresource, $namespace, $object] | join("|") end) as $key
   | ("\(.spec.user // "")|\((.spec.groups // []) | join(","))") as $who
   | (if .status.allowed == true then "allowed" elif (.status.evaluationError // "") != "" then "error" else "refused" end) as $verdict
   | $by_key[$key] as $right | $names[$who] as $name
   | {pair: (if $right and ($name != null or ($names | has($who))) then [$name, $key] else null end),
      row: ([($name // ""), ($right.label // ""), $verdict, (.status.evaluationError // ""), (.status.reason // "")]
            + (if $verdict == "allowed" and $right then fence_fields($fence; $right) else ["", ""] end))}] as $answers
# With every principal a string, as principals_json writes them, a pair's JSON text names it alone,
# so the keys of one object count the pairs with no sort; equal values of another type can differ
# in their text, so any other is counted as unique counts it.
| ([$answers[].pair | select(. != null)]
   | if all($names[]; type == "string") then reduce (.[] | tojson) as $pair ({}; .[$pair] = 0) | length
     else unique | length end) as $answered
| (($principals | length) * ($rights | length)) as $asked
| if $answered != $asked or ($answers | length) != $asked then ["short", $answered, $asked, ($answers | length)] | rec
  # rec tests and joins each record alone, a regex and a jq loop a record: one test over every row's
  # fields stands for the tests, and with none found each row of seven is joined as rec joins it.
  elif [$answers[].row[] | tostring] | add // "" | test("[[:cntrl:]]") then $answers[].row | rec
  else $answers[].row | "\(.[0])\u001f\(.[1])\u001f\(.[2])\u001f\(.[3])\u001f\(.[4])\u001f\(.[5])\u001f\(.[6])" end
