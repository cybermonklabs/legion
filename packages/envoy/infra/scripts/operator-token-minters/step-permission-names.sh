# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/step-permission-names.sh: the step "permission names". Sourced by
# operator-token-minters.sh, whose header says what each step checks.
# --- permission names ---
step="permission names"
mark
checked_names=("${CONTAINER_PERMISSIONS[@]}" "${GSA_PERMISSIONS[@]}" "${SQL_PERMISSIONS[@]}" "${FLEET_PERMISSIONS[@]}"
  "${IAM_WRITE_PERMISSIONS[@]}" "${DEPLOYMENT_MANAGER_PERMISSIONS[@]}" secretmanager.versions.access storage.objects.get)
# Gather the roles' descriptions in first-use order before the loop so one jq parses them all.
roles_order=()
declare -A roles_seen=()
for permission in "${checked_names[@]}"; do
  granting_role "$permission"
  if [ -z "${roles_seen[$GRANTING_ROLE]:-}" ]; then
    roles_seen[$GRANTING_ROLE]=1
    roles_order+=("$GRANTING_ROLE")
  fi
done
role_perms_batch "${roles_order[@]}"
declare -A roles_used=()
for permission in "${checked_names[@]}"; do
  granting_role "$permission"
  role="$GRANTING_ROLE"
  if [ -z "${roles_used[$role]:-}" ]; then
    roles_used[$role]="read"
    if ! role_perms "$role"; then
      roles_used[$role]=failed
      unknown "$step" "$ROLE_ERROR"
    fi
  fi
  [ "${roles_used[$role]}" != failed ] || continue
  role_file "$role"
  role_listed "$permission" ||
    unknown "$step" "$permission is not in $role's includedPermissions, so no check that names it can find a holder"
done
if unchanged; then
  # The roles in sort's order, joined by ", " (each line break, then each space, as `paste -sd ' '`
  # and `sed 's/ /, /g'` join them), with no process but sort.
  sort_keys roles_used
  roles_text="${SORTED_KEYS//$'\n'/ }"
  pass "$step" "each of the ${#checked_names[@]} permission names the IAM steps ask about is in the role that grants it (${roles_text// /, })"
fi
