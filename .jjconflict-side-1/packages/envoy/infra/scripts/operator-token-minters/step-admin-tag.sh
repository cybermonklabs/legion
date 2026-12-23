# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/step-admin-tag.sh: the step "admin tag". Sourced by operator-token-minters.sh,
# whose header says what each step checks.
# --- admin tag ---
step="admin tag of $SECRET"
if ! have agent-secrets; then
  unknown "$step" "agent-secrets is not on PATH"
elif agent-secrets secret show "$SECRET" --json >"$WORK/secret.json" 2>"$WORK/secret.err"; then
  # One jq reads the answer's shape and both tags, each its own program's text. When the answer is
  # not one value, or a tag would not print as one line that $(...) keeps whole (a string with a line
  # break or a NUL, an array or an object), the three reads run alone, each printing its own error.
  admin_st=0
  { jq -r -s 'def one_line: type as $t | $t == "null" or $t == "boolean" or $t == "number"
      or ($t == "string" and (index("\n") | not) and (index("\u0000") | not));
    if length == 1 then .[0]
      | if (type == "object") and (.admin | one_line) and (.tier | one_line) then
          (.admin // ""), (.tier // ""), ("" | halt_error('"$MERGED_OK"'))
        else empty end
    else empty end' "$WORK/secret.json" >"$WORK/secret.out"; } 2>/dev/null || admin_st=$?
  if [ "$admin_st" -ne "$MERGED_OK" ] && ! jq -e 'type == "object"' "$WORK/secret.json" >/dev/null 2>&1; then
    unknown "$step" "agent-secrets secret show $SECRET --json printed no JSON object"
  else
    if [ "$admin_st" -eq "$MERGED_OK" ]; then
      { IFS= read -r admin || true; IFS= read -r tier || true; } <"$WORK/secret.out"
    else
      admin="$(jq -r '.admin // ""' "$WORK/secret.json")"
      tier="$(jq -r '.tier // ""' "$WORK/secret.json")"
    fi
    [ "$admin" = true ] || finding "secret:$SECRET" "admin is \"$admin\", not \"true\": without the administrator tag a model judge may decide its release" \
      admin "secret:$SECRET" "" ""
    [ "$tier" = human ] || finding "secret:$SECRET" "tier is \"$tier\", not \"human\"" tier "secret:$SECRET" "" ""
    if [ "$admin" = true ] && [ "$tier" = human ]; then
      pass "$step" "admin is \"true\" and tier is \"human\": each release waits on a person's approval"
    fi
  fi
# A missing secret is a finding, in each wording agent-secrets has had for it: gRPC's own
# `rpc error: code = NotFound` (legion-envoy-v30.43.0, read on 2026-11-21), the store interceptor's
# `GetSecret answered NotFound`, and AWS's ResourceNotFoundException from DescribeSecret.
elif grep -Eq 'code = NotFound|GetSecret answered NotFound|DescribeSecret.*ResourceNotFoundException' "$WORK/secret.err"; then
  finding "secret:$SECRET" "no such secret: the operator's credential must be stored at human tier with --admin true" secret "secret:$SECRET" "" ""
else
  unknown "$step" "agent-secrets secret show $SECRET --json was refused: $(last_line "$WORK/secret.err")"
fi
