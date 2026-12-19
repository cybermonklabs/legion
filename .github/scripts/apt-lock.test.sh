#!/usr/bin/env bash
# The apt lock library's parsers over APT's own captured output: the print-uris rows of Debian 12,
# Debian 13 and Ubuntu noble captures, the authenticated package records of the noble capture, the
# rows a lock holds, the sources a request names and the rows of a sources.lock. Each case runs the
# library's own functions on a fixture or on a copy of one with a single change; none runs apt or
# reaches the network. testdata/apt-lock/ubuntu-noble.amd64.print-uris.txt says how its capture ran.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
# shellcheck source=.github/scripts/apt-lock-lib.sh
source "$script_dir/apt-lock-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export LC_ALL=C
fixtures="$script_dir/testdata/apt-lock"
noble=20261218T000000Z

# run <command...>: sets `output` to its standard output and error and `status` to its exit code.
run() {
  status=0
  output=$("$@" 2>&1) || status=$?
}

refuses() { # refuses <case> <expected message> <command...>
  local name=$1 message=$2
  shift 2
  echo "case: $name"
  run "$@"
  check 'exits 1' "$(is "$status" 1)"
  check "names the refusal: $message" "$(contains "$output" "$message")"
}

accepts() { # accepts <case> <command...>
  local name=$1
  shift
  echo "case: $name"
  run "$@"
  check 'exits 0' "$(is "$status" 0)"
  if [ "$status" -ne 0 ]; then printf '%s\n' "$output"; fi
}

