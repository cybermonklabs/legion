# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

covers() {
  local check="$1" kind="$2" id="$3" in_project="$4"
  case "$kind" in organization | folder) return 0 ;; esac
  case "$check:$kind" in
    gke:project | dm:project | sql:project | dbsecret:project | state:project | signing:project) [ "${id#projects/}" = "$PROJECT" ] ;;
    gsa:project) [ "${id#projects/}" = "$GSA_PROJECT" ] ;;
    broker:project) [ "${id#projects/}" = "$BROKER_PROJECT" ] ;;
    fleet:project) [ "${id#projects/}" = "$POOL_PROJECT" ] ;;
    gsa:serviceaccount) [ "${id##*/}" = "$GSA" ] ;;
    broker:serviceaccount) [ "${id##*/}" = "$BROKER" ] ;;
    signing:secret)
      [ "${id##*/}" = "$SIGNING_SECRET" ] || return 1
      case "$id" in projects/*) in_project="${id#projects/}" in_project="${in_project%%/*}" ;; esac
      [ -z "$in_project" ] || [ "$in_project" = "$PROJECT" ] || [ "$in_project" = "${PROJECT_NUMBER:-}" ]
      ;;
    state:bucket) [ "${id#b/}" = "$BUCKET" ] ;;
    *) return 1 ;;
  esac
}
PROJECT_NUMBER="" PROJECT_NUMBER_ERROR=""
if [ -z "$PROJECT" ]; then
  PROJECT_NUMBER_ERROR="no --project"
elif ! have gcloud; then
  PROJECT_NUMBER_ERROR="gcloud is not on PATH"
elif ! gcloud projects describe "$PROJECT" --format=json --quiet >"$WORK/project.json" 2>"$WORK/project.err"; then
  PROJECT_NUMBER_ERROR="gcloud projects describe $PROJECT was refused (it needs resourcemanager.projects.get): $(first_line "$WORK/project.err")"
else
  PROJECT_NUMBER="$(jq -r '.projectNumber // ""' "$WORK/project.json" 2>/dev/null || true)"
  [ -n "$PROJECT_NUMBER" ] || PROJECT_NUMBER_ERROR="gcloud projects describe $PROJECT answered no projectNumber"
fi
CHECK_RESOURCE[signing]="//secretmanager.googleapis.com/projects/${PROJECT_NUMBER:-$PROJECT}/secrets/$SIGNING_SECRET"

step="code: IAM"
if [ "${#IAM_PREVIEWS[@]}" -eq 0 ]; then
  unknown "$step" "no --iam-preview: what the IAM programs declare is not read"
else
  mark
  : >"$WORK/preview.rec"
  n=0
  for file in "${IAM_PREVIEWS[@]}"; do
    n=$((n + 1))
    if [ ! -r "$file" ] || [ -d "$file" ]; then
      unknown "$step" "--iam-preview entry $n cannot be read"
      continue
    fi
    if ! jq -r --arg file "--iam-preview entry $n" -L "$LIB" -f "$LIB/code-iam.jq" <"$file" >>"$WORK/preview.rec" 2>"$WORK/preview.err"; then
      unknown "$step" "--iam-preview entry $n is not the JSON pulumi preview --json prints: $(first_line "$WORK/preview.err")"
    fi
  done
  while IFS="$US" read -r -u 3 what name permissions _; do
    [ "$what" = role ] || continue
    role_file "$name"
    printf '%s\n' "${permissions//,/$'\n'}" | sed '/^$/d' | sort -u >"$ROLE_FILE"
  done 3<"$WORK/preview.rec"
  judged=0
  while IFS="$US" read -r -u 3 what a b c d e f; do
    case "$what" in
      empty) unknown "$step" "$a lists no resource, so it shows nothing" ;;
      nosames) unknown "$step" "$a was made without --show-sames, so it leaves out every binding it does not change" ;;
      unknown) unknown "$step" "$a: the preview does not know its $b (it is computed when the program applies), so what it grants is unknown" ;;
      unread) unknown "$step" "$a: the check does not read $b, which can grant on the resources these checks are about" ;;
      binding)
        for check in "${CHECKS[@]}"; do
          [ -z "${CHECK_MISSING[$check]:-}" ] || continue
          covers "$check" "$a" "$b" "$c" || continue
          if ! role_perms "$d"; then
            unknown "$step" "$f grants $d, whose permissions are unknown: $ROLE_ERROR"
            continue
          fi
          role_granted "$check"
          granted="$GRANTED"
          [ -n "$granted" ] || continue
          judged=$((judged + 1))
          attached="$a:$b"
          [ "$a" != serviceaccount ] || attached="//iam.googleapis.com/projects/-/serviceAccounts/${b##*/}"
          iam_verdict "$check" "$e" "$d" "$attached" code
          case "$VERDICT" in ok | skip) continue ;; esac
          held "$check" "$granted"
          sentence="$HELD_TEXT on ${CHECK_RESOURCE[$check]} through $d, declared by $f$NOTE"
          case "$VERDICT" in
            finding) finding "$e" "$sentence" "$d" "${CHECK_RESOURCE[$check]}" "$HELD_LIST" "$attached" ;;
            unknown) unknown "$step" "$sentence" ;;
          esac
        done
        ;;
    esac
  done 3<"$WORK/preview.rec"
  if unchanged; then
    pass "$step" "the previews grant the checked permissions to no one but people, Google's service agents and the accounts allowed by name ($judged grants read; a group they name is judged by its members in the live steps)"
  fi
fi
