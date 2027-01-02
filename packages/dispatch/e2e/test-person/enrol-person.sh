#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: enrol-person.sh <issuer.json> <email> [--outside-group] [--other-realm]

Enrol one person at the server that start-issuer.sh started: an account with a password made at
random for this run, a verified email, and membership of the group Dispatch admits. Print one
line of JSON for move.sh: {"issuer", "email", "login", "subject", "password_file", "in_group"}.

<issuer.json> is a file that holds the line start-issuer.sh printed. The password is written
to password_file (mode 0600) and is in no argument and no output.

--outside-group enrols the account without the group. --other-realm enrols it at the second
issuer that start-issuer.sh serves, which Dispatch does not trust.
EOF
}

[[ $# -ge 2 && $1 != -* && $2 != -* ]] || {
  usage
  exit 2
}
issuer_file=$1
email=$2
shift 2
in_group=true
other_realm=false
for option in "$@"; do
  case "$option" in
    --outside-group) in_group=false ;;
    --other-realm) other_realm=true ;;
    *)
      usage
      exit 2
      ;;
  esac
done
[[ $email =~ ^[^@[:space:]]+@[^@[:space:]]+\.[^@[:space:]]+$ ]] || {
  echo "enrol-person.sh: $email is not an email address" >&2
  exit 2
}

read_field() { jq -er --arg f "$1" '.[$f]' "$issuer_file"; }
dir="$(read_field dir)"
base="$(read_field base)"
issuer="$(read_field issuer)"
group="$(read_field group)"
provider="$(read_field provider)"
realm="${issuer##*/}"
if [[ $other_realm == true ]]; then
  issuer="$(read_field other_issuer)"
  realm="${issuer##*/}"
fi
email="$(printf '%s' "$email" | tr '[:upper:]' '[:lower:]')"
login="${provider}_$email"

work="$(mktemp -d "$dir/people/enrol.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

curl -fsS --max-time 30 -o "$work/admin-token.json" \
  --data-urlencode grant_type=password --data-urlencode client_id=admin-cli \
  --data-urlencode username=admin --data-urlencode "password@$dir/admin-password" \
  "$base/realms/master/protocol/openid-connect/token"
(umask 077 && jq -r '"Authorization: Bearer " + .access_token' "$work/admin-token.json" >"$work/admin-auth")

password_file="$dir/people/$realm-$email.password"
if [[ -e $password_file ]]; then
  echo "enrol-person.sh: $email is already enrolled at $issuer" >&2
  exit 1
fi
(umask 077 && python3 -c 'import secrets; print(secrets.token_urlsafe(24), end="")' >"$password_file")

groups='[]'
[[ $in_group == false ]] || groups="$(jq -cn --arg g "/$group" '[$g]')"
(umask 077 && jq -n --arg username "$login" --arg email "$email" --argjson groups "$groups" \
  --rawfile password "$password_file" \
  '{username: $username, email: $email, emailVerified: true, enabled: true, firstName: "Test",
    lastName: "Person", requiredActions: [], groups: $groups,
    credentials: [{type: "password", value: $password, temporary: false}]}' >"$work/user.json")

status="$(curl -sS --max-time 30 -o "$work/answer" -D "$work/headers" -w '%{http_code}' \
  -H "@$work/admin-auth" -H 'Content-Type: application/json' --data-binary "@$work/user.json" \
  "$base/admin/realms/$realm/users")"
if [[ $status != 201 ]]; then
  rm -f -- "$password_file"
  echo "enrol-person.sh: Keycloak answered $status to the enrolment of $email: $(cat "$work/answer")" >&2
  exit 1
fi
location="$(awk 'tolower($1) == "location:" { sub(/\r$/, "", $2); print $2 }' "$work/headers")"
subject="${location##*/}"
[[ -n $subject ]] || {
  echo "enrol-person.sh: Keycloak named no account for $email" >&2
  exit 1
}

jq -cn --arg issuer "$issuer" --arg email "$email" --arg login "$login" --arg subject "$subject" \
  --arg password_file "$password_file" --argjson in_group "$in_group" \
  '{issuer: $issuer, email: $email, login: $email, username: $login, subject: $subject,
    password_file: $password_file, in_group: $in_group}'
