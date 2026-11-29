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

1. Write `internal/cipher/identity/<kind>`. Its `Config` is what the broker reads from the
   environment (`LoadConfig`), and it answers `identity.ProviderConfig`: `Open` builds the
   provider from it, `Exchanges` and `ExchangeFields` say what the boot's token-exchange line
   shows. Add a method only for a question the provider really answers — `Serves`, `PodsServed`,
   `Check`, `Mentions`, `Services`, `WithShared`, `NATSAudienceSet`, `ResultWorkflows`,
   `LogSettings` are each optional, and the registry asks only the configurations that implement
   them. Document each `BROKER_*` variable in a comment that opens with its name.
2. Register it in `internal/cipher/identity/boot/<kind>.go`, behind `//go:build !cipher_no_<kind>`:
   its kind, its rank, its zero configuration, its loader, and the account readers and account
   form where its settings name an account.
3. Run the contract: a `contract_test.go` in the provider's package that calls
   `identitytest.Contract`. A provider that verifies the broker's own callers implements
   `identity.CallerProvider` and names the account its fixture verifies to; one that does not
   names none.
4. Vet the build that leaves it out: `go vet -tags cipher_no_<kind> ./...`, which CI runs for
   every kind (`.github/ci-gates/envoy-go.py`). Such a build reads none of that provider's
   variables, so a value set for one is ignored, and a setting that names an account of that kind
   refuses the start, naming the kind.
5. The reference pages are generated: `bun scripts/generate.ts` in `docs/site` must leave no
   diff, and `cipher-refgen` refuses a variable the code reads that no comment documents.

`internal/cipher/config` imports no provider package outside its tests. It holds the registry's
`boot.Settings` and asks it: `Settings.Serves`, `Settings.Check`, and `boot.ParseAccount` for an
account a setting names. A test that needs one provider's settings reads them with
`boot.ConfigOf`.

## What holds this

- `boot`'s `TestEachProviderStaysInItsPackage` fails when a package other than the provider's own
  and the registries imports a provider package, and when a provider imports a consumer of
  identity (`config`, `api`, `enroll` and the others it lists).
- `boot`'s `TestEachRegisteredProviderRunsTheContract` fails when a registered provider's tests
  call no `identitytest.Contract`.
