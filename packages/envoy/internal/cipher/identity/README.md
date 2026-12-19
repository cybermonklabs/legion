# Caller identity providers

`internal/cipher/identity` holds what every caller identity provider of the broker implements
(`identity.go`) and the registry the broker reads them through (`registry.go`). A provider is the
code for one kind of caller token: a pod's projected service-account token, a Google identity
token, a GitHub workflow run's token.

## Where a provider's code goes

Each provider is two things, and nothing else in the module names it:

- **One package, `internal/cipher/identity/<kind>`** (`kubernetes`, `google` and `github` today).
  It holds the provider's verifier, the token types it adds to the RFC 8693 exchange, its
  decision, its principals and subjects, and the parsing of its own `BROKER_*` variables, each
  documented there: cipher-refgen reads that package for the broker's configuration page. Its
  `contract_test.go` calls `identitytest.Contract`.
- **One file in `internal/cipher/identity/boot`, `<kind>.go`**, behind
  `//go:build !cipher_no_<kind>`, which registers the provider. `-tags cipher_no_<kind>` builds the
  broker without it.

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
4. Add the kind to the list of the `go_vet_cipher_no_<kind>` targets in `packages/envoy/BUILD.bazel`:
   CI runs each as it runs every test target a change reaches, with nothing to add elsewhere. Each
   builds the cipher commands and the packages under `internal/cipher` and `internal/cipherclient`
   (`go_vet_cipher_targets`) under `-tags cipher_no_<kind>`, which runs go vet's analyzers on each
   and on every package they import (rules_go's nogo, `bazel/go/vet.bzl`), so a consumer of the
   registry that no longer compiles or vets without the kind fails it. Such a build reads none of that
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

- `boot`'s `TestEachProviderStaysInItsPackage` fails when a package other than the provider's own
  and the registry imports a provider package, and when a provider imports a consumer of
  identity (`config`, `api`, `enroll` and the others it lists).
- `boot`'s `TestEachRegisteredProviderRunsTheContract` fails when a registered provider's tests
  call no `identitytest.Contract`.
