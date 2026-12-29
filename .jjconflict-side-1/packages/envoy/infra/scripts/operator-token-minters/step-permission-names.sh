# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
step="permission names"
mark
checked_names=("${CONTAINER_PERMISSIONS[@]}" "${GSA_PERMISSIONS[@]}" "${SQL_PERMISSIONS[@]}" "${FLEET_PERMISSIONS[@]}"
  "${IAM_WRITE_PERMISSIONS[@]}" "${DEPLOYMENT_MANAGER_PERMISSIONS[@]}" secretmanager.versions.access storage.objects.get)
roles_order=()
for permission in "${checked_names[@]}"; do
  granting_role "$permission"
  roles_order+=("$GRANTING_ROLE")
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
  sort_keys roles_used
  roles_text="${SORTED_KEYS//$'\n'/ }"
  pass "$step" "each of the ${#checked_names[@]} permission names the IAM steps ask about is in the role that grants it (${roles_text// /, })"
fi
