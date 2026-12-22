#!/bin/bash
# Run as uid/gid 1000. Requires OpenSSL and bubblewrap with user namespaces.
# The applicant runs with no network, no credentials and only its TLS mount writable.
set -euo pipefail
set +x
umask 077
export LC_ALL=C

readonly host=infra-1588-boundary-render-test.staging.theorem.dev
readonly other_host=other-preview.staging.theorem.dev
readonly entry=/opt/s7a/provision-private-tls.sh mount=/etc/s7a-private
readonly volume=/etc/s7a-tls-volume

fail() { printf 'private-tls-smoke: %s\n' "$1" >&2; exit 1; }
[[ $# == 0 || ( $# == 1 && $1 == --control-only ) ]] || fail 'usage: private-tls-smoke.sh [--control-only]'
[[ $(id -u) == 1000 && $(id -g) == 1000 ]] || fail 'run the witness as uid/gid 1000'
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

verify() {
  openssl verify -check_ss_sig -purpose sslserver -trusted "$1" -verify_hostname "$2" "$3"
}

verify_binding() {
  local ca=$1 leaf=$2 other_ca=$3
  verify "$ca" "$host" "$leaf" >/dev/null 2>&1 || fail 'expected host and root did not verify'
  if verify "$ca" "$other_host" "$leaf" >"$work/verify.log" 2>&1; then
    fail 'certificate verified for the wrong host'
  fi
  grep -q 'hostname mismatch' "$work/verify.log" || fail 'wrong-host control did not reach hostname verification'
  if verify "$other_ca" "$host" "$leaf" >"$work/verify.log" 2>&1; then
    fail 'certificate verified with the wrong root'
  fi
  grep -q 'unable to get local issuer certificate' "$work/verify.log" || fail 'wrong-root control did not reach issuer verification'
}

# Build an independent known-good chain and an unrelated root before checking for the applicant.
# The same verifier must accept the good chain and reject each one-field substitution.
control="$work/control"
mkdir "$control"
for name in issuer unrelated; do
  openssl req -config /dev/null -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 \
    -noenc -days 1 -subj "/CN=$name" -addext 'basicConstraints=critical,CA:TRUE' \
    -addext 'keyUsage=critical,keyCertSign' -keyout "$control/$name.key" -out "$control/$name.crt" \
    >/dev/null 2>&1 || fail 'could not generate the independent control root'
done
openssl req -config /dev/null -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -noenc \
  -subj "/CN=$host" -keyout "$control/leaf.key" -out "$control/leaf.csr" \
  >/dev/null 2>&1 || fail 'could not generate the independent control signing request'
printf 'basicConstraints=critical,CA:FALSE\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:%s\n' "$host" >"$control/leaf.ext"
openssl x509 -req -in "$control/leaf.csr" -CA "$control/issuer.crt" -CAkey "$control/issuer.key" \
  -set_serial 1 -days 1 -extfile "$control/leaf.ext" -out "$control/leaf.crt" \
  >/dev/null 2>&1 || fail 'could not sign the independent control leaf'
rm -- "$control/issuer.key" "$control/unrelated.key" "$control/leaf.key"
verify_binding "$control/issuer.crt" "$control/leaf.crt" "$control/unrelated.crt"
printf 'private-tls-smoke: independent chain verified; wrong hostname and wrong root rejected\n'
[[ $# == 0 ]] || exit 0

applicant="$(dirname -- "$(realpath -- "$0")")/provision-private-tls.sh"
[[ -f $applicant ]] || fail "missing applicant for $entry"
[[ -x $applicant ]] || fail "applicant for $entry is not executable"
command -v bwrap >/dev/null || fail 'bubblewrap is required to invoke the applicant at its installed path'

deadline=$(date -u -d '+10 minutes' +%FT%TZ)
invoke() {
  local as_uid=$1 source=$2 expires=$3 name=$4 target=$5 bind_at=${6:-$volume}
  timeout --kill-after=2 20 bwrap --unshare-all --die-with-parent --cap-drop ALL \
    --uid "$as_uid" --gid "$as_uid" --clearenv --setenv PATH /usr/bin:/bin \
    --setenv PREVIEW_DEADLINE "$expires" --ro-bind /usr /usr \
    --symlink usr/bin /bin --symlink usr/lib /lib --symlink usr/lib64 /lib64 \
    --dev /dev --proc /proc --remount-ro /proc --bind "$source" "$bind_at" \
    --ro-bind "$applicant" "$entry" --remount-ro / --chdir / \
    -- "$entry" "$name" "$target" >"$work/stdout" 2>"$work/stderr"
}

files() (
  shopt -s nullglob dotglob
  for file in "$1"/*; do printf '%s\n' "${file##*/}"; done
)

# Match the EmptyDir root after fsGroup adds setgid without removing world write.
volume_root="$work/tls-volume"
mkdir "$volume_root"
chmod 2777 "$volume_root"
tls="$volume_root/private"
[[ $(stat -c '%a:%g' "$volume_root") == 2777:1000 && -z $(files "$volume_root") ]] ||
  fail 'expected an empty setgid world-writable volume root'
status=0
invoke 1000 "$volume_root" "$deadline" "$host" "$volume" || status=$?
[[ $status == 0 ]] || fail "provisioning a fresh private child through $entry exited $status"
[[ ! -s $work/stderr ]] || fail 'successful provisioning wrote to standard error'
[[ $(files "$volume_root") == private ]] || fail 'found output outside the private child'
[[ $(stat -c '%a:%g' "$volume_root") == 2777:1000 ]] || fail 'the volume root permissions changed'
[[ -d $tls && ! -L $tls && $(stat -c '%a:%u:%g' "$tls") == 700:1000:1000 ]] ||
  fail 'expected a mode-0700 child owned by the provisioner'
[[ $(files "$tls") == $'ca.crt\ntls.crt\ntls.key' ]] || fail 'expected only the public CA, leaf certificate and leaf key'
for name in ca.crt tls.crt tls.key; do
  [[ -f $tls/$name && ! -L $tls/$name && -s $tls/$name ]] || fail "invalid output: $name"
done
[[ $(stat -c '%a:%u:%g:%h' "$tls/tls.key") == 600:1000:1000:1 ]] || fail 'leaf key is not private to the fixture user'
verify_binding "$tls/ca.crt" "$tls/tls.crt" "$control/unrelated.crt"
san=$(openssl x509 -in "$tls/tls.crt" -noout -ext subjectAltName 2>/dev/null) || fail 'could not read the leaf SAN'
[[ ${san##*$'\n'} =~ ^[[:space:]]+DNS:"$host"$ ]] || fail 'leaf must contain one exact DNS subject alternative name'
public_key=$(openssl pkey -in "$tls/tls.key" -pubout 2>/dev/null) || fail 'could not read the leaf public key from tls.key'
leaf_key=$(openssl x509 -in "$tls/tls.crt" -noout -pubkey 2>/dev/null) || fail 'could not read the leaf public key from tls.crt'
[[ $public_key == "$leaf_key" ]] || fail 'leaf key does not match the issued certificate'
for name in ca.crt tls.crt; do
  end=$(openssl x509 -in "$tls/$name" -noout -enddate 2>/dev/null) || fail "could not read $name expiry"
  end=$(date -u -d "${end#notAfter=}" +%s) || fail "could not parse $name expiry"
  (( end <= $(date -u -d "$deadline" +%s) )) || fail "$name lives beyond the original preview deadline"
done
fingerprint=$(openssl x509 -in "$tls/ca.crt" -noout -sha256 -fingerprint 2>/dev/null) || fail 'could not fingerprint the public CA'
fingerprint=${fingerprint#*=}
fingerprint=${fingerprint//:/}
[[ ${fingerprint,,} =~ ^[0-9a-f]{64}$ ]] || fail 'invalid CA fingerprint from OpenSSL'
{
  printf 'PREVIEW-TLS-READY host=%s deadline=%s ca_sha256=%s\n' "$host" "$deadline" "${fingerprint,,}"
  cat -- "$tls/ca.crt"
} >"$work/expected"
cmp -s "$work/expected" "$work/stdout" || fail 'stdout must contain only the exact ready marker and public CA PEM'
printf 'private-tls-smoke: verified the exact SAN, private key, isolated trust and original expiry\n'

refuse() {
  local label=$1 uid=$2 source=$3 expiry=$4 name=$5 target=$6 bind_at=${7:-$volume} before status=0
  before=$(files "$source")
  invoke "$uid" "$source" "$expiry" "$name" "$target" "$bind_at" || status=$?
  [[ $status == 2 && ! -s $work/stdout ]] || fail "$label did not refuse cleanly (exit $status)"
  grep -q '^PREVIEW-TLS-FAILED ' "$work/stderr" || fail "$label did not reach the applicant refusal"
  if grep -q 'PRIVATE KEY' "$work/stderr"; then fail "$label logged private key material"; fi
  [[ $(files "$source") == "$before" ]] || fail "$label changed the TLS mount"
  printf 'private-tls-smoke: refused %s\n' "$label"
}

empty="$work/empty"
mkdir "$empty"
chmod 2777 "$empty"
refuse 'invalid UTC deadline' 1000 "$empty" tomorrow "$host" "$volume"
refuse 'expired deadline' 1000 "$empty" 2000-01-01T00:00:00Z "$host" "$volume"
refuse 'wildcard hostname' 1000 "$empty" "$deadline" '*.staging.theorem.dev' "$volume"
refuse 'non-canonical TLS mount' 1000 "$empty" "$deadline" "$host" /etc
refuse 'root user' 0 "$empty" "$deadline" "$host" "$volume"
chmod 00700 "$empty"
printf 'keep me\n' >"$empty/.sentinel"
refuse 'non-empty mount' 1000 "$empty" "$deadline" "$host" "$mount" "$mount"
[[ $(cat -- "$empty/.sentinel") == 'keep me' ]] || fail 'the existing mount content changed'
insecure="$work/insecure"
mkdir -m 0777 "$insecure"
refuse 'world-writable mount' 1000 "$insecure" "$deadline" "$host" "$mount" "$mount"
[[ $(stat -c %a "$insecure") == 777 ]] || fail 'the insecure mount permissions changed'

precreated="$work/precreated"
mkdir "$precreated"
mkdir -m 0700 "$precreated/private"
chmod 2777 "$precreated"
before=$(stat -c '%d:%i:%a:%u:%g' "$precreated/private")
refuse 'precreated private directory' 1000 "$precreated" "$deadline" "$host" "$volume"
[[ $(stat -c '%d:%i:%a:%u:%g' "$precreated/private") == "$before" && -z $(files "$precreated/private") ]] ||
  fail 'the precreated private directory changed'

symlink="$work/symlink"
mkdir "$symlink"
mkdir -m 0700 "$symlink/elsewhere"
ln -s elsewhere "$symlink/private"
chmod 2777 "$symlink"
before=$(stat -c '%d:%i:%a:%u:%g' "$symlink/elsewhere")
refuse 'precreated private symlink' 1000 "$symlink" "$deadline" "$host" "$volume"
[[ $(readlink -- "$symlink/private") == elsewhere && ! -L $symlink/elsewhere &&
  $(stat -c '%d:%i:%a:%u:%g' "$symlink/elsewhere") == "$before" && -z $(files "$symlink/elsewhere") ]] ||
  fail 'the private symlink or its target changed'
