# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # the world, its names, its helpers and the output and status a run sets are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

saw_nothing_row() {
  base_world
  case "$1" in
    ancestors)
      mkdir -p "$world/ancestors"
      echo '[]' >"$world/ancestors/$project.json"
      run
      want_status 2 "a get-ancestors answer of []"
      want_text "UNKNOWN live: who can set IAM on the ancestors of project $project: gcloud projects get-ancestors $project answered no ancestor holding the project itself" \
        "a get-ancestors answer of []"
      ;;
    accounts)
      add_cluster other-cluster us-east1
      edit "$world/clusters/other-cluster/serviceaccounts.json" 'map(select(.namespace | test("^(kube-system|gke-.*|gmp-.*)$")))'
      subject_grant other-cluster "$(user_subject ops-bot@example-project.iam.gserviceaccount.com)" get "" configmaps "" default ""
      run
      want_status 2 "another cluster listing no ServiceAccount outside its system namespaces"
      want_text "UNKNOWN live: Workload Identity on $project/us-east1/other-cluster: the cluster lists no ServiceAccount outside its system namespaces, though every cluster has default/default" \
        "another cluster listing no ServiceAccount outside its system namespaces"
      ;;
  esac
}
if matrix ba; then
  each saw_nothing_row ancestors accounts
  passed "(ba) a get-ancestors answer of [], and a cluster listing no ServiceAccount outside its system namespaces, each read UNKNOWN"
fi

missing_part_row() {
  local script report="$temporary_dir/bc-$1.json"
  base_world
  script="$(script_copy "bc-$1")"
  rm "$(dirname "$script")/operator-token-minters/$1"
  run_script="$script" run --report "$report"
  want_status 2 "a copy without $1"
  want_text "UNKNOWN run: the parts $1 of " "a copy without $1"
  jq -e --arg p "$1" '.findings == [] and any(.unknown[]; .step == "run" and (.reason | contains($p)))' "$report" >/dev/null 2>&1 ||
    fail "a copy without $1: the report does not hold the UNKNOWN run: $(cat "$report" 2>&1)"
}
if row bc; then
  each missing_part_row output.sh analysis.jq
  passed "(bc) a copy missing output.sh or analysis.jq prints UNKNOWN run naming it, reports it, and exits 2"
fi

allowance_row() {
  local report="$temporary_dir/allowances.json"
  base_world
  case "$1" in
    not-an-agent)
      run --service-agent "$worker_gsa"
      want_status 2 "--service-agent naming an agent's own account"
      want_text "operator-token-minters: --service-agent takes a Google service agent, service-<number>@gcp-sa-<product>.iam.gserviceaccount.com; one of its values is not one" \
        "--service-agent naming an agent's own account"
      ! has_prefix "$worker_gsa" || fail "the usage error printed the value given: $worker_gsa"
      ;;
    written)
      edge_member
      edit "$world/fleet.json" '.memberships = [.memberships[] | select(.id == "edge")]'
      run --report "$report" --service-agent "service-$number@gcp-sa-cloudbuild.iam.gserviceaccount.com" --rbac-only-member edge --fleet none \
        --credentials-arg=--internal-ip
      jq -e --arg agent "service-$number@gcp-sa-cloudbuild.iam.gserviceaccount.com" '.allowances == [
          {flag: "--service-agent", value: $agent}, {flag: "--rbac-only-member", value: "edge"}, {flag: "--fleet", value: "none"},
          {flag: "--credentials-arg", value: "--internal-ip"}]' "$report" >/dev/null ||
        fail "the report does not hold the four allowances the run was given: $(jq -c '.allowances // "absent"' "$report")"
      ;;
  esac
}
if row cj; then
  each allowance_row not-an-agent written
  passed "(cj) --service-agent refuses an address that is no Google service agent, and every allowance a run is given, --credentials-arg included, is written into --report"
fi

