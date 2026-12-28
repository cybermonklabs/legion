#!/bin/bash
# Only this init container mounts the volume root. The server mounts its private child read-only.
set +x
set -euo pipefail
umask 077
export PATH=/usr/bin:/bin LC_ALL=C OPENSSL_CONF=/dev/null

refuse() { printf 'PREVIEW-TLS-FAILED %s\n' "$1" >&2; exit 2; }
fail() { printf 'PREVIEW-TLS-FAILED %s\n' "$1" >&2; exit 1; }

[[ $# == 2 ]] || refuse 'supply the exact TLS hostname and mounted TLS volume root'
readonly host=$1 volume=$2
[[ $EUID == 1000 && $(id -g) == 1000 ]] || refuse 'expected uid and gid 1000'
label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
[[ ${#host} -le 253 && $host =~ ^($label\.)+$label$ ]] || refuse 'expected one exact DNS hostname'
if ! [[ ${PREVIEW_DEADLINE:-} =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$ ]] ||
  ! deadline=$(date -u -d "$PREVIEW_DEADLINE" +%s 2>/dev/null); then
  refuse 'PREVIEW_DEADLINE must be the original UTC expiry'
fi
(( deadline > EPOCHSECONDS )) || refuse 'the preview deadline has expired'

[[ $volume == /etc/s7a-tls-volume && -d $volume && -w $volume && -r $volume && -x $volume &&
  $(realpath -e -- "$volume" 2>/dev/null) == "$volume" ]] && mountpoint -q -- "$volume" ||
  refuse 'expected the dedicated writable TLS volume root'
volume_owner=$(stat -c '%u:%g' -- "$volume" 2>/dev/null) || refuse 'cannot read TLS volume ownership'
[[ $volume_owner == 0:1000 || $volume_owner == 1000:1000 ]] || refuse 'unexpected TLS volume ownership'
shopt -s dotglob nullglob
contents=("$volume"/*)
(( ${#contents[@]} == 0 )) || refuse 'the TLS volume is not empty'

readonly tls=$volume/private
stage='' stage_id=''
mkdir -m 0700 -- "$tls" 2>/dev/null || refuse 'could not create a fresh private TLS directory'
child_id=$(stat -c '%d:%i' -- "$tls" 2>/dev/null) || fail 'could not identify the new TLS directory'
readonly child_id
outputs=(ca.crt tls.crt tls.key)
cleanup() {
  local result=$? name
  trap '' HUP INT TERM
  if [[ $(stat -c '%d:%i' -- "$tls" 2>/dev/null) == "$child_id" ]]; then
    if [[ -n $stage_id && $(stat -c '%d:%i' -- "$stage" 2>/dev/null) == "$stage_id" ]]; then
      if (( result != 0 )); then
        for name in "${outputs[@]}"; do
          if [[ ! -L $tls/$name && $stage/$name -ef $tls/$name ]]; then
            rm -f -- "$tls/$name" 2>/dev/null || result=1
          fi
        done
      fi
      rm -rf -- "$stage" 2>/dev/null || result=1
    fi
    if (( result != 0 )); then rmdir -- "$tls" 2>/dev/null || result=1; fi
  fi
  exit "$result"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# A setgid EmptyDir root can pass that bit to the new directory. Leave the root untouched.
[[ -d $tls && ! -L $tls ]] || refuse 'expected a real private TLS directory'
case $(stat -c '%u:%g:%a' -- "$tls" 2>/dev/null) in
  1000:1000:700) ;;
  1000:1000:2700) chmod g-s -- "$tls" 2>/dev/null || fail 'could not clear inherited setgid' ;;
  *) refuse 'insecure private TLS directory ownership or permissions' ;;
esac
[[ $(stat -c '%d:%i:%u:%g:%a' -- "$tls" 2>/dev/null) == "$child_id:1000:1000:700" ]] ||
  refuse 'private TLS directory must be owned by uid/gid 1000 and have mode 0700'
cd -P -- "$tls" 2>/dev/null || fail 'could not enter the private TLS directory'
[[ $PWD == "$tls" && $(stat -c '%d:%i' -- . 2>/dev/null) == "$child_id" ]] ||
  refuse 'the private TLS directory changed'
stage_name=$(mktemp -d -- .provision.XXXXXXXX 2>/dev/null) || fail 'could not create the private staging directory'
stage=$tls/$stage_name
stage_id=$(stat -c '%d:%i' -- "$stage_name" 2>/dev/null) || fail 'could not identify the private staging directory'
readonly stage stage_id
cd -P -- "./$stage_name" 2>/dev/null || fail 'could not enter the private staging directory'
[[ $PWD == "$stage" && $(stat -c '%d:%i' -- . 2>/dev/null) == "$stage_id" &&
  $(stat -c '%d:%i' -- .. 2>/dev/null) == "$child_id" ]] ||
  fail 'the private staging directory changed'

# OpenSSL's local CA database, requests and private CA key never leave this directory.
cat > openssl.cnf <<EOF
[ ca ]
default_ca = preview
[ preview ]
database = index
new_certs_dir = .
serial = serial
private_key = ca.key
certificate = ca.crt
default_md = sha256
policy = subject
copy_extensions = none
[ subject ]
commonName = supplied
[ root ]
basicConstraints = critical,CA:TRUE,pathlen:0
keyUsage = critical,keyCertSign
subjectKeyIdentifier = hash
[ leaf ]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature
extendedKeyUsage = serverAuth
authorityKeyIdentifier = keyid:always
subjectAltName = DNS:$host
EOF
: > index
start=$(date -u +%Y%m%d%H%M%SZ)
end=$(date -u -d "@$deadline" +%Y%m%d%H%M%SZ)

run() {
  local action=$1
  shift
  "$@" >/dev/null 2>&1 || fail "could not $action"
}
request() {
  run 'create a certificate signing request' openssl req -config /dev/null -new \
    -newkey ec -pkeyopt ec_paramgen_curve:P-256 -noenc -subj "/CN=$1" -keyout "$2.key" -out "$2.csr"
}
issuer=(openssl ca -config openssl.cnf -batch -notext -rand_serial -startdate "$start" -enddate "$end")
request 'S7a disposable preview CA' ca
run 'issue the disposable CA certificate' "${issuer[@]}" -selfsign -extensions root -in ca.csr -out ca.crt
request "$host" tls
run 'issue the server leaf certificate' "${issuer[@]}" -extensions leaf -in tls.csr -out tls.crt
run 'remove the disposable CA private key' rm -- ca.key
run 'verify the exact server hostname and chain' openssl verify -check_ss_sig -purpose sslserver \
  -trusted ca.crt -verify_hostname "$host" tls.crt
fingerprint=$(openssl x509 -in ca.crt -noout -sha256 -fingerprint 2>/dev/null) || fail 'could not fingerprint the public CA'
fingerprint=${fingerprint#*=}
fingerprint=${fingerprint//:/}
[[ ${fingerprint,,} =~ ^[0-9a-f]{64}$ ]] || fail 'invalid public CA fingerprint'

# Publish without overwriting anything. If interrupted, cleanup removes only our own links.
for name in "${outputs[@]}"; do
  run 'publish a TLS output' ln -T -- "$name" "../$name"
done
printf 'PREVIEW-TLS-READY host=%s deadline=%s ca_sha256=%s\n' "$host" "$PREVIEW_DEADLINE" "${fingerprint,,}"
cat -- ca.crt
