# Contracts

The rules for the data two programs of this repository exchange.
Each rule names the code or the test that holds it; a rule held by review says so.

## What a contract is

A contract is a shape that one program writes and another reads: an HTTP request or answer, a bus message, a file one program writes and another reads, or a value two languages must agree on.
Each one this repository generates is an entry of the register, `contracts/register/<id>.yaml`.

## The writer holds the one source

The program that writes a shape holds its one source, and every other copy is generated from it or held to it by one shared table of cases.
`bun run contracts:check` fails on a register entry whose source does not exist (`scripts/contracts.ts#checkRegister`).

## One direction

A shape goes from Go, to the document Go emits (OpenAPI or JSON Schema), to the TypeScript generated from that document.
A zod schema is the source only where TypeScript alone reads and writes the shape.
`bun run contracts:check` fails on a step that writes Go from TypeScript, except a `packages/contracts/scripts/gen-go.ts` step whose output names the child that ends it: `envelope`, `closed-sets` or `events` (`scripts/contracts.ts#checkRegister`).
A TypeScript file a step's command names is its `ts_closure`, so its imports are read as its inputs, or one of the step's declared inputs or outputs (`scripts/contracts.ts#stepProblems`).
Those imports are its relative imports, which `bun build --packages=external` follows, and, transitively, each workspace package it imports by name as Bun resolves it, which that build leaves out, with that package's `package.json`; an installed package is not one of them, since `bun.lock` and the pins in `package.json` stand for it (`scripts/contracts.ts#tsClosure`).

## Generators and their versions

| Generator | Version | Pin | Writes |
| --- | --- | --- | --- |
| swaggest openapi-go, through `go run ./cmd/dispatch openapi` | v0.2.61 | a `require` of `packages/envoy/go.mod` | the `/api/v1` and `/api/v2` documents |
| swaggest jsonschema-go, which openapi-go builds on | v0.3.78 | a `require` of `packages/envoy/go.mod` | the schemas of those documents |
| gofmt | Go 1.27.3 or newer | the `go` line of `packages/envoy/go.mod`, a minimum: `bun run contracts` and `bun run contracts:check` format with the gofmt of the toolchain that module's `go.work` and `go.mod` select, which is that version or a newer one, and refuse when no such toolchain can run there; CI's contracts jobs install exactly that version | the formatting of every generated Go file |
| `packages/contracts/scripts/gen-go.ts` | this repository's | the script itself | the Go copies of TypeScript constants and schemas, until the children named above end them |
| `packages/contracts/scripts/gen-api.ts` with openapi-typescript | 7.13.0 | an exact version in `packages/contracts/package.json` | the Dispatch API's TypeScript types, from the `/api/v1` and `/api/v2` documents |
| `packages/contracts/scripts/gen-api.ts` with json-schema-to-typescript | 16.0.0 | an exact version in `packages/contracts/package.json` | the TypeScript types of the envelope schema and of the Dispatch frame schema |

A Go library is pinned by a `require` of the module that uses it, a Go tool by a `tool` directive in `tools/go.mod`, and a TypeScript generator by an exact version in a `package.json`.
`bun run contracts:check` fails on a generator without its pin (`scripts/contracts.ts#checkRegister`).
A change that adds a generator adds its row here in the same pull request.
`packages/contracts/scripts/gen-go.ts` run by itself, outside those two commands, formats with the gofmt on PATH where the tree holds no `packages/envoy/go.mod` or the host has no `go`, so its output there holds no pin.

## The register