pasted_canary="eyJhbGciOiJFZERTQSJ9.PASTED-CANARY-5c1e.sig"
shaped_canary=PASTEDCANARY5C1E
shaped() {
  args=("$1" "$2") canary="$shaped_canary" what="the $item given as $1" want="operator-token-minters: $1 is "
  want_shape="; its value is shaped as a credential its issuer marks"
}
pasted_row() {
  local item="$1" own="$temporary_dir/co-$1" args=() full report want want_shape="" want_exit=2 where
  local canary=PASTED-CANARY-5c1e what="a pasted credential ($1)"
  base_world
  mkdir -p "$own"
  report="$own/report.json"
  case "$1" in
    alone) args=("$pasted_canary") want="operator-token-minters: argument " ;;
    unknown-flag) args=("--no-such-flag=$pasted_canary") want="operator-token-minters: unknown flag --no-such-flag" ;;
    rbac-render) args=("--$1" "$pasted_canary") want="UNKNOWN code: RBAC: --rbac-render entry 2 cannot be read" ;;
    iam-preview) args=("--$1" "$pasted_canary") want="UNKNOWN code: IAM: --iam-preview entry 2 cannot be read" ;;
    report) report="$own/$pasted_canary" want="operator-token-minters: no finding and nothing unknown: exit 0" want_exit=0 ;;
    report-unwritable) report="$own/$pasted_canary/report.json" want="operator-token-minters: --report cannot be written" ;;
    ghp-token) shaped --signing-secret "ghp_${shaped_canary}0123456789abcdefghij" ;;
    github-pat) shaped --signing-secret "github_pat_11${shaped_canary}abcdef_0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVW" ;;
    google-api-key) shaped --signing-secret "AIza${shaped_canary}0123456789abcdefghi" ;;
    slack-token) shaped --signing-secret "xoxb-${shaped_canary}-1234567890-abcdefghij" ;;
    aws-access-key-id) shaped --secret "AKIA${shaped_canary}" ;;
    *) args=("--$1" "$pasted_canary") want="operator-token-minters: --$1 " ;;
  esac
  mapfile -t full < <(full_args)
  status=0
  (cd "$own" && env PATH="$fake_bin:$PATH" OPERATOR_MINTERS_WORLD="$world" TMPDIR="$temporary_dir" bash "$check" "${full[@]}" \
    --report "$report" ${args[@]+"${args[@]}"} >"$own/stdout" 2>"$own/stderr") || status=$?
  output="$(cat "$own/stdout" "$own/stderr")"
  for where in stdout stderr; do
    ! grep -qF -- "$canary" "$own/$where" || fail "$what is in $where: $(grep -F -- "$canary" "$own/$where")"
  done
  [ ! -f "$report" ] || ! grep -qF -- "$canary" "$report" || fail "$what is in --report: $(cat "$report")"
  want_text "$want" "$what"
  [ -z "$want_shape" ] || want_text "$want_shape" "$what"
  want_status "$want_exit" "$what"
}
if row co; then
  each pasted_row alone unknown-flag project pool-project cluster location namespace service-account gsa agent-namespace \
    broker-account broker-workload sql-instance db-secret broker-state signing-secret secret rbac-only-member credentials-arg \
    analysis-scope fleet service-agent guarded rbac-render iam-preview report report-unwritable
  passed "(co) a text pasted alone, as a name flag's value of another form or as a file flag's file is printed in neither stdout, stderr nor --report"
fi

printed_secret_data() { has_prefix "SECRET-DATA-CANARY-7f3a" || has_prefix "$(printf '%s' SECRET-DATA-CANARY-7f3a | base64)"; }

if row cp; then
  base_world
  jq -n '[{namespace: "envoy-operator", name: "envoy-operator-token-legacy"}, {namespace: "secrets-broker", name: "secrets-broker-token-legacy"}]' \
    >"$world/clusters/operator-cluster/token-secrets.json"
  : >"$world/clusters/operator-cluster/token-secret-data"
  own_tmp="$temporary_dir/cp-tmp"
  mkdir -p "$own_tmp"
  mapfile -t cp_args < <(full_args)
  status=0
  output="$(env PATH="$fake_bin:$PATH" OPERATOR_MINTERS_WORLD="$world" TMPDIR="$own_tmp" bash "$check" "${cp_args[@]}" 2>&1)" || status=$?
  cp_failures=""
  responses="$world/clusters/operator-cluster/token-secret-responses"
  listed="$(if [ -e "$responses" ]; then wc -l <"$responses"; else echo 0; fi)"
  [ "$listed" -eq 2 ] || cp_failures+="the API server answered $listed lists of token Secrets, not one for each of the 2 guarded namespaces "
  data_paths="$(if [ -e "$responses" ]; then jq -r 'paths | select(.[-1] == "data") | map(tostring) | join(".")' "$responses" | sort -u | paste -sd ' '; fi)"
  [ -z "$data_paths" ] || cp_failures+="the API server's response to the list of token Secrets carried a data field: $data_paths "
  [ ! -e "$world/clusters/operator-cluster/secret-data-asked" ] ||
    cp_failures+="the check asked the API server for token Secrets whole, data included: $(tr '\n' ';' <"$world/clusters/operator-cluster/secret-data-asked") "
  [ ! -e "$world/clusters/operator-cluster/secret-data-in-work" ] ||
    cp_failures+="a token Secret's data was in the run's work directory: $(sort -u "$world/clusters/operator-cluster/secret-data-in-work" | sed "s|^$own_tmp/||" | tr '\n' ' ') "
  ! printed_secret_data || cp_failures+="the check printed a token Secret's data "
  [ -z "$cp_failures" ] || fail "$cp_failures"
  passed "(cp) the token Secrets of a guarded namespace are listed in the Table form: no response carries a data field, and no Secret's data is kept in the work directory or printed"