for architecture in amd64 arm64; do
  echo "case: real $architecture listener URIs retain identities with and without checksums"
  run apt_uri_rows "$fixtures/listener-runtime.$architecture.print-uris.txt"
  check 'exits 0' "$(is "$status" 0)"
  expected=$(cat <<ROWS
libssl3 3.0.22-1~deb12u2 $architecture libssl3_3.0.22-1~deb12u2_${architecture}.deb
openssl 3.0.22-1~deb12u2 $architecture openssl_3.0.22-1~deb12u2_${architecture}.deb
ca-certificates 20250419~deb12u2 all ca-certificates_20250419~deb12u2_all.deb
libbrotli1 1.0.9-2+deb12u1 $architecture libbrotli1_1.0.9-2+deb12u1_${architecture}.deb
libkrb5support0 1.20.1-2+deb12u5 $architecture libkrb5support0_1.20.1-2+deb12u5_${architecture}.deb
libk5crypto3 1.20.1-2+deb12u5 $architecture libk5crypto3_1.20.1-2+deb12u5_${architecture}.deb
libkeyutils1 1.6.3-2 $architecture libkeyutils1_1.6.3-2_${architecture}.deb
libkrb5-3 1.20.1-2+deb12u5 $architecture libkrb5-3_1.20.1-2+deb12u5_${architecture}.deb
libgssapi-krb5-2 1.20.1-2+deb12u5 $architecture libgssapi-krb5-2_1.20.1-2+deb12u5_${architecture}.deb
libsasl2-modules-db 2.1.28+dfsg-10+deb12u1 $architecture libsasl2-modules-db_2.1.28+dfsg-10+deb12u1_${architecture}.deb
libsasl2-2 2.1.28+dfsg-10+deb12u1 $architecture libsasl2-2_2.1.28+dfsg-10+deb12u1_${architecture}.deb
libldap-2.5-0 2.5.13+dfsg-5 $architecture libldap-2.5-0_2.5.13+dfsg-5_${architecture}.deb
libnghttp2-14 1.52.0-1+deb12u3 $architecture libnghttp2-14_1.52.0-1+deb12u3_${architecture}.deb
libpsl5 0.21.2-1 $architecture libpsl5_0.21.2-1_${architecture}.deb
librtmp1 2.4+20151223.gitfa8646d.1-2+b2 $architecture librtmp1_2.4+20151223.gitfa8646d.1-2+b2_${architecture}.deb
libssh2-1 1.10.0-3+deb12u1 $architecture libssh2-1_1.10.0-3+deb12u1_${architecture}.deb
libcurl4 7.88.1-10+deb12u15 $architecture libcurl4_7.88.1-10+deb12u15_${architecture}.deb
curl 7.88.1-10+deb12u15 $architecture curl_7.88.1-10+deb12u15_${architecture}.deb
ROWS
  )
  check 'matches every package, version, architecture and cache filename' \
    "$(is "$(cut -d' ' -f1-4 <<<"$output")" "$expected")"
  check 'keeps the security archive URL of a row with no checksum' \
    "$(contains "$output" "^libssl3 .* http://snapshot\.debian\.org/archive/debian-security/20261210T000000Z/pool/updates/main/o/openssl/libssl3_3\.0\.22-1%7edeb12u2_${architecture}\.deb$")"
  check 'keeps the main archive URL of a row with an MD5 checksum' \
    "$(contains "$output" "^curl .* http://snapshot\.debian\.org/archive/debian/20261210T000000Z/pool/main/c/curl/curl_7\.88\.1-10%2bdeb12u15_${architecture}\.deb$")"

  echo "case: real $architecture merge-window URIs decode epochs without changing cache filenames"
  run apt_uri_rows "$fixtures/merge-window-runtime.$architecture.print-uris.txt"
  check 'exits 0' "$(is "$status" 0)"
  expected=$(cat <<ROWS
libexpat1 2.9.0-1~deb13u1 $architecture libexpat1_2.9.0-1~deb13u1_${architecture}.deb
openssl-provider-legacy 3.5.10-1~deb13u1 $architecture openssl-provider-legacy_3.5.10-1~deb13u1_${architecture}.deb
libssl3t64 3.5.10-1~deb13u1 $architecture libssl3t64_3.5.10-1~deb13u1_${architecture}.deb
openssl 3.5.10-1~deb13u1 $architecture openssl_3.5.10-1~deb13u1_${architecture}.deb
ca-certificates 20250419+deb13u1 all ca-certificates_20250419+deb13u1_all.deb
perl-modules-5.40 5.40.1-6+deb13u1 all perl-modules-5.40_5.40.1-6+deb13u1_all.deb
libgdbm6t64 1.24-2 $architecture libgdbm6t64_1.24-2_${architecture}.deb
libgdbm-compat4t64 1.24-2 $architecture libgdbm-compat4t64_1.24-2_${architecture}.deb
libperl5.40 5.40.1-6+deb13u1 $architecture libperl5.40_5.40.1-6+deb13u1_${architecture}.deb
perl 5.40.1-6+deb13u1 $architecture perl_5.40.1-6+deb13u1_${architecture}.deb
libbrotli1 1.1.0-2+deb13u1 $architecture libbrotli1_1.1.0-2+deb13u1_${architecture}.deb
libunistring5 1.3-2 $architecture libunistring5_1.3-2_${architecture}.deb
libidn2-0 2.3.8-2 $architecture libidn2-0_2.3.8-2_${architecture}.deb
libffi8 3.4.8-2 $architecture libffi8_3.4.8-2_${architecture}.deb
libp11-kit0 0.25.5-3 $architecture libp11-kit0_0.25.5-3_${architecture}.deb
libtasn1-6 4.20.0-2+deb13u1 $architecture libtasn1-6_4.20.0-2+deb13u1_${architecture}.deb
libgnutls30t64 3.8.9-3+deb13u4 $architecture libgnutls30t64_3.8.9-3+deb13u4_${architecture}.deb
libkrb5support0 1.21.3-5+deb13u2 $architecture libkrb5support0_1.21.3-5+deb13u2_${architecture}.deb
libcom-err2 1.47.2-3+b12 $architecture libcom-err2_1.47.2-3+b12_${architecture}.deb
libk5crypto3 1.21.3-5+deb13u2 $architecture libk5crypto3_1.21.3-5+deb13u2_${architecture}.deb
libkeyutils1 1.6.3-6 $architecture libkeyutils1_1.6.3-6_${architecture}.deb
libkrb5-3 1.21.3-5+deb13u2 $architecture libkrb5-3_1.21.3-5+deb13u2_${architecture}.deb
libgssapi-krb5-2 1.21.3-5+deb13u2 $architecture libgssapi-krb5-2_1.21.3-5+deb13u2_${architecture}.deb
libsasl2-modules-db 2.1.28+dfsg1-9 $architecture libsasl2-modules-db_2.1.28+dfsg1-9_${architecture}.deb
libsasl2-2 2.1.28+dfsg1-9 $architecture libsasl2-2_2.1.28+dfsg1-9_${architecture}.deb
libldap2 2.6.10+dfsg-1 $architecture libldap2_2.6.10+dfsg-1_${architecture}.deb
libnghttp2-14 1.64.0-1.1+deb13u2 $architecture libnghttp2-14_1.64.0-1.1+deb13u2_${architecture}.deb
libnghttp3-9 1.8.0-1 $architecture libnghttp3-9_1.8.0-1_${architecture}.deb
libngtcp2-16 1.11.0-1+deb13u1 $architecture libngtcp2-16_1.11.0-1+deb13u1_${architecture}.deb
libngtcp2-crypto-gnutls8 1.11.0-1+deb13u1 $architecture libngtcp2-crypto-gnutls8_1.11.0-1+deb13u1_${architecture}.deb
libpsl5t64 0.21.2-1.1+b1 $architecture libpsl5t64_0.21.2-1.1+b1_${architecture}.deb
librtmp1 2.4+20151223.gitfa8646d.1-2+b5 $architecture librtmp1_2.4+20151223.gitfa8646d.1-2+b5_${architecture}.deb
libssh2-1t64 1.11.1-1+deb13u2 $architecture libssh2-1t64_1.11.1-1+deb13u2_${architecture}.deb
libcurl3t64-gnutls 8.14.1-2+deb13u7 $architecture libcurl3t64-gnutls_8.14.1-2+deb13u7_${architecture}.deb
liberror-perl 0.17030-1 all liberror-perl_0.17030-1_all.deb
git-man 1:2.47.3-0+deb13u1 all git-man_1%3a2.47.3-0+deb13u1_all.deb
git 1:2.47.3-0+deb13u1 $architecture git_1%3a2.47.3-0+deb13u1_${architecture}.deb
ROWS
  )
  check 'matches every package, decoded version, architecture and original cache filename' \
    "$(is "$(cut -d' ' -f1-4 <<<"$output")" "$expected")"
  check "keeps the pool URL of an epoch's package, which names no epoch" \
    "$(contains "$output" "^git 1:2\.47\.3-0+deb13u1 $architecture git_1%3a2\.47\.3-0+deb13u1_${architecture}\.deb http://snapshot\.debian\.org/archive/debian/20261210T000000Z/pool/main/g/git/git_2\.47\.3-0%2bdeb13u1_${architecture}\.deb$")"