Each register entry names its `id`, `family`, `owner` and `release` (the release tag prefixes of the programs that ship it); its `baseline_path` (the document's path in a release made before releases attached documents, or `{none: <reason>}`); its `source`; each `step` with its generator, its inputs and its outputs; every `writer` and every `reader`, each with the `releases` that ship it; and its `compatibility`: `oasdiff`, `corpus`, `cases`, `replay` or `{none: <reason>}`.
A generator step also names its `list`, the command that prints every output its generator can write.
A writer or reader in another repository names that repository, and is neither looked for nor held to this repository's release prefixes.
A register file holds no other key: a misspelled one fails its load.
`bun run contracts:check` prints every entry and fails on a register that holds no entry at all, a missing field, an empty `release`, a writer or reader without `releases`, a release prefix no `release-push.sh` call in `.github/workflows` tags, an entry source, output, writer, repository-local reader or step input that does not exist, a step input that is a directory, one output two steps write, and an output a generator lists or a step writes that no entry names.
Each of this repository's own script generators is asked for its outputs whatever the register holds, so deleting the entries of one names its outputs rather than leaving them checked by nothing; `bun run contracts` refuses an empty register too, and writes nothing.
`scripts/contracts.test.ts` holds each of these.

## The commands

- `bun run contracts` runs every step of the register in dependency order and writes every output into the tree, then `packages/contracts/generated/stamp.json`, the inputs it read and a digest of each directory listing it read.
  It needs `go` and `bun`, and names a missing one before any step runs.
  It reads its inputs before the steps run, and writes no stamp when an input or a directory listing it records changed while they ran, naming it, since the outputs may come from the earlier bytes (`scripts/contracts.ts#writeContracts`).
  An output that already holds its render is left alone, and a changed one is written whole and renamed into place, its temporary file outside every directory the stamp lists: a run beside another over the same inputs changes no output and no listing.
  Two runs at once over inputs that change while they run are not made safe beyond that: the run that sees the change writes no stamp.
  Each package script that builds, type-checks or tests with an output (`bun test`, `bun build`, `vite build`, `tsc`) runs it first, and no install script generates anything.
  A CI job that reads an output runs it in a step of its own after its install, and its filter reads what the command reads (`.github/ci-notes/ci.md`, "contract_outputs").
  An image builds the outputs in the stage that runs the package script, which therefore holds Go and the register (`packages/envoy/docker/Dockerfile`'s web stage, `packages/daemon/docker/worker.Dockerfile`'s plugin stage).

- `bun run contracts:check` runs the same steps into a scratch directory, compiling Go through `go -overlay` so a compile reads the regenerated files rather than the committed copies, and fails naming each committed output that differs.
  CI's `contracts / check` job runs it on the checkout as it came.

- A `bun test` whose `bunfig.toml` names `packages/contracts/scripts/stamp-preload.ts` (the root's, and each package's whose tests read an output), and the dashboard's `vite build`, fail at once when an output is missing or the stamp no longer matches an input, naming `bun run contracts` and each path that differs (`packages/contracts/scripts/contracts-stamp.ts#assertContractsFresh`).

## The generated layout

Every generated file that is not committed is under `packages/contracts/generated/<id>/`, the register entry's id: `types.ts`, the TypeScript types, and `index.ts`, which re-exports them, beside any document a step writes there.
A module outside `packages/contracts` imports one as `@legion/contracts/generated/<id>`, the package's one `./generated/*` export, and imports its types alone.

## The commit rule

A generated Go file is committed only where `go build` or `go test` reads it, one file per source, with Go's one-line `// Code generated ... DO NOT EDIT.` header.
Every other generated file is a build output that git ignores, except the tracked files a register entry marks `tracked` with its reason and the child that ends it.
Never edit a generated file: change its source and run `bun run contracts`.
`bun run contracts:check` fails on an output its entry marks `tracked` that git does not track or that names no reason or child, a generated file other than Go that git tracks with no such mark or that lies outside `packages/contracts/generated/`, any file under `packages/contracts/generated/` that git tracks and no entry names, and a committed Go file without that one-line header before its `package` clause (`scripts/contracts.ts#drift`).
It also fails on an output with more than one source whose entry names no `multiple_sources` child that ends that (`scripts/contracts.ts#checkRegister`).

## The wire-package import rule

A package a client imports to read the wire imports the standard library and named leaf packages only: no `net/http` and no server package.
`packages/envoy/listenerwire/deps_test.go` holds it for the listener's wire package.
A wire package holds protocol declarations only, among them pure helpers that construct, parse or validate those declarations, and no transport or server implementation.
Held by review.

## The export-map rule

A module outside `packages/contracts` imports a generated module through an export of `packages/contracts/package.json`, never by a path into the package, and imports its types alone.
Held by review.

## The conditional-read rule

A read a client repeats carries an `ETag`, and an `If-None-Match` that still matches is answered `304 Not Modified`.
Held by review.

## One shape per operation

Each operation of a first-party HTTP API answers one shape per status, the shape its document declares.
Held by review.

## The refusal shape

A new server refuses with `{code, error}`: a code a program branches on, and the text a person reads.
Held by review.

## Copies across languages

A shape both languages hold is generated, or both read one shared table of cases.
Held by review until `bun run contracts:check` scans for hand copies.

## Integer bounds and null lists

A 64-bit integer a TypeScript reader decodes carries a bound at or below 2^53 − 1, and a list that may be absent is declared so in the document, never sent as `null` where the document says a list.
Held by review until `bun run contracts:check` reports each schema that breaks it.

## The change census

A pull request that adds a refusal, makes a field required, removes or renames a field, or changes a signature at a process or package boundary carries the `## Contract change census` of `.github/pull_request_template.md`: each register entry it changes, the search commands run at its head with the hits of each, each hit's disposition, and the rollout.
Held by review, which re-runs those commands at the head and reads a disposition for every hit (`packages/daemon/internal/prompts/roles/core/reviewer.md`).

## Agreeing a change with each reader's owner

Change a contract so that the readers already deployed can still read it: no rollout updates both sides at once.
A change that a deployed reader cannot read is agreed with that reader's owner first, and lands in the release after the one that stops reading the old shape.
Held by review.
