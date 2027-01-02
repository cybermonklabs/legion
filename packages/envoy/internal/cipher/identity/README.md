# Caller identity providers

`internal/cipher/identity` holds what every caller identity provider of the broker implements
(`identity.go`) and the registry the broker reads them through (`registry.go`). A provider is the
code for one kind of caller token: a pod's projected service-account token, a Google identity
token, a GitHub workflow run's token, an AWS role's token.

## Adding a provider

1. Write `internal/cipher/identity/<kind>`.
   Its `Config` is what the broker reads from the environment (`LoadConfig`), and it implements `identity.ProviderConfig`: `Open` builds the provider from it, `ExchangeListings` lists the provider's exchange identities through its own constructor without reading keys, and `Exchanges` and `ExchangeFields` say what the boot's token-exchange line shows.
   Implement only the optional interfaces beside `ProviderConfig` in `settings.go` whose question the provider really answers, and assert each one the package implements (`var _ identity.ServingConfig = Config{}`), so a method that drifts fails to compile.
   Document each `BROKER_*` variable in a comment that opens with its name.

2. Register it in `internal/cipher/identity/boot/<kind>.go`, behind `//go:build !cipher_no_<kind>`
   (`cipher_no_aws_roles` for `aws`, since `cipher_no_aws` leaves out the AWS Secrets Manager store):
   its kind; its rank, the order the broker reads the providers' settings and asks them its
   questions in; its listingRank, the order its listed identities join the exchange's policy and
   the order the providers are built in; its zero configuration and its loader; the account
   readers and account form where its settings name an account; and `taskRole` where an account can
   be the role of one service's tasks, which the entries of fan-out and the read service then take.
3. Run the contract: a `contract_test.go` in the provider's package that calls
   `identitytest.Contract`. A provider whose tokens authenticate the broker's own callers has a
   `CallerVerifier` and names the account its fixture verifies to; one that has none names none.
   A provider that registers a token type lists a trade of each; one that registers none, as `aws`
   does at a broker that takes roles at the hub alone, lists none.
4. Add a `go_vet_cipher_no_<kind>` target for the kind to `packages/envoy/BUILD.bazel`, beside
   the others, with nothing to add elsewhere: CI runs it on pushes to `main` and on the merge bot's
   staging pushes when a change reaches it, and on a pull request that changes the Bazel package
   `//packages/envoy`. Each target checks nogo findings from its `cipher_no_<kind>,testhooks`
   build of `./cmd/cipherd/`, `./cmd/cipher/`, `./cmd/cipher-helper/`,
   `./internal/cipher/...` and `./internal/cipherclient/...`. Such a build reads none of that
   provider's variables, so a value set for one is ignored, and an account of that kind in a
   setting is refused as an account of no form this build reads (`boot.AccountFormError`), which
   lists the forms it does read.
5. The reference pages are generated: `bun scripts/generate.ts` in `docs/site` must leave no
   diff, and `cipher-refgen` refuses a variable the code reads that no comment documents.

## Capturing provider claims for tests

`cmd/captureclaims` is an explicit test-only command.
It reuses the acquisition clients in `internal/cipherclient`.
It calls `oidc.New` with independently configured trust, then reads the signature-covered payload through `VerifyClaims`.
It checks the required provider shape before sanitizing or writing anything.
It adds no recording to normal authentication.

Build the command on the authorized build route, from `packages/envoy`.
Keep the binary and captures on the operation's scratch volume.

```sh
go build -o "$CIPHER_CLAIMS_CAPTURE_BINARY" ./internal/cipher/identity/cmd/captureclaims
```

Select one authorized source.
These commands use existing inputs and create no new identity, pool, or impersonation grant.
Never pass a token as an argument or an environment variable.

```sh
# Inside the pod, read its existing mounted, pod-bound projection.
"$CIPHER_CLAIMS_CAPTURE_BINARY" kubernetes \
  --token-file "$CIPHER_CAPTURE_POD_TOKEN_FILE" \
  --issuer "$CIPHER_CAPTURE_KUBE_ISSUER" --audience "$CIPHER_CAPTURE_KUBE_AUDIENCE" \
  --out "$CIPHER_CAPTURE_DIR/kubernetes-pod.json"

# On a real Compute Engine VM, use its proxy-free metadata identity endpoint.
env -u GCE_METADATA_HOST "$CIPHER_CLAIMS_CAPTURE_BINARY" google-compute \
  --issuer https://accounts.google.com --audience "$CIPHER_CAPTURE_MACHINE_AUDIENCE" \
  --out "$CIPHER_CAPTURE_DIR/google-compute.json"

# Use an existing authorized pool and service account, with Google's STS/IAM defaults.
"$CIPHER_CLAIMS_CAPTURE_BINARY" google-pool \
  --external-token-file "$CIPHER_CAPTURE_EXTERNAL_TOKEN_FILE" \
  --pool-audience "$CIPHER_CAPTURE_POOL_AUDIENCE" --service-account "$CIPHER_CAPTURE_POOL_ACCOUNT" \
  --issuer https://accounts.google.com --audience "$CIPHER_CAPTURE_MACHINE_AUDIENCE" \
  --out "$CIPHER_CAPTURE_DIR/google-noncompute.json"

# Alternatively, use existing per-command IAM impersonation. Keep the token in the pipe.
(
  set -o pipefail
  gcloud auth print-identity-token \
    --impersonate-service-account="$CIPHER_CAPTURE_READER_ACCOUNT" \
    --audiences="$CIPHER_CAPTURE_MACHINE_AUDIENCE" --include-email |
    "$CIPHER_CLAIMS_CAPTURE_BINARY" google-iam --stdin-token \
      --issuer https://accounts.google.com --audience "$CIPHER_CAPTURE_MACHINE_AUDIENCE" \
      --out "$CIPHER_CAPTURE_DIR/google-noncompute.json"
)

# Obtain capture authorization first. This starts a new device-consent flow.
"$CIPHER_CLAIMS_CAPTURE_BINARY" google-person \
  --out "$CIPHER_CAPTURE_DIR/google-person.json"
```

The Kubernetes mode requires the verified `/kubernetes.io/pod/uid` to be a nonempty string.
An unbound `kubectl create token` token cannot supply this evidence.
Compute requires string `project_id`, `zone`, `instance_name`, and `instance_id` under `/google/compute_engine`.
A GKE metadata answer without that object cannot supply VM evidence.
Follow the deployment's current engineering-login coordination and restoration rules before accessing a VM.
Pool and IAM modes require email claims without a Compute object.