done

echo 'case: real noble URIs from snapshot.ubuntu.com'
run apt_uri_rows "$fixtures/ubuntu-noble.amd64.print-uris.txt"
check 'exits 0' "$(is "$status" 0)"
noble_uris=$(cat <<ROWS
gcc-14-base 14.2.0-4ubuntu2~24.04.2 amd64 gcc-14-base_14.2.0-4ubuntu2~24.04.2_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/g/gcc-14/gcc-14-base_14.2.0-4ubuntu2%7e24.04.2_amd64.deb
libgcc-s1 14.2.0-4ubuntu2~24.04.2 amd64 libgcc-s1_14.2.0-4ubuntu2~24.04.2_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/g/gcc-14/libgcc-s1_14.2.0-4ubuntu2%7e24.04.2_amd64.deb
libc6 2.39-0ubuntu8.13 amd64 libc6_2.39-0ubuntu8.13_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/g/glibc/libc6_2.39-0ubuntu8.13_amd64.deb
libonig5 6.9.9-1build1 amd64 libonig5_6.9.9-1build1_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/libo/libonig/libonig5_6.9.9-1build1_amd64.deb
libjq1 1.7.1-3ubuntu0.24.04.3 amd64 libjq1_1.7.1-3ubuntu0.24.04.3_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/j/jq/libjq1_1.7.1-3ubuntu0.24.04.3_amd64.deb
jq 1.7.1-3ubuntu0.24.04.3 amd64 jq_1.7.1-3ubuntu0.24.04.3_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/j/jq/jq_1.7.1-3ubuntu0.24.04.3_amd64.deb
ROWS
)
check 'gives each package, version, architecture, cache filename and archive URL' "$(is "$output" "$noble_uris")"

