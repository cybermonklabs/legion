# Caller identity providers

`internal/cipher/identity` holds what every caller identity provider of the broker implements
(`identity.go`) and the registry the broker reads them through (`registry.go`). A provider is the
code for one kind of caller token: a pod's projected service-account token, a Google identity
token, a GitHub workflow run's token, an AWS STS web identity token.

## Where a provider's code goes

Each provider is two things, and nothing else in the module names it:

- **One package, `internal/cipher/identity/<kind>`** (`kubernetes`, `google`, `github` and `aws`
  today).
  It holds the provider's verifier, the token types it adds to the RFC 8693 exchange, its
  decision, its principals and subjects, and the parsing of its own `BROKER_*` variables, each
  documented there: cipher-refgen reads that package for the broker's configuration page. Its
  `contract_test.go` calls `identitytest.Contract`.
- **One file in `internal/cipher/identity/boot`, `<kind>.go`**, behind
  `//go:build !cipher_no_<kind>`, which registers the provider. `-tags cipher_no_<kind>` builds the
  broker without it.

## Reading a verified token's claims

Each provider reads the claims it consumes through one typed reader in its own package:
`kubernetes.ReadPodToken` (the account `sub`, which it refuses absent or as no non-empty string,
the other registered fields and the bound pod's uid; the pod decision reads its account and its
pod from that one reading), `google.ReadIdentity` (a machine's account, `email_verified` and its
Compute Engine instance, for a machine's trade and for a sign-in's delegation actor),
`google.ReadPerson` (a person's `sub`, `email`, `hd` and `email_verified`),
`github.ReadWorkflowClaims` and `github.ReadResultClaims` (the four workflow strings and the seven
result-entry strings; a result token with no check run is refused), and `aws.ReadRole` (the IAM
role in the `principal_id` of the `https://sts.amazonaws.com/` claim, never `sub`; a principal
that is no role's ARN is refused). Each reads a claim map a verifier has already checked and
parses no token. On the token exchange, where every one of them but `aws.ReadRole` runs, that
verifier is the library's `rfc8693.CustomJWTTypeHandler`: it checks a JWT subject or actor
token's signature with the key its token type's `oauth.keyFunc` looks up on the issuer's key set,
its issuer, its lifetime, and its `jti` where the type is single use. `google.ReadIdentity` also
reads the payload `oidc.Verifier.VerifyClaims` verified for a Google caller of the broker's API or
of its NATS auth service (`google/verify.go`), and `aws.ReadRole` the payload it verified for a
service of the NATS auth service (`aws/verify.go`). `boot/typed_claims_test.go`'s
`TestEveryIdentityProviderHasATypedClaimsFixture` holds every consumed shape to its reader: the
four captures in `boot/testdata/verified-claims.json`, with neutral values and the captured JSON
types, the GitHub corpus read in place, and one shape no capture exists for, `aws-sts (derived)`,
derived from AWS's published claims with their published JSON types, since no AWS account is
available to this project's tests to capture one; a capture from an AWS account replaces it. A new consumed shape
needs a captured row there, and a derived control is named as derived.

## Adding a provider

1. Write `internal/cipher/identity/<kind>`.
   Its `Config` is what the broker reads from the environment (`LoadConfig`), and it implements `identity.ProviderConfig`: `Open` builds the provider from it, `ExchangeListings` lists the provider's exchange identities through its own constructor without reading keys, and `Exchanges` and `ExchangeFields` say what the boot's token-exchange line shows.
   Implement only the optional interfaces beside `ProviderConfig` in `settings.go` whose question the provider really answers, and assert each one the package implements (`var _ identity.ServingConfig = Config{}`), so a method that drifts fails to compile.
   Document each `BROKER_*` variable in a comment that opens with its name.

2. Register it in `internal/cipher/identity/boot/<kind>.go`, behind `//go:build !cipher_no_<kind>`:
   its kind; its rank, the order the broker reads the providers' settings and asks them its
   questions in; its listingRank, the order its listed identities join the exchange's policy and
   the order the providers are built in; its zero configuration and its loader; and the account
   readers and account form where its settings name an account.
3. Run the contract: a `contract_test.go` in the provider's package that calls
   `identitytest.Contract`. A provider whose tokens authenticate the broker's own callers has a
   `CallerVerifier` and names the account its fixture verifies to; one that has none names none.
   A provider that takes no part in the exchange (`aws`) lists no trade, and the contract then
   holds that it registers no token type and lists no exchange identity.
4. Add a `go_vet_cipher_no_<kind>` target for the kind to `packages/envoy/BUILD.bazel`, beside
   the others: CI runs it as it runs every test target a change reaches, with nothing to add
   elsewhere. Each target checks nogo findings from its `cipher_no_<kind>` build of `./cmd/cipherd/`,
   `./cmd/cipher/`, `./cmd/cipher-helper/`,
   `./internal/cipher/...` and `./internal/cipherclient/...`. Such a build reads none of that
   provider's variables, so a value set for one is ignored, and an account of that kind in a
   setting is refused as an account of no form this build reads (`boot.AccountFormError`), which
   lists the forms it does read.
5. The reference pages are generated: `bun scripts/generate.ts` in `docs/site` must leave no
   diff, and `cipher-refgen` refuses a variable the code reads that no comment documents.

`internal/cipher/config` imports no provider package outside its tests. It holds the registry's
`boot.Settings` and asks it: `Settings.Serves`, `Settings.Check`, and `boot.ParseAccount` for an
account a setting names. A setting or a decision that admits only a pod's account (a
proof-frontier entry of `BROKER_NATS_SERVICES`, in `config` and `natscallout`) asks
`boot.IsPodKind` of the account's kind, which is false for every kind in a build with no pod
provider. A test that needs one provider's settings reads them with `boot.ConfigOf`.

## What holds this

- Each `go_vet_cipher_no_<kind>` target fails when the broker does not build, or fails nogo,
  without that provider.
- `boot`'s `TestConfigLoadRefusesAnAccountOfAnOmittedKind` fails when a build without a provider
  takes an account of its kind.
- `identitytest`'s `TestAProviderWithNoTradeRegistersNoTokenType` fails when the contract takes a
  provider that registers a token type from a fixture that lists no trade.
- `boot`'s `TestEveryIdentityProviderHasATypedClaimsFixture` fails when a consumed shape has no
  fixture row its reader reads.

No test holds that only a provider's own package and the registry import it, or that each
registered provider's tests call `identitytest.Contract`: a reviewer checks both.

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

Person mode reads `AGENT_SECRETS_SIGNIN_CLIENT_ID`, `AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE`, and optional `AGENT_SECRETS_SIGNIN_ISSUER` through `SignInFlow`.
It starts `DeviceFlow`, prints the consent page and user code, then waits at most 15 minutes.
It verifies the returned ID token against the flow's issuer and registered client ID, not the machine audience.
The verified payload must contain nonempty string `sub`, `email`, and `hd`.
Do not substitute a service account, derive `hd`, or borrow a cached sign-in.
The command reads and writes no saved sign-in.
OAuth responses and their access and refresh credentials remain in memory.

`--out` must name a new file in an existing directory.
The owner-only JSON file contains `about`, `source`, `sanitization`, and `claims`.
Allowlisted claims retain their JSON types, including string versus Boolean `email_verified` and string versus array `aud`.
The allowlist includes registered claims, `azp`, `auth_time`, `email`, `email_verified`, `hd`, and the documented Kubernetes and Compute identity fields.
Unknown root and nested fields are omitted from both claims and provenance.
Numeric times retain their original JSON text.
Identifiers become neutral examples or pointer placeholders, and other numeric values have their digits replaced.
Booleans, null, the strings `"true"` and `"false"` at `email_verified`, and Google's public issuer remain unchanged.
The report identifies every substituted or retained leaf by JSON Pointer.
Example values and substitutions are derived controls, not observed identifiers.
Verification or required-shape failure writes no file.
Errors omit token contents and private source values.

Keep the actual private source identity and exact executed command in private capture evidence.
For IAM stdin input, record the upstream producer command there too.
Public provenance retains neutral command placeholders and the acquisition and sanitization methods.
Unit-test tokens are synthetic inputs, not platform captures.
Reuse `internal/cipherclient/testdata/github-actions-token.json` as the existing observed GitHub source.
Do not copy it into another corpus or add a capture workflow.
