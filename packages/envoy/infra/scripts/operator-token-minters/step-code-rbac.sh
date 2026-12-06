# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/step-code-rbac.sh: the step "code: RBAC". Sourced by
# operator-token-minters.sh, whose header says what each step checks.
# --- code: RBAC ---
# declared_finding PRINCIPAL DETAIL ID: one grant the renders declare (ID, the binding) is a finding;
# fence_settle (broker-fence.sh) finds the grants the fence would have credited the same way.
declared_finding() { finding "$1" "$2, declared by $3" "$2" "$(operator_res)" "$2" "$3"; }
step="code: RBAC"
if [ "${#RBAC_RENDERS[@]}" -eq 0 ]; then
  unknown "$step" "no --rbac-render: what the cluster's RBAC program declares is not read"
else
  # Each render is named by its flag and place (--rbac-render entry 2), never its file.
  readable=true n=0
  for file in "${RBAC_RENDERS[@]}"; do
    n=$((n + 1))
    [ -r "$file" ] && [ ! -d "$file" ] || { unknown "$step" "--rbac-render entry $n cannot be read"; readable=false; }
  done
  if [ "$readable" = true ]; then
    mark
    # Every right the live steps ask, outright or limited by name: the list, the guard rights with
    # the certificate chain's, the admission rights, the delete of the broker's pod fence when the
    # renders declare it (broker-fence.sh), and the writes of a binding or a role in each namespace a
    # render's RoleBinding is in (binding-rights.jq over the renders, as binding_rights reads a
    # cluster's bindings). A part of the chain goes to csr_part, so a principal is a finding for the
    # whole chain alone, as on a live cluster. Custom resources are each cluster's own, read live from
    # its discovery. When the build fails, the binding rights are none and the step reads UNKNOWN
    # naming them, unless a render is not JSON, which the read below names.
    # One jq reads the renders once for the fence read (when the fence is guarded), binding-rights.jq
    # and code-rbac.jq: each program's text is its file's, but for its `include` lines (made once,
    # first) and `inputs`, which gives the objects the renders hold, read once. It joins the rights as
    # join_rights does (CODE_BASE_RIGHTS, the gets of the token Secrets the Secret renders declare
    # (SECRET_RIGHTS, step-code-secrets.sh), the binding rights and, when the declared fence is
    # credited, the fence's writes) and prints each part after a tag, which the loop below splits.
    # When it fails, or the fence it took as credited is not (its digests differ from the
    # contract's), the separate reads below run, each printing its own error.
    merged_ok=false assume_fence=false render_ok=true binding_built=true
    printf '[%s,%s,%s]\n' "$CODE_BASE_RIGHTS" "$FENCE_WRITE_RIGHTS" "$SECRET_RIGHTS" >"$WORK/code-bases.json"
    br_prog="$(<"$LIB/binding-rights.jq")"
    cr_prog="$(<"$LIB/code-rbac.jq")"
    cr_prog="${cr_prog//include \"rec\";/}"
    cr_prog="${cr_prog//include \"broker-fence\";/}"
    if { renders_jq "$WORK/renders-merged.err" -r -n -L "$LIB" \
      --argjson fence_guarded "$FENCE_GUARDED" --argjson contract "$FENCE_CONTRACT" --argjson direct "$FENCE_DIRECT" \
      --slurpfile bases "$WORK/code-bases.json" \
      'include "rec"; include "broker-fence";
      [inputs | objs] as $objects
      | def _br: def inputs: $objects[]; '"$br_prog"$'\n'';
        def _cr($rights; $named_rights; $live; $fence): def inputs: $objects[]; '"$cr_prog"$'\n'';
        (try [_br] catch []) as $br_slurp
      | if is_one_array($br_slurp) | not then "" | halt_error(10) else . end
      | $br_slurp[0] as $code_binding
      | (if $fence_guarded then ($objects | fence_read($contract)) else null end) as $fence_read
      | ($fence_guarded and ($fence_read.state == "read")) as $assume_fence
      | ([$bases[0][0][], $bases[0][2][], $code_binding[], (if $assume_fence then $bases[0][1][] else empty end)] | once_by_key) as $code_rights
      | (if $assume_fence then ($contract | fence_of($direct)) else null end) as $fence_arg
      | (if $fence_guarded then "F\t\($fence_read | tojson)" else empty end),
        "A\t\($assume_fence)",
        (_cr([$code_rights]; [$code_rights]; false; $fence_arg) | "R\t\(.)"),
        "DONE"' >"$WORK/renders-merged.out"; } 2>/dev/null; then
      while IFS= read -r mline; do
        case "$mline" in
          F$'\t'*) printf '%s\n' "${mline#F$'\t'}" >"$WORK/fence-declared.json" ;;
          A$'\t'*) assume_fence="${mline#A$'\t'}" ;;
          R$'\t'*) printf '%s\n' "${mline#R$'\t'}" >&3 ;;
          DONE) merged_ok=true ;;
        esac
      done <"$WORK/renders-merged.out" 3>"$WORK/render.rec"
    fi
    if [ "$merged_ok" = true ] && [ "$FENCE_GUARDED" = true ]; then
      fence_verdict "$WORK/fence-declared.json" "the renders"
      FENCE_DECLARED="$FENCE_DIGEST" FENCE_DECLARED_WHY="$FENCE_WHY"
      # A digest mismatch makes FENCE_DECLARED empty after code-rbac.jq assumed it held.
      [ "$assume_fence" != true ] || [ -n "$FENCE_DECLARED" ] || merged_ok=false
    fi
    csr_reset
    if [ "$merged_ok" != true ]; then
      fence_declared
      code_binding='[]' binding_built=true
      if renders_jq "$WORK/code-binding.err" -n -c -L "$LIB" -f "$LIB/binding-rights.jq" >"$WORK/code-binding.json" &&
        read_rights "$WORK/code-binding.json" built; then
        code_binding="$built"
      else
        binding_built=false
      fi
      join_rights code_rights "$RIGHTS_DB" "$GUARD_RIGHTS" "$ADMISSION_CODE_RIGHTS" "$SECRET_RIGHTS" "$code_binding"
      [ -z "$FENCE_DECLARED" ] || join_rights code_rights "$code_rights" "$FENCE_WRITE_RIGHTS"
      # jq reads the renders from its stdin, so an error it prints names no file, and the rights from a
      # file, never its command line.
      printf '%s' "$code_rights" >"$WORK/code-rights.json"
      fence_declared_json
      if ! renders_jq "$WORK/render.err" -r -n --slurpfile rights "$WORK/code-rights.json" --slurpfile named_rights "$WORK/code-rights.json" \
        --argjson live false --argjson fence "$FENCE_DECLARED_JSON" -L "$LIB" -f "$LIB/code-rbac.jq" >"$WORK/render.rec"; then
        render_ok=false
      fi
    fi
    if [ "$render_ok" != true ]; then
      unknown "$step" "a render is not JSON: $(first_line "$WORK/render.err")"
    else
      [ "$binding_built" = true ] ||
        unknown "$step" "the rights of the namespaces the renders' RoleBindings are in could not be built, so a render's write of a binding or a role there is not read: $(first_line "$WORK/code-binding.err")"
      declared=0
      while IFS="$US" read -r -u 3 what id detail kind ns name policy residual; do
        case "$what" in
          empty) unknown "$step" "the renders declare no RoleBinding or ClusterRoleBinding (they hold $id objects), so they show nothing" ;;
          grant)
            declared=$((declared + 1))
            k8s_subject "$kind" "$ns" "$name"
            [ "$SUBJECT_OK" != true ] || continue
            # A grant whose use on the broker's pods the declared fence refuses waits on the live
            # step's read of the cluster's fence, which credits it or finds it (fence_settle).
            if [ -n "$policy" ]; then
              CODE_PENDING+=("$SUBJECT$US$detail$US$id$US$policy$US$residual")
            else
              csr_part "$SUBJECT" "$detail" "$id" || declared_finding "$SUBJECT" "$detail" "$id"
            fi
            ;;
          role)
            k8s_subject "$kind" "$ns" "$name"
            [ "$SUBJECT_OK" = true ] ||
              unknown "$step" "$id binds $SUBJECT to $detail, which the render does not hold (or aggregates), so the rights it gives are unknown"
            ;;
        esac
      done 3<"$WORK/render.rec"
      csr_chains ", declared by the renders" "$(operator_res)"
      if unchanged; then
        code_pass="the renders give the rights, the guard rights, the certificate chain and the admission rights, outright or by name, to no one but system namespaces and components and the operator's own account, no person among them ($declared grants read; custom resources are read live)"
        if [ "${#CODE_PENDING[@]}" -eq 0 ]; then
          pass "$step" "$code_pass"
        else
          CODE_PASS="$code_pass"
          census_quiet "its PASS waits on live: RBAC's read of the broker's pod fence (fence_settle)"
        fi
      fi
    fi
  fi
fi