# Negative controls mutate real captured rows, never an APT executable or a claimed successful
# capture. Omitting the checksum must not relax other fields.
row=$(awk 'substr($0,1,1) == "\047" { print; exit }' "$fixtures/listener-runtime.amd64.print-uris.txt")
reject_uri_rows() {
  refuses "$1" "$2" apt_uri_rows "$work/invalid.txt"
}
awk '{ print $1, $2 }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a truncated package row is refused' 'malformed print-uris row'
awk '/ MD5Sum:/ { print $0, "extra"; exit }' "$fixtures/listener-runtime.amd64.print-uris.txt" > "$work/invalid.txt"
reject_uri_rows 'a package row with extra fields is refused' 'malformed print-uris row'
awk '{ $3="not-a-size"; print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a package row without a numeric byte count is refused' 'malformed print-uris row'
awk '{ sub(/.$/,"",$1); print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a package URI without its closing quote is refused' 'malformed print-uris row'
awk '{ sub(/http:/,"file:",$1); print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a package URI with an unexpected scheme is refused' 'unexpected package URI'
awk '{ $2="../" $2; print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a cache filename with a path component is refused' 'invalid cache filename'
awk '{ $2="extra_" $2; print }' <<<"$row" > "$work/invalid.txt"
reject_uri_rows 'a cache filename without three identity components is refused' 'package filename needs name_version_arch.deb'
printf '%s\n%s\n' "$row" "$row" > "$work/invalid.txt"
reject_uri_rows 'duplicate download filenames are refused' 'duplicate download filename'

# A lock row is the print-uris row with the SHA-256 of the authenticated record of that exact
# package version, after the record's pool Filename has been held to the row's URL.
records="$fixtures/ubuntu-noble.amd64.records.txt"
lock_rows() { # lock_rows <records> < <print-uris rows>: one lock row per print-uris row, sorted
  local name version arch filename url
  while read -r name version arch filename url; do
    apt_lock_row "$1" "$name" "$version" "$arch" "$filename" "$url" || return
  done | sort
}
echo 'case: the noble capture locks each package to its authenticated SHA-256 and archive URL'
run lock_rows "$records" <<<"$noble_uris"
check 'exits 0' "$(is "$status" 0)"
noble_rows=$(cat <<ROWS
gcc-14-base 14.2.0-4ubuntu2~24.04.2 amd64 321fb3847214e0995bd59b833993bc6295cf9c9019eaeb09d31b540e12c7c69a gcc-14-base_14.2.0-4ubuntu2~24.04.2_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/g/gcc-14/gcc-14-base_14.2.0-4ubuntu2%7e24.04.2_amd64.deb
jq 1.7.1-3ubuntu0.24.04.3 amd64 da7ab71a9a6f83fa43578bc73cb04c215c5d505cdd49e3a50d488d439d7cafbf jq_1.7.1-3ubuntu0.24.04.3_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/j/jq/jq_1.7.1-3ubuntu0.24.04.3_amd64.deb
libc6 2.39-0ubuntu8.13 amd64 e6fe66bfd5bbb40043020611458689937464965f928832128bb952deb6c4e37f libc6_2.39-0ubuntu8.13_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/g/glibc/libc6_2.39-0ubuntu8.13_amd64.deb
libgcc-s1 14.2.0-4ubuntu2~24.04.2 amd64 7f73898296df2842701361260233d9938c7d3b4a8bbdf358db315ad7f156f193 libgcc-s1_14.2.0-4ubuntu2~24.04.2_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/g/gcc-14/libgcc-s1_14.2.0-4ubuntu2%7e24.04.2_amd64.deb
libjq1 1.7.1-3ubuntu0.24.04.3 amd64 57b6846719ac84caf7b3949f98d0f9177bba5eb7c13d23d13cdb301efbd4eeff libjq1_1.7.1-3ubuntu0.24.04.3_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/j/jq/libjq1_1.7.1-3ubuntu0.24.04.3_amd64.deb
libonig5 6.9.9-1build1 amd64 605f42287d2bcb6c84f5a02377c7cd777090c5e857259a4030a571989f19dde2 libonig5_6.9.9-1build1_amd64.deb https://snapshot.ubuntu.com/ubuntu/$noble/pool/main/libo/libonig/libonig5_6.9.9-1build1_amd64.deb
ROWS
)
check 'gives each package the six fields of its lock row, sorted' "$(is "$output" "$noble_rows")"