fi

if row cq; then
  each pasted_row ghp-token github-pat google-api-key slack-token aws-access-key-id
  passed "(cq) a credential of a name flag's form, shaped as a credential its issuer marks, is refused, naming the flag, and printed in neither stdout, stderr nor --report"
fi

if row cr; then
  base_world
  jq -n '[{namespace: "envoy-operator", name: "envoy-operator-token-legacy"}, {namespace: "secrets-broker", name: "secrets-broker-token-legacy"}]' \
    >"$world/clusters/operator-cluster/token-secrets.json"
  : >"$world/clusters/operator-cluster/token-secrets-no-table"
  : >"$world/clusters/operator-cluster/token-secret-data"
  run
  for ns in envoy-operator secrets-broker; do
    want_rbac_unknown "the API server's list of token Secrets in $ns came without the Table's columns NAME TYPE DATA AGE, so it was not the Table form: a server that cannot make the Table sends the Secrets whole, data included, which kubectl read though it printed none" \
      "the list of $ns's token Secrets answered without the Table"
  done
  responses="$world/clusters/operator-cluster/token-secret-responses"
  if [ ! -e "$responses" ] || ! jq -e -s 'any(.[].items[]?; has("data"))' "$responses" >/dev/null; then
    fail "the world's server sent no token Secret's data, so the row does not hold the case its comment names"
  fi
  ! printed_secret_data || fail "the check printed a token Secret's data"
  passed "(cr) a list of token Secrets that kubectl prints without the Table's columns reads UNKNOWN for its namespace, and the RBAC step does not pass"
fi

if row cs; then
  base_world
  cap=16384 cap_bin="$temporary_dir/cs-bin" real_jq="$(command -v jq)"
  mkdir -p "$cap_bin"
  printf '#!/usr/bin/env bash\nfor arg in "$@"; do\n  [ "${#arg}" -le %s ] || { echo "bash: %s: Argument list too long" >&2; exit 126; }\ndone\nexec %q "$@"\n' \
    "$cap" "$real_jq" "$real_jq" >"$cap_bin/jq"
  chmod +x "$cap_bin/jq"
  edit "$world/clusters/operator-cluster/serviceaccounts.json" '. + [range(150) | {namespace: "bulk", name: "account-\(.)"}]'
  echo bulk >>"$world/clusters/operator-cluster/namespaces"
  principals="$(jq -c '[.[] | "system:serviceaccount:\(.namespace):\(.name)" as $u
    | {principal: $u, user: $u, groups: ["system:serviceaccounts", "system:serviceaccounts:\(.namespace)", "system:authenticated"]}]' \
    "$world/clusters/operator-cluster/serviceaccounts.json")"
  [ "${#principals}" -gt "$cap" ] || fail "the world's principals are ${#principals} characters, no more than the $cap a jq argument holds here, so the row tests nothing"
  PATH="$cap_bin:$PATH" run
  ! has_prefix "UNKNOWN" || fail "a cluster whose principals and rights pass a command line's argument read UNKNOWN"
  want_status 0 "a cluster whose principals and rights pass a command line's argument"
  accounts="$(sed -n 's/^PASS live: RBAC on operator-cluster: [0-9]* principals (\([0-9]*\) ServiceAccounts outside the system namespaces.*/\1/p' <<<"$output")"
  [ "${accounts:-0}" -gt 150 ] || fail "the RBAC step reviewed ${accounts:-no} ServiceAccounts outside the system namespaces, not the world's 150 more"
  passed "(cs) a cluster whose principals and rights each pass a command line's argument is reviewed whole, and exits 0"
fi

