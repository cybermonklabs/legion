#!/usr/bin/env bash
set -euo pipefail

image=${1:?usage: codegraph-builder-smoke.sh IMAGE [DOCKER-RUN-OPTION ...]}
shift
config=$(docker image inspect --format '{{.Os}}/{{.Architecture}} {{json .Config.Entrypoint}}' "$image")
if [[ $config != 'linux/amd64 ["/usr/local/bin/codegraph-bases"]' ]]; then
  printf 'Unexpected builder image platform or entrypoint: %s\n' "$config" >&2
  exit 1
fi

docker run --rm --network none --platform linux/amd64 \
  --name "codegraph-builder-tools-$$" --entrypoint /bin/sh "$@" -i "$image" -eu <<'SH'
if ! zstd --version; then
  echo 'Builder cannot execute zstd.' >&2
  exit 1
fi
git --version
test -s "${SSL_CERT_FILE:?}"
openssl crl2pkcs7 -nocrl -certfile "$SSL_CERT_FILE" -out /dev/null
capabilities=$(printf 'capabilities\n\n' | git remote-https origin https://example.invalid/)
printf '%s\n' "$capabilities" | grep -Fx fetch
agent-secrets --help >/dev/null

work=$(mktemp -d)
git init --quiet "$work/source"
printf 'source from a bundle\n' > "$work/source/sample"
git -C "$work/source" add sample
git -C "$work/source" -c user.name=Smoke -c user.email=smoke@example.invalid commit --quiet -m smoke
git -C "$work/source" bundle create "$work/source.bundle" HEAD
git init --quiet "$work/checkout"
git -C "$work/checkout" fetch --quiet "$work/source.bundle" HEAD
git -C "$work/checkout" checkout --quiet --detach FETCH_HEAD
zstd --quiet "$work/checkout/sample" -o "$work/sample.zst"
zstd --quiet --decompress "$work/sample.zst" -o "$work/uncompressed"
test "$(cat "$work/uncompressed")" = 'source from a bundle'
SH

docker run --rm --network none --platform linux/amd64 \
  --name "codegraph-builder-entrypoint-$$" "$@" "$image" --help