jq_uri=$(grep '^jq ' <<<"$noble_uris")
read -r jq_name jq_version jq_arch jq_file jq_url <<<"$jq_uri"
refuses 'a URL that is not the pool file of the authenticated record is refused' \
  'URL disagrees with the authenticated record' \
  apt_lock_row "$records" "$jq_name" "$jq_version" "$jq_arch" "$jq_file" "${jq_url/\/j\/jq\//\/j\/jq-other\/}"
sed '/^Package: jq$/,/^$/{/^SHA256:/d;}' "$records" > "$work/no-sha.txt"
refuses 'a record with no SHA-256 gives no lock row' 'authenticated package record has no valid SHA256' \
  apt_lock_row "$work/no-sha.txt" "$jq_name" "$jq_version" "$jq_arch" "$jq_file" "$jq_url"
refuses 'a version the records do not hold gives no lock row' 'no authenticated record for jq=1.7.1-9' \
  apt_lock_row "$records" "$jq_name" 1.7.1-9 "$jq_arch" "$jq_file" "$jq_url"

# A lock holds the request's fields, the provenance and the rows; its sources decide which URLs a
# row may name.
write_lock() { # write_lock <path> <rows>
  {
    printf '%s\n' '# apt-lock-v1' \
      '# base: ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
      '# distribution: ubuntu' '# suite: noble' "# snapshot: $noble" '# architectures: amd64' '# packages: jq' \
      '# architecture: amd64' \
      '# index_digest: sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
      '# platform_digest: sha256:ee15712262f017b8157421b212b12099146645f44b1bc5c0514cbbe6a229b1d0' \
      '# packages'
    printf '%s\n' "$2"
  } > "$1"
}
write_lock "$work/noble.amd64.lock" "$noble_rows"
accepts 'a lock of the noble rows' apt_lock_rows "$work/noble.amd64.lock" amd64
check 'gives back each row' "$(is "$output" "$noble_rows")"
refuses 'a lock is read for its own architecture alone' 'package architecture disagrees with lock' \
  apt_lock_rows "$work/noble.amd64.lock" arm64

mutate_lock() { # mutate_lock <awk program over the jq row>
  write_lock "$work/mutated.amd64.lock" "$(awk "\$1 != \"jq\" { print; next } { $1; print }" <<<"$noble_rows")"
}
mutate_lock '$6 = "https://snapshot.ubuntu.com/ubuntu/'"$noble"'/pool/main/j/jq/jq_1.7.2-1_amd64.deb"'
refuses "a row whose URL names another version's pool file is refused" 'URL disagrees with the row' \
  apt_lock_rows "$work/mutated.amd64.lock" amd64
mutate_lock '$6 = "http://archive.ubuntu.com/ubuntu/pool/main/j/jq/jq_1.7.1-3ubuntu0.24.04.3_amd64.deb"'
refuses "a row whose URL is outside the lock's snapshot is refused" "URL is outside the lock's sources" \
  apt_lock_rows "$work/mutated.amd64.lock" amd64
mutate_lock '$5 = "jq_1.7.1-3ubuntu0.24.04.4_amd64.deb"'
refuses 'a row whose file name names another version is refused' 'file name disagrees with the row' \
  apt_lock_rows "$work/mutated.amd64.lock" amd64
mutate_lock '$4 = "da7ab71a"'
refuses 'a row whose SHA-256 is not 64 hex characters is refused' 'invalid package SHA256' \
  apt_lock_rows "$work/mutated.amd64.lock" amd64
mutate_lock 'NF = 5'
refuses 'a row of five fields is refused' 'expected six single-space-separated package fields' \
  apt_lock_rows "$work/mutated.amd64.lock" amd64
mutate_lock '$7 = "extra"'
refuses 'a row of seven fields is refused' 'expected six single-space-separated package fields' \
  apt_lock_rows "$work/mutated.amd64.lock" amd64

