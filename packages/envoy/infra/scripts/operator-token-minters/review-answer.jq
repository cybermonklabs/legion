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
| ($principals | length) as $np | ($rights | length) as $nr | ($np * $nr) as $asked
| . as $docs
# Fast path: kubectl echoes each review in the order review-request.jq asked it (each chunk's
# principals in blocks of $nr rights in $rights' order, with empty attribute, user and groups fields
# omitted, and refused answers as {"allowed":false}). When every principal, subject and right key is
# unique, every name and label holds no control character, every right key splits into six fields
# without "|", and each block of $nr documents matches one distinct principal and every right in
# order with no control character in evaluationError or reason, each pair asked is answered once and
# every record's formatted text equals rec's; any other answer falls through to the general path.
| (if length == $asked and $asked > 0
      and ($by_key | length) == $nr and ($names | length) == $np
      and all($names[]; type == "string")
      and (reduce $names[] as $n ({}; .[$n] = 0) | length) == $np
      and all($principals[]; (.user | type) == "string" and (.groups | type) == "array" and all(.groups[]; type == "string"))
      and ($fence == null or ($fence | type) == "object")
      and (([$names[], ($by_key[].label // "" | tostring)] | add // "" | test("[[:cntrl:]]")) | not)
   then
     (try [$rights[] | . as $r
       | (.key | split("|")) as $kp
       | if ($kp | length) != 6 then error("k") else . end
       | ({}
          + (if $kp[0] != "" then {verb: $kp[0]} else {} end)
          + (if $kp[1] != "" then {group: $kp[1]} else {} end)
          + (if $kp[2] != "" then {resource: $kp[2]} else {} end)
          + (if $kp[3] != "" then {subresource: $kp[3]} else {} end)
          + (if $kp[4] != "" then {namespace: $kp[4]} else {} end)
          + (if $kp[5] != "" then {name: $kp[5]} else {} end)) as $ra
       | (.label // "") as $lbl
       | (if $fence == null then "\u001f\u001f"
          else try (fence_fields($fence; $r)
            | if (.[0] + .[1]) | test("[[:cntrl:]]") then null else "\u001f\(.[0])\u001f\(.[1])" end) catch null end) as $fs
       | [$ra, "\u001f\($lbl)\u001frefused\u001f\u001f\u001f\u001f", $lbl, $fs]
     ] catch null) as $rmeta
     | if $rmeta != null then
         [$rmeta[][0]] as $rm_ra | [$rmeta[][1]] as $rm_ref
         | (reduce $principals[] as $p ({};
              .["\($p.user)|\($p.groups | join(","))"] = [
                $p.principal,
                (if $p.user == "" then null else $p.user end),
                (if ($p.groups | length) == 0 then null else $p.groups end)
              ])) as $pinfo
         | {allowed: false} as $st_ref
         | (try (
             [range(0; $np) as $bi
              | ($bi * $nr) as $base
              | $docs[$base : $base + $nr] as $blk
              | $blk[0] as $d0
              | $pinfo["\($d0.spec.user // "")|\(($d0.spec.groups // []) | join(","))"] as $p
              | if $p == null then error("m") else . end
              | $p[0] as $pname | $p[1] as $pu | $p[2] as $pg
              | [$pname, [
                   range(0; $nr) as $ri
                   | $blk[$ri]
                   | .spec as $sp
                   | if .kind != "SubjectAccessReview"
                        or $sp.resourceAttributes != $rm_ra[$ri]
                        or $sp.user != $pu
                        or $sp.groups != $pg then error("m")
                     elif .status == $st_ref then
                       ($pname + $rm_ref[$ri])
                     else
                       .status as $st
                       | $st.allowed as $al
                       | if $al != true and $al != false then error("m") else . end
                       | ($st.evaluationError // "") as $err
                       | ($st.reason // "") as $reason
                       | if ($err != "" and ($err | tostring | test("[[:cntrl:]]")))
                            or ($reason != "" and ($reason | tostring | test("[[:cntrl:]]"))) then error("m")
                         elif $al then
                           if $rmeta[$ri][3] == null then error("m")
                           else "\($pname)\u001f\($rmeta[$ri][2])\u001fallowed\u001f\($err)\u001f\($reason)\($rmeta[$ri][3])" end
                         elif $err == "" and $reason == "" then
                           ($pname + $rm_ref[$ri])
                         elif $err != "" then
                           "\($pname)\u001f\($rmeta[$ri][2])\u001ferror\u001f\($err)\u001f\($reason)\u001f\u001f"
                         else
                           "\($pname)\u001f\($rmeta[$ri][2])\u001frefused\u001f\($err)\u001f\($reason)\u001f\u001f"
                         end
                     end
                 ]]
             ]
             | if (reduce .[][0] as $n ({}; .[$n] = 0) | length) != $np then error("m") else . end
           ) catch null)
       else null end
   else null end) as $fast
| if $fast != null then
    $fast[][1][]
  else
    def unread: type != "object" or .kind != "SubjectAccessReview" or (.status | type) != "object"
      or (.status.allowed | type) != "boolean";
    if any(.[]; unread) then
      (to_entries | map(select(.value | unread)) | first) as $bad
      | error("document \($bad.key + 1) of the answer's \(length) is not a SubjectAccessReview with a status that says allowed true or false")
    else . end
    | [.[]
       | (.spec.resourceAttributes // {}) as $a
       # String + only accepts strings once // "" rules out null and false, so it matches join("|")
       # when all six attributes are strings/null/false and falls back to join("|") for any other type.
       | (try (($a.verb // "") + "|" + ($a.group // "") + "|" + ($a.resource // "") + "|" + ($a.subresource // "") + "|" + ($a.namespace // "") + "|" + ($a.name // ""))
          catch ([$a.verb, $a.group, $a.resource, $a.subresource, $a.namespace, $a.name] | map(. // "") | join("|"))) as $key
       | ("\(.spec.user // "")|\((.spec.groups // []) | join(","))") as $who
       | (if .status.allowed == true then "allowed" elif (.status.evaluationError // "") != "" then "error" else "refused" end) as $verdict
       | $by_key[$key] as $right | $names[$who] as $name
       | {pair: (if $right and ($name != null or ($names | has($who))) then [$name, $key] else null end),
          row: ([($name // ""), ($right.label // ""), $verdict, (.status.evaluationError // ""), (.status.reason // "")]
                + (if $verdict == "allowed" and $right then fence_fields($fence; $right) else ["", ""] end))}] as $answers
    # With every principal a string, a two-level object keyed by name then right key counts distinct
    # pairs without sorting or serializing; any non-string principal is counted as unique counts it.
    | (if all($names[]; type == "string") then
         reduce ($answers[].pair | select(. != null)) as $p ({}; .[$p[0]][$p[1]] = 0)
         | [.[] | length] | add // 0
       else [$answers[].pair | select(. != null)] | unique | length end) as $answered
    | if $answered != $asked or ($answers | length) != $asked then ["short", $answered, $asked, ($answers | length)] | rec
      # When every asked pair is answered once, row[0] and row[1] come from $names and $by_key, and
      # row[2] is a constant verdict, so testing $names, $by_key labels and the non-empty trailing
      # fields catches any control character that rec would rewrite.
      elif ([($names[] // "" | tostring), ($by_key[].label // "" | tostring),
             ($answers[].row | (.[3] | select(. != "") | tostring), (.[4] | select(. != "") | tostring),
                               (.[5] | select(. != "") | tostring), (.[6] | select(. != "") | tostring))]
            | add // "" | test("[[:cntrl:]]")) then $answers[].row | rec
      else $answers[].row | "\(.[0])\u001f\(.[1])\u001f\(.[2])\u001f\(.[3])\u001f\(.[4])\u001f\(.[5])\u001f\(.[6])" end
  end
