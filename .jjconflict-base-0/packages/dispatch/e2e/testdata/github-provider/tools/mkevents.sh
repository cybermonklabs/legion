#!/bin/bash
# mkevents.sh: copies the pinned octokit payload examples byte for byte into events/, makes the
# one mutated payload (repository.deleted), and writes a generated delivery-headers file beside
# each body, whose X-Hub-Signature-256 is an HMAC-SHA256 of that body file's exact bytes under the
# throwaway secret below. Nothing here comes from a live delivery.
set -o pipefail
S=$(cd "$(dirname "$0")" && pwd)
E=/legion/scratch/tmp/linux-3130-approved-account-cache/provider-fixtures/events
SECRET='linux-3130-throwaway-webhook-secret-not-for-production'
mkdir -p "$E"
n=0
headers() { # body-file event
  n=$((n + 1))
  sig=$(openssl dgst -sha256 -hmac "$SECRET" -r "$1" | cut -d' ' -f1)
  jq -n --arg event "$2" --arg delivery "$(printf '00000000-3130-4000-8000-%012d' "$n")" --arg sig "sha256=$sig" --arg len "$(wc -c < "$1" | tr -d ' ')" '{
    "Content-Type": "application/json",
    "Content-Length": $len,
    "User-Agent": "GitHub-Hookshot/044aadd",
    "X-GitHub-Event": $event,
    "X-GitHub-Delivery": $delivery,
    "X-GitHub-Hook-ID": "100000001",
    "X-GitHub-Hook-Installation-Target-Type": "integration",
    "X-GitHub-Hook-Installation-Target-ID": "100000002",
    "X-Hub-Signature-256": $sig
  }' > "${1%.json}.delivery-headers.generated.json"
}
copy() { # octokit-file fixture-name event
  cp "$S/octokit/$1" "$E/$2"
  headers "$E/$2" "$3"
}
copy repository_privatized.payload.json repository.privatized.provider-example.json repository
copy repository_privatized.with-organization.payload.json repository.privatized.with-organization.provider-example.json repository
copy repository_publicized.payload.json repository.publicized.provider-example.json repository
copy repository_publicized.with-organization.payload.json repository.publicized.with-organization.provider-example.json repository
copy repository_renamed.payload.json repository.renamed.provider-example.json repository
copy repository_transferred.payload.json repository.transferred.provider-example.json repository
copy repository_transferred.with-installation.payload.json repository.transferred.with-installation.provider-example.json repository
copy repository_transferred.with-organization.payload.json repository.transferred.with-organization.provider-example.json repository
copy installation_deleted.payload.json installation.deleted.provider-example.json installation
copy installation_suspend.payload.json installation.suspend.provider-example.json installation
copy installation_repositories_removed.payload.json installation_repositories.removed.provider-example.json installation_repositories
copy github_app_authorization_revoked.payload.json github_app_authorization.revoked.provider-example.json github_app_authorization
jq '.action = "deleted"' "$S/octokit/repository_privatized.payload.json" > "$E/repository.deleted.mutated.json"
headers "$E/repository.deleted.mutated.json" repository
# Check each generated signature again from the file bytes.
for h in "$E"/*.delivery-headers.generated.json; do
  b=${h%.delivery-headers.generated.json}.json
  want=$(jq -r '."X-Hub-Signature-256"' "$h")
  got="sha256=$(openssl dgst -sha256 -hmac "$SECRET" -r "$b" | cut -d' ' -f1)"
  [ "$want" = "$got" ] && echo "signature ok $(basename "$b")" || echo "SIGNATURE MISMATCH $(basename "$b")"
done
