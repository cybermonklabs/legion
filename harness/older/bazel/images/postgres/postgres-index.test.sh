#!/usr/bin/env bash
set -euo pipefail

layout=${TEST_SRCDIR:?}/$1
digest=$(jq -er '.manifests[0].digest | select(test("^sha256:[0-9a-f]{64}$"))' "$layout/index.json")
manifest=$layout/blobs/sha256/${digest#sha256:}
actual=$(sha256sum <"$manifest")
[[ sha256:${actual%% *} == "$digest" ]]
jq -e '.annotations["org.opencontainers.image.title"] == "legion-postgres-fixture" and
       ([.manifests[].platform | .os + "/" + .architecture] | sort) == ["linux/amd64", "linux/arm64"]' "$manifest" >/dev/null
while read -r child; do
  config=$(jq -er '.config.digest' "$layout/blobs/sha256/${child#sha256:}")
  jq -e '.config.Entrypoint == ["/usr/local/bin/pg-fixture.sh"] and
         .config.Volumes == {"/var/lib/postgresql": {}}' "$layout/blobs/sha256/${config#sha256:}" >/dev/null
done < <(jq -r '.manifests[].digest' "$manifest")
printf 'PostgreSQL fixture OCI index %s (linux/amd64 and linux/arm64)\n' "$digest"