echo 'case: an epoch is kept in the cache filename and dropped from the pool URL'
epoch_row='git 1:2.47.3-0+deb13u1 amd64 0000000000000000000000000000000000000000000000000000000000000000 git_1%3a2.47.3-0+deb13u1_amd64.deb http://snapshot.debian.org/archive/debian/20261210T000000Z/pool/main/g/git/git_2.47.3-0%2bdeb13u1_amd64.deb'
{
  printf '%s\n' '# apt-lock-v1' \
    '# base: ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3' \
    '# distribution: debian' '# suite: trixie' '# snapshot: 20261210T000000Z' '# architectures: amd64' '# packages: git' \
    '# architecture: amd64' \
    '# index_digest: sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3' \
    '# platform_digest: sha256:a3bba7dc7dbcc1f37c2856c51fc9a7fac96608f50cb87b1b4e4d8b8c85ae988e' \
    '# packages' "$epoch_row"
} > "$work/epoch.amd64.lock"
run apt_lock_rows "$work/epoch.amd64.lock" amd64
check 'exits 0' "$(is "$status" 0)"

# What a request names: its distribution, whose snapshot sources apt reads, and the packages.
request() { # request <file> <line...>: a request of a pinned noble base, with the given lines
  local file=$1
  shift
  printf '%s\n' \
    'base: ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f' \
    "$@" > "$file"
}
request "$work/noble.request" 'distribution: ubuntu' 'suite: noble' "snapshot: $noble" 'architectures: amd64' \
  'packages: build-essential postgresql-server-dev-18=18.6-1.pgdg24.04+2'
accepts 'a request names its distribution and may hold a package at an exact version' \
  apt_metadata request "$work/noble.request"
check 'keeps the distribution' "$(contains "$output" '^distribution: ubuntu$')"
request "$work/invalid.request" 'suite: noble' "snapshot: $noble" 'architectures: amd64' 'packages: jq'
refuses 'a request that names no distribution is refused' 'missing required field distribution' \
  apt_metadata request "$work/invalid.request"
request "$work/invalid.request" 'distribution: fedora' 'suite: noble' "snapshot: $noble" 'architectures: amd64' 'packages: jq'
refuses 'a distribution with no snapshot sources is refused' 'distribution must be debian or ubuntu' \
  apt_metadata request "$work/invalid.request"
request "$work/invalid.request" 'distribution: ubuntu' 'suite: noble' "snapshot: $noble" 'architectures: amd64 arm64' 'packages: jq'
refuses 'an Ubuntu request for arm64 is refused' 'snapshot.ubuntu.com serves no arm64 archive' \
  apt_metadata request "$work/invalid.request"
request "$work/invalid.request" 'distribution: ubuntu' 'suite: noble' "snapshot: $noble" 'architectures: amd64' 'packages: jq=latest'
refuses 'a package pinned to no Debian version is refused' 'invalid package jq=latest' \
  apt_metadata request "$work/invalid.request"

echo 'case: Ubuntu sources read the snapshot of snapshot.ubuntu.com and the PGDG archive suite'
run apt_sources_list ubuntu noble "$noble" noble-pgdg-archive /keys/pgdg.asc
check 'exits 0' "$(is "$status" 0)"
check 'names each noble pocket at the snapshot, then PGDG signed by the checked key' "$(is "$output" "$(cat <<SOURCES
deb [check-valid-until=no] https://snapshot.ubuntu.com/ubuntu/$noble/ noble main restricted universe multiverse
deb [check-valid-until=no] https://snapshot.ubuntu.com/ubuntu/$noble/ noble-updates main restricted universe multiverse
deb [check-valid-until=no] https://snapshot.ubuntu.com/ubuntu/$noble/ noble-security main restricted universe multiverse
deb [signed-by=/keys/pgdg.asc] https://apt-archive.postgresql.org/pub/repos/apt/ noble-pgdg-archive main
SOURCES
)")"

echo 'case: Debian sources read the snapshot of snapshot.debian.org and its security archive'
run apt_sources_list debian bookworm 20261218T000000Z '' ''
check 'exits 0' "$(is "$status" 0)"
check 'names the three Debian pockets at the snapshot and no PGDG source' "$(is "$output" "$(cat <<SOURCES
deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/20261218T000000Z/ bookworm main
deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/20261218T000000Z/ bookworm-updates main
deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/20261218T000000Z/ bookworm-security main
SOURCES
)")"

