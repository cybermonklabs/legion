#!/bin/bash
# Init container for the disposable S7a preview. The server mounts the same volume read-only.
set +x
set -euo pipefail
umask 077
export PATH=/usr/bin:/bin LC_ALL=C OPENSSL_CONF=/dev/null

refuse() { printf 'PREVIEW-TLS-FAILED %s\n' "$1" >&2; exit 2; }
fail() { printf 'PREVIEW-TLS-FAILED %s\n' "$1" >&2; exit 1; }

[[ $# == 2 ]] || refuse 'supply the exact TLS hostname and mounted TLS directory'
readonly host=$1 tls=$2
[[ $EUID == 1000 && $(id -g) == 1000 ]] || refuse 'expected uid and gid 1000'
label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
[[ ${#host} -le 253 && $host =~ ^($label\.)+$label$ ]] || refuse 'expected one exact DNS hostname'
if ! [[ ${PREVIEW_DEADLINE:-} =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$ ]] ||
  ! deadline=$(date -u -d "$PREVIEW_DEADLINE" +%s 2>/dev/null); then
  refuse 'PREVIEW_DEADLINE must be the original UTC expiry'
fi
(( deadline > EPOCHSECONDS )) || refuse 'the preview deadline has expired'

[[ $tls == /etc/s7a-private && -d $tls && -w $tls && -r $tls && -x $tls &&
  $(realpath -e -- "$tls" 2>/dev/null) == "$tls" ]] && mountpoint -q -- "$tls" ||
  refuse 'expected the dedicated writable TLS mount'
read -r owner group mode < <(stat -c '%u %g %a' -- "$tls" 2>/dev/null) || refuse 'cannot read TLS mount ownership'
# The mount can be owned by the init user or by root with the pod's dedicated fsGroup.
[[ ( $owner == 0 || $owner == 1000 ) && $group == 1000 && $mode =~ ^[0-7]{3,4}$ ]] &&
  (( (8#$mode & 0002) == 0 )) || refuse 'insecure TLS mount ownership or permissions'
shopt -s dotglob nullglob
contents=("$tls"/*)
(( ${#contents[@]} == 0 )) || refuse 'the TLS mount is not empty'

stage=$(mktemp -d -- "$tls/.provision.XXXXXXXX") || fail 'could not create the private staging directory'
readonly stage
outputs=(ca.crt tls.crt tls.key)
cleanup() {
  local result=$? name
  trap '' HUP INT TERM
  if (( result != 0 )); then
    for name in "${outputs[@]}"; do
      if [[ $stage/$name -ef $tls/$name ]]; then rm -f -- "$tls/$name" || result=1; fi
    done
  fi
  rm -rf -- "$stage" || result=1
  exit "$result"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cd -- "$stage"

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
  run 'publish a TLS output' ln -T -- "$name" "$tls/$name"
done
printf 'PREVIEW-TLS-READY host=%s deadline=%s ca_sha256=%s\n' "$host" "$PREVIEW_DEADLINE" "${fingerprint,,}"
cat -- ca.crt