broken_rights_row() {
  local script lib want
  base_world
  script="$(script_copy "cv-$1")"
  lib="$(dirname "$script")/operator-token-minters"
  case "$1" in
    custom-*) want="the rights on the custom resources could not be built, so none is reviewed: " ;;
    binding-*) want="the rights of the namespaces that hold a RoleBinding could not be built, so none is reviewed or read from the cluster's roles: " ;;
  esac
  case "$1" in
    custom-empty) echo 'empty' >"$lib/custom-rights.jq" ;;
    custom-error) echo 'error("a part broken by the test")' >"$lib/custom-rights.jq" ;;
    binding-empty) echo 'empty' >"$lib/binding-rights.jq" ;;
    binding-error) echo 'error("a part broken by the test")' >"$lib/binding-rights.jq" ;;
  esac
  run_script="$script" run
  want_rbac_unknown "$want" "a broken part of the rights ($1)"
  case "$1" in
    binding-*)
      want_text "UNKNOWN code: RBAC: the rights of the namespaces the renders' RoleBindings are in could not be built" \
        "a broken part of the rights ($1), in the code step"
      ! has_prefix "PASS code: RBAC: " || fail "a broken part of the rights ($1): the code step passed without the binding rights"
      ;;
  esac
}
if matrix cv; then
  each broken_rights_row custom-empty custom-error binding-empty binding-error
  passed "(cv) a part that builds the custom resources' rights or the binding namespaces' rights and fails, or prints nothing, reads UNKNOWN naming it, exits 2, and the RBAC step does not pass; a broken binding-rights.jq reads UNKNOWN in the code step too, which does not pass"
fi

if row cx; then
  base_world
  script="$(script_copy cx)"
  echo 'empty' >"$(dirname "$script")/operator-token-minters/webhook-backends.jq"
  run_script="$script" run
  want_status 2 "with_rights handed an empty webhook list"
  want_text "with_rights takes two JSON arrays, and was given: , [" "with_rights handed an empty webhook list"
  want_text "UNKNOWN run: the run stopped before its end" "with_rights handed an empty webhook list"
  ! has_prefix "PASS live: RBAC on operator-cluster: " || fail "with_rights handed an empty webhook list: the RBAC step passed"
  passed "(cx) with_rights handed an empty rights value (a webhook list built as nothing) refuses it and stops the run, UNKNOWN, exit 2"
fi