# A sources.lock binds each file that is no apt package, by its URL and SHA-256.
textsearch='pg_textsearch-fa142d049d08eac45a263f5abc250c8877ae076e.tar.gz 445a546810cbc17e15d05ff8a391f1b693eab382a2ef6efbf72e1c37fa0c48d0 https://github.com/timescale/pg_textsearch/archive/fa142d049d08eac45a263f5abc250c8877ae076e.tar.gz'
key='pgdg-ACCC4CF8.asc 0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76 https://www.postgresql.org/media/keys/ACCC4CF8.asc'
printf '%s\n' '# sources-lock-v1' "$textsearch" "$key" > "$work/sources.lock"
accepts 'a sources.lock of the pg_textsearch archive and the PGDG key' apt_source_rows "$work/sources.lock"
check 'gives each file, SHA-256 and URL' "$(is "$output" "$(printf '%s\n' "$textsearch" "$key")")"
printf '%s\n' '# sources-lock-v1' "$textsearch" "${key% *}" > "$work/invalid.lock"
refuses 'a sources.lock row of two fields is refused' 'expected three single-space-separated source fields' \
  apt_source_rows "$work/invalid.lock"
printf '%s\n' '# sources-lock-v1' "$textsearch" "${key/https:/http:}" > "$work/invalid.lock"
refuses 'a source fetched over plain HTTP is refused' 'source URL must be https' \
  apt_source_rows "$work/invalid.lock"
printf '%s\n' '# sources-lock-v1' "$key" "$textsearch" > "$work/invalid.lock"
refuses 'unsorted sources.lock rows are refused' 'source rows are not sorted uniquely in the C locale' \
  apt_source_rows "$work/invalid.lock"

echo 'case: the downloads of a recipe are its locks rows and its sources, once each'
accepts 'an apt lock and a sources.lock' apt_downloads "$work/noble.amd64.lock" "$work/sources.lock" "$work/noble.amd64.lock"
check 'gives each file once, sorted, with its SHA-256 and URL' "$(is "$output" "$(
  { awk '{ print $5, $4, $6 }' <<<"$noble_rows"; printf '%s\n' "$key" "$textsearch"; } | sort
)")"
printf '%s\n' '# sources-lock-v1' "jq_1.7.1-3ubuntu0.24.04.3_amd64.deb 0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76 https://www.postgresql.org/media/keys/ACCC4CF8.asc" > "$work/conflict.lock"
refuses 'two rows that name one file with other bytes are refused' 'two rows name jq_1.7.1-3ubuntu0.24.04.3_amd64.deb' \
  apt_downloads "$work/noble.amd64.lock" "$work/conflict.lock"
printf '%s\n' '# not-a-lock' > "$work/unknown.lock"
refuses 'a file that is neither kind of lock is refused' 'is neither an apt lock nor a sources.lock' \
  apt_downloads "$work/unknown.lock"

# A recipe's downloads for one architecture: each lock of its apt/ directory for that
# architecture, and its sources.lock, which every architecture shares.
recipe="$work/recipe"
mkdir -p "$recipe/apt"
cp "$work/noble.amd64.lock" "$recipe/apt/textsearch.amd64.lock"
cp "$work/sources.lock" "$recipe/sources.lock"
accepts "a recipe's amd64 downloads" apt_recipe_downloads "$recipe" amd64
check 'are its amd64 locks rows and its sources' "$(is "$output" "$(
  { awk '{ print $5, $4, $6 }' <<<"$noble_rows"; printf '%s\n' "$key" "$textsearch"; } | sort
)")"
refuses 'a recipe with no lock for an architecture has no downloads for it' "$recipe/apt holds no arm64 lock" \
  apt_recipe_downloads "$recipe" arm64
cp "$work/noble.amd64.lock" "$recipe/apt/other.arm64.lock"
refuses 'a lock named for another architecture than its own is refused' \
  "$recipe/apt/other.arm64.lock records architecture amd64" \
  apt_recipe_downloads "$recipe" arm64

summary 'apt lock parsing over native print-uris and authenticated records, lock rows, sources and downloads'
