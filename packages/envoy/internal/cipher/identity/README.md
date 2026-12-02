# Caller identity providers

`internal/cipher/identity` holds what every caller identity provider of the broker implements
(`identity.go`) and the registry the broker reads them through (`registry.go`). A provider is the
code for one kind of caller token: a pod's projected service-account token, a Google identity
token, a GitHub workflow run's token.

## Where a provider's code goes

Each provider is three things, and nothing else in the module names it:

- **One package, `internal/cipher/identity/<kind>`** (`kubernetes`, `google` and `github` today).
  It holds both halves of the provider. The broker's half: the verifier, the token types it adds
  to the RFC 8693 exchange (no file outside the package spells one out), its decision, its
  principals and subjects, and the parsing of its own `BROKER_*` variables, each documented there:
  cipher-refgen reads that package for the broker's configuration page. The client's half: the
  identity sources a machine of that kind proves itself with (`Sources`, the values
  `AGENT_SECRETS_MACHINE_IDENTITY` takes), and where it has them, a detector that finds one with
  no setting and a token a service of the bus connects to the NATS auth service with. Its
  `contract_test.go` calls `identitytest.Contract`.
  The Go source entry also declares whether it uses a pod's proof key or can request a
  workflow result grant. The public Go client exposes the registered pod's settings through
  `PodIdentitySettings`; it does not re-export individual providers' constants.
- **One file in `internal/cipher/identity/boot`, `<kind>.go`**, behind
  `//go:build !cipher_no_<kind>`, which registers the broker's half.
- **One file in `internal/cipher/identity/providers`, `<kind>.go`**, behind the same tag, which
  registers the client's half for `agent-secrets`, its helper, `natsprobe`, the bus and
  `envoy-dispatch settings`.

`-tags cipher_no_<kind>` takes a provider out of both registries at once.

The TypeScript client keeps its own list of the same sources, `IDENTITY_SOURCES` in
`packages/cipher-client/src/environment.ts`, which adds the device login: its broker access token
is the broker's own, which no provider verifies. A source a provider adds goes in both lists.

## Adding a provider

1. Write `internal/cipher/identity/<kind>`. Its `Config` is what the broker reads from the
   environment (`LoadConfig`), and it implements `identity.ProviderConfig`: `Open` builds the
   provider from it, and `Exchanges` and `ExchangeFields` say what the boot's token-exchange line
   shows. Implement only the optional interfaces beside `ProviderConfig` in `settings.go` whose
   question the provider really answers, and assert each one the package implements
   (`var _ identity.ServingConfig = Config{}`), so a method that drifts fails to compile.
   Document each `BROKER_*` variable in a comment that opens with its name.
2. Register it in `internal/cipher/identity/boot/<kind>.go`, behind `//go:build !cipher_no_<kind>`:
   its kind; its rank, the order the broker reads the providers' settings and asks them its
   questions in; its listingRank, the order its listed identities join the exchange's policy and
   the order the providers are built in; its zero configuration and its loader; and the account
   readers and account form where its settings name an account.
3. If the provider supplies client sources, register them in
   `internal/cipher/identity/providers/<kind>.go`, behind the same build tag. Add each source's
   name, provider kind and reader to `IDENTITY_SOURCES` in `packages/cipher-client/src/environment.ts`.
4. Run the contract: a `contract_test.go` in the provider's package that calls
   `identitytest.Contract`. A provider whose tokens authenticate the broker's own callers has a
   `CallerVerifier` and names the account its fixture verifies to; one that has none names none.
5. Add the kind to the vets of the build that leaves it out (`.github/ci-gates/envoy-go.py`,
   which lists the kinds), which run `go vet -tags cipher_no_<kind>` over `./cmd/cipherd/`,
   `./cmd/cipher/`, `./cmd/cipher-helper/`, `./internal/cipher/...` and
   `./internal/cipherclient/...`. Such a build reads none of that provider's variables, so a value
   set for one is ignored, and an account of that kind in a setting is refused as an account of no
   form this build reads (`boot.AccountFormError`), which lists the forms it does read.
6. The reference pages are generated: `bun scripts/generate.ts` in `docs/site` must leave no
   diff, and `cipher-refgen` refuses a variable the code reads that no comment documents.

`internal/cipher/config` imports no provider package outside its tests. It holds the registry's
`boot.Settings` and asks it: `Settings.Serves`, `Settings.Check`, and `boot.ParseAccount` for an
account a setting names. A test that needs one provider's settings reads them with
`boot.ConfigOf`.

## What holds this

- `boot`'s `TestEachProviderStaysInItsPackage` fails when a package imports a provider outside
  the provider's own package or the two registries, or when a provider imports a consumer
  of identity (`config`, `api`, `enroll` and the others it lists).
- `boot`'s `TestEachRegisteredProviderRunsTheContract` fails when a registered provider's tests
  call no `identitytest.Contract`.
- `boot`'s `TestNoTokenTypeLiteralOutsideItsProvider` checks Go string literals outside the
  provider packages for duplicate token types.
- `boot`'s `TestClientSourcesAgree` runs the TypeScript client's
  `scripts/print-identity-sources.ts` and fails when the two clients' sources differ, apart from
  the device login, or when either names a provider the broker does not hold.