quiet_pipes() {
  awk '
    function stops(text, words, n, i) {
      n = split(text, words, /[[:space:]]+/)
      for (i = 1; i <= n; i++) {
        if (words[i] == "--") return 0
        if (words[i] ~ /^--(quiet|silent|max-count)/) return 1
        if (words[i] ~ /^-[[:alnum:]]*[qm]/) return 1
      }
      return 0
    }
    FNR == 1 { follows = 0 }
    /^[[:space:]]*#/ { follows = 0; next }
    {
      text = $0
      found = follows && match(text, /^[[:space:]]*grep[[:space:]][^|;&)]*/) && stops(substr(text, RSTART, RLENGTH))
      rest = text
      while (!found && match(rest, /(^|[^|])\|[[:space:]]*grep[[:space:]][^|;&)]*/)) {
        found = stops(substr(rest, RSTART, RLENGTH))
        rest = substr(rest, RSTART + RLENGTH)
      }
      if (found) print FILENAME ":" FNR ": " text
      follows = text ~ /[^|]\|[[:space:]]*$/
    }' "$@"
}
if row da; then
  mapfile -t sources < <(printf '%s\n' "$check" "$(dirname "$check")"/operator-token-minters/*.sh \
    "$script_dir/operator-token-minters.test.sh" "$script_dir"/operator-token-minters/test-*.sh | sort -u)
  found="$(quiet_pipes "${sources[@]}")"
  [ -z "$found" ] || fail "a status is read from a pipe into a grep that stops early, which pipefail and SIGPIPE can turn into no match; read its input through a process substitution or a here-string: $found"
  control=quiet-pipes-control.sh p='|'
  printf '%s\n' "cut -f7 \"\$file\" $p grep -qxF -- \"\$subject\" || echo none" \
    "awk '{ print }' \"\$file\" $p" "  grep -m 1 -F -- \"\$subject\"" \
    "grep -qxF -- \"\$subject\" < <(cut -f7 \"\$file\")" \
    "[ -n \"\$subject\" ] || grep -q x \"\$file\"" >"$temporary_dir/$control"
  found="$(cd "$temporary_dir" && quiet_pipes "$control" | cut -d: -f1,2 | tr '\n' ' ')"
  [ "$found" = "$control:1 $control:3 " ] ||
    fail "quiet_pipes found ${found:-nothing} in its control, where lines 1 and 3 alone pipe into a grep that stops early"
  passed "(da) no line of the check, its parts or this test pipes into a grep that stops early (-q or -m) for its status; the control finds both forms and neither allowed one"
fi

if row db; then
  base_world
  cluster_admin operator-cluster "$(sa_subject legion worker)"
  script="$(script_copy db)"
  plant "$(dirname "$script")/operator-token-minters/reviews.sh" "  awk -F\"\$US\" '\$1 != \"witness\" && " \
    "  small_awk -F\"\$US\" '\$1 != \"witness\" && "
  printf '%s\n' 'small_awk() { (ulimit -f 2 && exec awk "$@"); }' >>"$(dirname "$script")/operator-token-minters/reviews.sh"
  run_script="$script" run
  want_rbac_unknown "the reviews to judge could not be picked out of the API server's answer (awk exited " \
    "a pick of the reviews to judge stopped by a file size limit"
  passed "(db) a pick of the reviews to judge that stops part way reads UNKNOWN naming it, exits 2, and the RBAC step does not pass"
fi

df_runs="$script_dir/testdata/operator-token-minters-runs"
df_differ() {
  local output="$3" gave
  gave="$(recorded_differ)"
  [ "$gave" = "$4" ] || df_wrong+=$'\n'"  $1 $2 gave '$gave'; it should give '$4'"
}
df_without() { awk -v prefix="$2" '!cut && index($0, prefix) == 1 { cut = 1; next } { print }' <<<"$1"; }
if row df; then
  df_wrong=""
  for df_run in "exit0-row-a.txt 0 0" "exit1-one-finding-row-u.txt 1 0" "exit1-53-findings-row-b.txt 53 0" \
    "exit1-findings-and-unknowns-row-fb.txt 6 2" "exit2-one-unknown-row-h.txt 0 1" "exit2-ten-unknowns-row-ba.txt 0 10"; do
    read -r df_file df_findings df_unknowns <<<"$df_run"
    df_text="$(<"$df_runs/$df_file")"
    df_differ "$df_file" "as captured" "$df_text" ""
    [ "$df_findings" -eq 0 ] || df_differ "$df_file" "with its first FINDING line deleted" "$(df_without "$df_text" 'FINDING ')" \
      "the last line counts $df_findings finding(s) and $df_unknowns unknown; the run printed $((df_findings - 1)) FINDING and $df_unknowns UNKNOWN lines"
    [ "$df_unknowns" -eq 0 ] || df_differ "$df_file" "with its first UNKNOWN line deleted" "$(df_without "$df_text" 'UNKNOWN ')" \
      "the last line counts $df_findings finding(s) and $df_unknowns unknown; the run printed $df_findings FINDING and $((df_unknowns - 1)) UNKNOWN lines"
  done
  df_text="$(<"$df_runs/exit0-row-a.txt")"
  df_differ exit0-row-a.txt "with a line 'FINDING x: y' added before its last line" "${df_text%$'\n'*}"$'\n'"FINDING x: y"$'\n'"${df_text##*$'\n'}" \
    "the last line counts 0 finding(s) and 0 unknown; the run printed 1 FINDING and 0 UNKNOWN lines"
  for df_run in "stopped-before-end-row-al.txt=operator-token-minters: stopped before its end, 1 unknown: exit 2" \
    "no-step-ran-row-bc.txt=operator-token-minters: no step ran, 1 unknown: exit 2" \
    "report-unwritable-row-co.txt=operator-token-minters: --report cannot be written" \
    "usage-error-row-al.txt=  --report FILE              also write the result as JSON"; do
    df_text="$(<"$df_runs/${df_run%%=*}")"
    df_differ "${df_run%%=*}" "as captured" "$df_text" "the run did not reach the exit block; its last line is '${df_run#*=}'"
  done
  df_prefix="FINDING serviceAccount:perm-1@$project.iam.gserviceaccount.com: "
  df_suffix=" on $gsa_res through roles/iam.serviceAccountUser, granted at $gsa_res"
  df_apart="${df_prefix}iam.serviceAccountKeys.create on $gsa_res through roles/iam.serviceAccountKeyAdmin, granted at $gsa_res"
  df_apart+=$'\n'"FINDING serviceAccount:perm-2@$project.iam.gserviceaccount.com: iam.serviceAccounts.actAs$df_suffix"
  if df_said="$(output="$df_apart" && want_line_with "$df_prefix" "$df_suffix" "the control" 2>&1)"; then
    df_wrong+=$'\n'"  want_line_with passed an output with the prefix on one line and the suffix on another"
  elif [[ $df_said != *"FAIL: the control: no line starting '$df_prefix' and ending '$df_suffix'"* ]]; then
    df_wrong+=$'\n'"  want_line_with failed the prefix and the suffix on two lines, saying: $df_said"
  fi
  df_said="$(output="$df_apart"$'\n'"${df_prefix}iam.serviceAccounts.actAs$df_suffix" &&
    want_line_with "$df_prefix" "$df_suffix" "the control" 2>&1)" ||
    df_wrong+=$'\n'"  want_line_with failed a line holding both its prefix and its suffix, saying: $df_said"
  df_member="serviceAccount:perm-1@$project.iam.gserviceaccount.com"
  df_signjwt="iam.serviceAccounts.signJwt on $gsa_res through projects/$project/roles/only.iam.serviceAccounts.signJwt, granted at $gsa_res"
  df_signblob="iam.serviceAccounts.signBlob on $gsa_res through projects/$project/roles/only.iam.serviceAccounts.signBlob, granted at $gsa_res"
  if df_said="$(OWN_FINDINGS=("$df_member"$'\t'"$df_signjwt" "$df_member"$'\t'"$df_signblob") && want_own_principals "the control" 2>&1)"; then
    df_wrong+=$'\n'"  want_own_principals passed two entries on $df_member"
  elif [[ $df_said != *"FAIL: the control: two entries of OWN_FINDINGS share the principal $df_member"$'\n'* ]]; then
    df_wrong+=$'\n'"  want_own_principals failed two entries on one principal, saying: $df_said"
  fi
  df_said="$(OWN_FINDINGS=("$df_member"$'\t'"$df_signjwt" "serviceAccount:perm-2@$project.iam.gserviceaccount.com"$'\t'"$df_signblob") &&
    want_own_principals "the control" 2>&1)" ||
    df_wrong+=$'\n'"  want_own_principals failed two entries on two principals, saying: $df_said"
  [ -z "$df_wrong" ] || fail "(df) want_recorded's reading of the ten outputs, or a helper's control, went wrong:$df_wrong"
  passed "(df) want_recorded reads the check's last line and its FINDING and UNKNOWN lines as ten real outputs hold them: the counts stand on each output that reaches the exit block, a deleted or added line is named, and an output that ends elsewhere is named by its last line"
fi

each_probe() {
  local dir="$temporary_dir/dg" look mark found
  : >"$dir/running-$1"
  for look in 1 2 3 4 5; do
    [ "$look" -eq 1 ] || sleep 0.1
    found=""
    for mark in "$dir"/running-*; do
      [ "$mark" = "$dir/running-$1" ] || [ ! -e "$mark" ] || found+=" ${mark##*/running-}"
    done
    printf '%s\n' "${found# }" >>"$dir/saw-$1"
  done
  rm "$dir/running-$1"
}
if row dg; then
  dg_bound=$((slots < 8 ? slots : 8))
  mkdir "$temporary_dir/dg"
  dg_count=$((dg_bound + 1 > 3 ? dg_bound + 1 : 3))
  dg_items=()
  for ((dg_i = 1; dg_i <= dg_count; dg_i++)); do dg_items+=("p$dg_i"); done
  each each_probe "${dg_items[@]}"
  dg_over=""
  for dg_item in "${dg_items[@]}"; do
    dg_most=""
    while IFS= read -r dg_look; do
      read -ra dg_names <<<"$dg_look"
      read -ra dg_most_names <<<"$dg_most"
      [ "${#dg_names[@]}" -le "${#dg_most_names[@]}" ] || dg_most="$dg_look"
    done <"$temporary_dir/dg/saw-$dg_item"
    read -ra dg_most_names <<<"$dg_most"
    [ "${#dg_most_names[@]}" -lt "$dg_bound" ] || dg_over+="; $dg_item saw ${dg_most// / and } running at once"
  done
  [ -z "$dg_over" ] ||
    fail "each ran more of a row's items at once than min(8, OPERATOR_MINTERS_TEST_SLOTS), $dg_bound, lets run: ${dg_over#; }"
  passed "(dg) each runs at most min(8, OPERATOR_MINTERS_TEST_SLOTS) items at once, one at a time under one slot"
fi
