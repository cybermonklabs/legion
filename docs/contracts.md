# Contracts

The rules for the data two programs of this repository exchange.
Each rule names the code or the test that holds it; a rule held by review says so.

## What a contract is

A contract is a shape that one program writes and another reads: an HTTP request or answer, a bus message, a file one program writes and another reads, or a value two languages must agree on.
Each one this repository generates is an entry of the register, `contracts/register/<id>.yaml`.
`bun run contracts:check` fails on a generated output that no entry names (`scripts/contracts/drift.ts#inventory`).

## The writer holds the one source

The program that writes a shape holds its one source, and every other copy is generated from it or held to it by one shared table of cases.
`bun run contracts:check` fails on a register entry whose source does not exist (`scripts/contracts/register-check.ts#checkRegister`).
An entry whose document a Go emitter writes names in its `source.paths` the Go that document is reflected from.
`bun run contracts:check` fails on each Go file of the emitter step's Go closure that declares a type the document carries as a component schema and that no source path of the entry covers, naming the file and the entry (`scripts/contracts/sources.ts#sourcePathProblems`).
A declaration matches a component by its name, first letter upper-cased, as the emitter names a component after its Go type (`packages/envoy/internal/dispatch/api/openapi.go#openAPISchemaName`), and by its shape (`scripts/contracts/sources.ts#carriedTypes`).
A struct matches when its members, named as `encoding/json` names them, are the component's properties, or are among them where it embeds a type its file does not declare; another named type matches a component with no properties.
So a type of the same name and another shape, as another package may declare, asks for no source path, and a type the emitter renames in its own table of names is not matched: review holds the file that declares it.

## A limit both sides enforce

A limit that both a server and a client enforce is one exported constant of `packages/contracts/src`, which `packages/contracts/scripts/gen-go.ts` writes into Go as `contracts.<Name>`.
No other file writes that number a second time, in either language.
`bun run contracts:check` holds the Go copy to the constant (`scripts/contracts/drift.ts#drift`), and review holds that no file writes the number itself.

## Copies across languages

A shape both languages hold is generated, or both read one shared table of cases.
`bun run contracts:check` scans the tree for hand copies of each entry's schemas (`scripts/contracts/scan.ts#copyScan`).
It reads every file `git ls-files -z -co --exclude-standard` lists, tests and research code included: each TypeScript file with the TypeScript compiler (`packages/contracts/scripts/contracts-scan.ts`), and each Go file with `go/parser` (`tools/contractscan`, which it runs as `GOWORK=off go -C tools run ./contractscan <root>`).
An entry's own source paths and outputs are outside its scan, and inside every other entry's.
A `sameoutput` directory and a Go test file whose name starts with `sameoutput_` are read as every other file.

An entry's schema names are the `components.schemas` keys of its OpenAPI documents, and the `$defs` and `definitions` keys of its JSON Schema documents with each document's root, which its `title` names, else the entry's `root_name`, else the fragment of `source.symbol` where that symbol's file is the document.
The name rule matches a declaration whose name is a schema name, exactly and case-sensitively.
It reads Go type, `const` and `var` declarations at file level and in functions, Go functions, and Go methods by their bare name, each located as `Type.Method`.
It reads TypeScript type aliases, interfaces, enums and named classes at any depth, variables whose initializer is a zod schema, functions, and `const`, `let` and `var` at any depth, loop heads and catch clauses included.
A chain that reads a parse result (`parse`, `safeParse`, their async forms, `decode`, `safeDecode`, `encode`, `data`, `error`, `success`, `issues`) is no zod schema.
It reads no Go short declaration, parameter, result or receiver, no TypeScript parameter, destructuring binding or class member, and no field, interface member, object key, import or re-export.

The structural rule matches, for a schema of three or more members, a zod object or a Go struct that declares every required member, or every declared member where the schema requires none; a member the copy adds stops no match.
A Go struct's members are the names `encoding/json` gives it: a field's tag name, else its own name where it is exported, none for `json:"-"`, and the fields of each embedded struct, promoted as `encoding/json` promotes them, so the shallowest wins, then a tagged one, and two that still compete vanish.
An embedded type of another package is read from source found by `go list`.
A file uses the nearest `go.mod` in the scanned tree and the nearest `go.work` above that module.
Outside a module, it uses the nearest `go.work` above the file.
With neither, the scan creates an empty module outside the tree and lists imports there, so only the standard library resolves.
The scan looks for no `go.mod` or `go.work` above the tree's root, so a tree copied inside another checkout is never read in that checkout's build.
A `use` or `replace` in a `go.work` or `go.mod` of the tree still takes part, whether the directory it names is inside the tree or outside it.
A zod object's members follow `.extend`, `.merge`, `.pick`, `.omit` and spreads of a shape, through the zod objects of its file and of the repository's own modules, each name read by the binding its scope gives it.
A zod object or a struct no declaration names is located by the declaration that holds it, a slash, and the keys or fields between them (`build/object`, `Config/Server`), with its place among those of that name.

A `z.object` or `z.strictObject` call is a builder when its shape has run-time member names from a parameter, a parameter-derived value, a selected spec or a computed key.
The checker must establish that source of run-time names; an opaque call alone is not a builder, and a finite typed shape is read normally.
A spec is selected at run time only when its index or selector is not one literal value.
A fixed selection, by a literal or const index, `.at` of a literal, a property name or destructuring, reads the origin of the value it selects, never of an unselected sibling: a selected parameter is a builder, and a selected opaque value still fails by declaration.
The report prints each builder with its path, stable locator, `at` and reason instead of refusing it for unknown members.
The structural rule reads the builder's members where they are written: schema-valued object literals wherever they stand, including literals returned by a tool spec's `arguments` callback, and caller literals combined with any members the builder itself declares.
Literal values must have zod schema types or satisfy the `SchemaNode` tool-schema contract of `packages/contracts/src/tool-schema.ts`.
These candidates have structural-only categories, `ts-schema-literal` and `ts-builder-call`, and never enter the name rule.
A direct zod object's shape literal and call are one occurrence.
Caller literals can be supplied directly or through lexical aliases.
The identity of a synthetic builder call includes the printer-normalized call, builder and supplied literals with the resolved member names, so changing a dependency cannot seed a newly copied call as unchanged.
An optional schema value still declares its member; optionality is retained without strengthening the member-containment rule.
The checker reads spreading literals property by property, never trusts an inferred type that lost a spread's index signature, and still refuses every unresolved non-builder.
Pinned zod constructor chains are read from their lexical imports when syntax proves their schema values.
Other candidates use the type checker, grouped by each file's nearest `tsconfig.json`.
Up to 64 external modules share a program and checker only when their combined import closure adds no global effects beyond the configuration's common libraries and automatic types.
Scripts, augmenting modules, files without a configuration and unsafe import closures use single-root programs.
Programs of one configuration reuse parsed sources and module resolutions, including cached resolutions of installed libraries.
The scan releases each program and checker before the next chunk, and releases each configuration's compiler state before starting the next configuration.
The tolerant delivery shapes retain their keys through a mapped return type; the helper's emitted JavaScript is unchanged.

The check prints each match with its rule, entry, schema, file, symbol, first line and category.
It fails, naming the declaration, on an unresolved non-builder object or struct, and on a file the scan cannot parse or an entry document it cannot read.

Classify each entry-schema/declaration pair separately.
The register's `copies` rows name declarations with their deleting child.
A real copy stays listed in `copies` on its own contract, even when the scan does not match that pair.
When no own-contract pair exists, it stays listed in `copies` on the incidental pairs through which the scan reaches it.

`kept_names` covers exact name matches of another concept, and `kept_matches` covers structural matches of another contract.
A real copy may have a kept row on an incidental pair only while that same declaration has an own-contract `copies` row.
That own-contract row's `child` must delete that declaration.
The kept row's `reason` must name that `entry:schema` pair and its deleting child.
A declaration that is a canonical producer of another registered contract is not a copy of the matched contract.
Review holds these per-pair classifications.

A row whose declaration is absent or ambiguous fails; a kept name must still match a schema name, and a kept match must still structurally match its schema.
A frozen reader prints its release and immutable commit or captured-bytes sha256 provenance.
One row covers one declaration under one schema, and a duplicate row cannot invent another occurrence.
One declaration may have associations to several schemas; the report counts those associations separately from physical declarations.
Each declaration is located by its `path`, its `symbol` and its `at`, the trimmed text of its first line with `#<n>` where several declarations of that symbol in the file share it.
Its canonical text uses the TypeScript printer or `go/printer`, with no comment and no source layout; synthetic builder calls retain their parsed input identities too.

The copy associations of each established schema only shrink against `origin/main` (`scripts/contracts/copy-history.ts`).
The same entry id and schema name retain history through shape edits.
A renamed or relocated schema is matched by normalized shape, first within the same entry and then across all base entries.
The shape inlines local references, represents cycles by position, sorts object keys and drops `title`, `description`, `examples`, `default` and `x-` annotations.
An ambiguous match for a schema with copy rows fails and names every candidate; its rows are never compared with a union.
When no base register file has a `copies` key, the head lists seed the first inventory.
An empty base `copies: []` key establishes history too.
A genuinely new schema may also seed, but each seed declaration must exist unchanged at its base path, with multiplicity preserved per schema.
Changes to a locator do not add a physical declaration.
When shape matching needs the base documents, the check runs the base's own frozen install and contracts command in a detached temporary worktree and removes that worktree afterward.
The base commands unset the caller's `GOWORK`, so they select the base's workspace; an explicit `GOWORK=off` inside the base command still applies.
A failed base read or build fails the check, never supplies an empty base.

An old copy in a `sameoutput` directory, or in a Go test file whose name starts with `sameoutput_`, is exempt only when its directory's `rows.json`, or the test file's sibling `sameoutput_rows.json`, names that one declaration.
A production Go file whose name starts with `sameoutput_` has no such exemption: its match fails as every other file's does.
The metadata gives its row id, merge-base path and symbol, a partial-function line range where needed, and the current name and file for a renamed copy.
The check reads that immutable merge-base source with the same parsers as the current tree.
Historical TypeScript literals use their immutable repository import closure, including JavaScript modules it passes through, and local compiler configuration, not live workspace declarations.
The immutable closure follows full module syntax, including namespace re-exports and reference directives.
An entire old declaration must still have the same parsed contents, apart from its recorded name change.
Only unchanged nested declarations from the named original, within its recorded partial-function range, share the exemption.
A new nested copy does not become old by being added inside the named function.
The report prints each exempt match with its row id.
A comparison file is not exempt, and no register list may name a file there.
After selecting the landing base, CI derives and deduplicates these metadata commits through the checker's own metadata reader (`scripts/contracts/comparison-sources.ts`).
It fetches each exact SHA through `fetch-depth-if-shallow.sh --depth=1`, without fetching all history or making a full clone shallow.
The pristine generated-file check still runs before writing outputs, and missing immutable source still fails.

Each match fails, naming its rule, entry, schema and declaration, unless a list row covers it or a `sameoutput` metadata row exempts it (`scripts/contracts/copies.ts`).
An absent `copies`, `kept_names` or `kept_matches` key covers no match, the same as an empty list.
The keys the base register files write do not change which matches fail.
The rows of `scripts/contracts/copies.test.ts`, `copy-history.test.ts`, `copy-history-controls.test.ts`, `copy-base-workspace.test.ts`, `sameoutput.test.ts` and `sameoutput-boundaries.test.ts` hold the list and history rules.
The rows of `scripts/contracts/scan.test.ts`, `packages/contracts/scripts/contracts-scan.test.ts` and the `TestContractScan*` rows of `tools/contractscan` hold the scanners.

| Scanner | Version | Pin | Reads |
| --- | --- | --- | --- |
| the TypeScript compiler, `typescript`, through `packages/contracts/scripts/contracts-scan.ts` | 5.9.3 | an exact version in the `devDependencies` of `packages/contracts/package.json`: `bun run contracts:check` fails on another pin, and on a compiler of another version loaded | every TypeScript file the scan reads |
| `go/parser` and `go/printer`, through `tools/contractscan` | Go 1.27.3 or newer | the `go` line of `tools/go.mod`, a minimum | every Go file the scan reads |

## Case tables

A rule both languages run is held by one table of cases, `<owner package dir>/testdata/cases/<rule>.json`: `{"rule", "source", "cases": [{"name", "input", "want"}]}`, where `source` is the rule's `<path>#<symbol>`.
An entry's `cases` names each table with the test files that read it: a Go `_test.go` file that calls `contracttest.Cases` of the `github.com/sjawhar/envoy/contracttest` package it imports, or a TypeScript `.test.ts` file that calls the `cases` it imports from `@legion/test-fixtures/contracts`, with the table's path as a literal (`scripts/contracts/cases.ts#caseProblems`).
`bun run contracts:check` fails, naming the table, on a named table that is missing, is not JSON or is not of that shape.
A table is not of that shape when its `rule` or `source` is empty, its `rule` is not its file's name, it holds no case, two of its cases share a name, or a case has no `input` or no `want`, even where JSON null is the value it would hold.
It fails, naming the table and the reader, on a reader that does not call the harness with that literal path.
The check reads a TypeScript reader with the TypeScript compiler and a Go reader as Go's tokens, so the text of a call that a comment or a string holds is no call, and neither is a call to a function of the same name that the reader does not import from the harness (an alias or a namespace import of it counts).
It also fails, naming the table and the reader, on a Go reader that some plain test build leaves out: a name that starts with `_` or `.`, a name that ends in a GOOS or GOARCH value before `_test.go`, or a `//go:build` or `// +build` line before the package clause.
The check reads text and runs no reader, so a harness call that the test never reaches still counts as a read.
An entry whose `compatibility` is `cases` names one table at least, and each of its tables has a Go reader and a TypeScript reader: it fails otherwise, naming the entry, and the table where one is at fault.
The tables of an entry of another `compatibility` keep every other rule, with readers in either language.

The harness reads a table by its path from the repository's root: the first directory from the test's working directory up that holds `.git` or `.jj`, even past a nested Go workspace.
Under Bazel, the Go harness uses `testcheckout.Runfile` to find its declared case tables and recordings in the runfiles tree (`packages/envoy/contracttest/cases.go#Cases`, `packages/test-fixtures/src/contracts.ts#cases`).
It runs one test per case, named by the case, and fails it, naming the case and the table, where the answer, as JSON, is not the case's `want`.
It fails the test that reads the table, naming the table, where the table is missing, is not JSON or is not of the shape above.
`TestCasesFailsNamingTheCase`, `TestCasesFailsNamingAMalformedTable` and `TestCasesFindsRepositoryPastNestedGoWorkspace` in `packages/envoy/contracttest`, and the `cases` rows of `packages/test-fixtures/src/contracts.test.ts`, hold each of these.

Cases are only added.
`bun run contracts:check` reads the base, `origin/main`, and each case of a table the base registers must still be held, equal in `name`, `input` and `want`, by a table the tree registers for the same rule, wherever that table now lies (`scripts/contracts/base.ts`).
The base reader reads the case paths and the copy history fields alone, so unknown keys still belong to the base's reader (`packages/contracts/scripts/contracts-register.ts#parseBaseRegisterFile`).
A case changed or deleted fails, naming its rule and its name; a rule that no table of the base registers appears for the first time.
An `origin/main` that `git rev-parse --verify` cannot read fails the check, naming the ref, and is never read as an empty base.
CI's `contracts / check` job points `origin/main` at the commit the run's tree lands onto before the check runs, since its checkout holds none.
The rows of `scripts/contracts/cases.test.ts` hold each of these, running the command.

## Replay recordings

An entry with `compatibility: replay` names its repository-relative `pin` file and its `record` command; no other compatibility names those fields.
Its recordings live in `contracts/replay/<id>/<pinned version>/`, with each `/`, `:` and `@` of the pin value replaced by `_` in the version directory.
`bun run contracts:check` refuses a changed or deleted recording against `origin/main`, naming it, and a current pin with no recording directory, naming the pin and the directory it expects (`scripts/contracts/replay.ts#replayProblems`).
Added recordings pass.
`contracttest.Replay(t, id, read)` and `replay(id, read)` of `@legion/test-fixtures/contracts` pass every recording of every version through the entry's readers as committed, with no unknown member added.
Each row is named by its version directory and file, and a reader error fails that row naming the recording; an id with no recordings fails.
The `TestReplay*` rows of `packages/envoy/contracttest` and the `replay` rows of `packages/test-fixtures/src/contracts.test.ts` exercise the two pins of `contracts-test-replay`, and `scripts/contracts-replay.test.ts` holds the command's replay rules through the fixture register.

## One direction

A shape goes from Go, to the document Go emits (OpenAPI or JSON Schema), to the TypeScript generated from that document.
A zod schema is the source only where TypeScript alone reads and writes the shape.
`bun run contracts:check` fails, naming the entry, on an entry whose `source.symbol` the copy scan reads as a zod schema and that names a Go reader or writer: a `.go` file, or a directory that holds one (`scripts/contracts/scan.ts#zodSourceProblems`).
`bun run contracts:check` fails on a step that writes Go from TypeScript, except a `packages/contracts/scripts/gen-go.ts` step whose output names the child that ends it: `envelope`, `closed-sets`, `events` or `cli-actions-go` (`scripts/contracts/register-check.ts#checkRegister`).
Such a step is also the one transition a zod source with a Go reader or writer may keep until that child ends it.
A TypeScript file a step's command names is its `ts_closure`, so its imports are read as its inputs, or one of the step's declared inputs or outputs (`scripts/contracts/steps.ts#stepProblems`).
Those imports are its relative imports, which `bun build --packages=external` follows, and, transitively, each workspace package it imports by name as Bun resolves it, which that build leaves out, with that package's `package.json`; an installed package is not one of them, since `bun.lock` and the pins in `package.json` stand for it (`scripts/contracts/inputs.ts#tsClosure`).

## Generators and their versions

| Generator | Version | Pin | Writes |
| --- | --- | --- | --- |
| swaggest openapi-go, through `go run ./cmd/dispatch openapi` | v0.2.61 | a `require` of `packages/envoy/go.mod` | the `/api/v1` and `/api/v2` documents |
| swaggest jsonschema-go, which openapi-go builds on | v0.3.78 | a `require` of `packages/envoy/go.mod` | the schemas of those documents |
| gofmt | Go 1.27.3 or newer | the `go` line of `packages/envoy/go.mod`, a minimum: `bun run contracts` and `bun run contracts:check` format with the gofmt selected by the root `go.work` and the module's `go.mod`, which is that version or a newer one, and refuse when no such toolchain can run there; CI's contracts jobs install exactly that version | the formatting of every generated Go file but oapi-codegen's, which formats its own |
| `packages/contracts/scripts/gen-go.ts` | this repository's | the script itself | the Go copies of TypeScript constants and schemas, until the children named above end them |
| `packages/contracts/scripts/gen-api.ts` with openapi-typescript | 7.13.0 | an exact version in `packages/contracts/package.json` | the Dispatch API's TypeScript types, from the `/api/v1` and `/api/v2` documents |
| `packages/contracts/scripts/gen-api.ts` with json-schema-to-typescript | 16.0.0 | an exact version in `packages/contracts/package.json` | the TypeScript types of the envelope schema and of the Dispatch frame schema |
| `packages/contracts/scripts/gen-reader.ts` with ajv | 8.20.0 | an exact version in the `dependencies` of `packages/contracts/package.json`, since `check.js` imports it | the Ajv checks of an entry's reader module |
| `packages/contracts/scripts/gen-reader.ts` with ajv-formats | 3.0.1 | an exact version in the `dependencies` of `packages/contracts/package.json`, since `check.js` imports it | the formats those checks read |
| `packages/contracts/scripts/gen-reader.ts` with openapi-typescript | 7.13.0 | an exact version in `packages/contracts/package.json` | the types of an entry's reader module |
| oapi-codegen (`github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen`), through `go tool oapi-codegen` in `tools` with `GOWORK=off` | v2.9.0 | a `tool` directive and a `require` of its module in `tools/go.mod` | the Go types of an entry's OpenAPI document, for a Go reader whose module cannot import the owner's package (below) |

A Go library is pinned by a `require` of the module that uses it, a Go tool by a `tool` directive and a `require` of its module in `tools/go.mod`, and a TypeScript generator by an exact version in a `package.json`.
An npm step's generator names its package, and in `with` each other package its script runs, each an exact version of the one `package.json` it names as its pin.
`bun run contracts:check` fails on a generator without its pin (`scripts/contracts/pins.ts#pinProblem`).
A change that adds a generator adds its row here in the same pull request, and `scripts/contracts/pins.test.ts` holds each npm generator of the register to its row's version, and each Go tool to the version its module's `require` in `tools/go.mod` holds.
`packages/contracts/scripts/gen-go.ts` run by itself, outside those two commands, formats with the gofmt on PATH where the tree holds no `packages/envoy/go.mod` or the host has no `go`, so its output there holds no pin.

## The register

Each register entry names its `id`, `family`, `owner` and `release` (the release tag prefixes of the programs that ship it); its `baseline_path` (the document's path in a release made before releases attached documents, or `{none: <reason>}`); its `source`; each `step` with its generator, its inputs and its outputs; every `writer` and every `reader`, each with the `releases` that ship it; and its `compatibility`: `oasdiff`, `corpus`, `cases`, `replay` or `{none: <reason>}`.
A generator step also names its `list`, the command that prints every output its generator can write.
An output names, where they apply, its `tracked` mark (the commit rule, below), the `exception` child that ends the gen-go.ts step that writes it, and, for a Go output, its `sources` with the `multiple_sources` child that ends a Go output of more than one source.
An output of `kind: values` is JSON data a step emits, and names the `schema` of the entry's document the data is; the entry's reader module exports it (below).
A writer or reader in another repository names that repository, and is neither looked for nor held to this repository's release prefixes.
A register file holds no other key: a misspelled one fails its load.
An entry may also name `checks`, the schemas of its document its TypeScript readers check, as `{answers, requests}`; `report_off`, each report part (`closed-objects`, `closed-sets` or `unbounded-integers`) it turns off, with the reason it is off; `cases`, its case tables (above); `root_name`, the schema name of its JSON Schema documents' root where the root has no `title` (above, "Copies across languages"); `notes`, a string; and `copies`, `kept_names` and `kept_matches`, the rows of the copy scan.
A row of those three names a declaration by its `path`, its `symbol` and, where its file declares that symbol more than once, `at`, the trimmed text of its first line.
A `copies` row names the `schema` it copies and the `child` that deletes it.
A `kept_names` row names its `reason`, and a `kept_matches` row its `schema` and `reason`, under "Copies across languages".
A kept match that freezes a former released reader carries `frozen_reader: {release, provenance}`, the provenance `{commit: <40 hex digits>}` or `{sha256: <64 hex digits>}` of the bytes it holds.
The register's reader refuses a row it cannot type, naming the file and the row: among them a `copies` row without `path`, `symbol` or `child`, a `frozen_reader` without a well-formed `provenance`, a `report_off` part of no such name or with no reason, and a `values` output without its `schema` (`packages/contracts/scripts/contracts-register.ts`).
`bun run contracts:check` prints every entry and fails on each of these:

- a register that holds no entry at all, and a register file that is not YAML, is not named `<id>.yaml` or holds a key the register does not know;

- an entry without `family`, `owner`, `release`, `baseline_path`, `compatibility` or `source.paths`, an empty `release`, and a `compatibility` of `{none: <reason>}` with no reason;

- a writer or reader without `releases`, and a release prefix of an entry or of a reader that no `release-push.sh` call in `.github/workflows` tags;

- a source path, the file of a source symbol, a writer and a reader in this repository that does not exist;

- a step input that matches nothing and that no step writes, a step input that is a directory, a `ts_closure` that is no file, and a TypeScript file a step's command names that its `ts_closure`, inputs and outputs do not name;

- one output two steps write, a step that writes no file at an output it declares, and an output a generator lists or a step writes that no entry names;

- a Go output of more than one source whose entry names no `multiple_sources` child, a Go file the source paths of an emitter's entry do not cover, a generator without its pin, and a step that writes Go from TypeScript outside the gen-go.ts exception;

- an entry that lists `checks` or a `values` output and runs no `packages/contracts/scripts/gen-reader.ts` step, and each schema a report part that is on finds (below).

Each of this repository's own script generators is asked for its outputs whatever the register holds, so deleting the entries of one names its outputs rather than leaving them checked by nothing; `bun run contracts` refuses an empty register too, and writes nothing.
The rows of `scripts/contracts/register-check.test.ts`, `scripts/contracts/step-problems.test.ts`, `scripts/contracts/steps.test.ts`, `scripts/contracts/write.test.ts`, `scripts/contracts/drift.test.ts` and `scripts/contracts/pins.test.ts` hold each of these, running the command or the function it runs, and those of `packages/contracts/scripts/contracts-register.test.ts` the reader's refusals.

The command's tests also read a fixture register: the production register's entries, then each entry of `packages/contracts/scripts/testdata/register` and `packages/envoy/contracttest/testdata/register`, through the same reader and held by the same checks (`packages/contracts/scripts/contracts-register.ts#FIXTURE_REGISTER`).
No field turns a check off for a fixture entry, and one that takes a production entry's id, writes a production output or names a production step with another invocation fails.
`bun run contracts` and `bun run contracts:check` read `contracts/register` alone, so neither sees a fixture entry.
The fixture contract, `contracts-fixture`, is the document its own emitter step writes: `packages/envoy/contracttest/internal/fixturedoc`, a package of the Dispatch server's module on that module's swaggest pins, which the step runs through `cmd/emit` and the Go tests of `contracttest` call in their own process.
It holds an open answer, a closed answer, a component a request and an answer share, an open set, a bounded integer, a list that is never `null` and one that may be, a no-content answer and a `text/plain` answer, and the emitter also writes a `values` output.
Its reader step writes its reader module, which checks two answers and one request.
Its gotypes step writes the Go types of its document into `packages/contracts/scripts/testdata/gotypes` (below, "A Go reader in another module").
The rows of `scripts/contracts/fixture-register.test.ts` hold the fixture register and its contract, and those of `packages/contracts/scripts/contracts-ajv.test.ts` build its reader module through the same steps into a directory of their own.

## A writer's tests check its answers

A server's handler tests check each answer they write with `contracttest.Answer(t, document, method, path, status, body)`, and a TypeScript stand-in of a server checks each answer it serves with `answer(document, method, path, status, body)` of `@legion/test-fixtures/contracts`.
Both check the answer against the writer's emitted OpenAPI document as the document states it, and neither opens a schema: a closed schema refuses a member it does not declare, naming it, and an open one takes it.
Both refuse a missing required member and a member of another type, naming the member, and take a value of an open set (`x-extensible-enum`) that its list does not name.
A concrete path is on the template that declares the method, a literal segment before a parameter at the first segment where two templates differ; both read the table `packages/test-fixtures/testdata/cases/answer-route.json` of that rule.
The answer is the one the operation declares at the status, else at the status's range (`2XX`), else at `default`, and an operation or a status the document does not declare fails, naming the method, the path and the status.
A response with no content takes no body, empty bytes in Go and `null` in TypeScript.
A response with content takes a body that holds to one of its media types: a JSON type is read as JSON, a `text/*` type as text, and any other type as its bytes, each held to the schema the type declares; so a `text/plain` answer is checked as text, and is no answer with no content.
The TypeScript `answer` returns the media type the body holds to, the first of the response's types in sorted order that takes it, and `undefined` for a response with no content; `isJson` of the same module says whether a type is JSON.
The schemas are JSON Schema 2020-12, with the formats they name asserted, but `int32`, `int64`, `float`, `double` and `base64`, which take any value, as the readers' checks take them.
The `TestAnswer*` rows of `packages/envoy/contracttest` and the `answer` rows of `packages/test-fixtures/src/contracts.test.ts` hold these on the fixture contract.

The v1 fake Dispatch, `fakeDispatchFetch` and `startFakeDispatch` in `packages/envoy-client/test/fake-dispatch.ts`, is such a stand-in.
It answers a route of its table with the status the route's operation declares, 200 where it declares one and else its lowest 2xx, and fails the call, naming the route and the member, where `answer` refuses the route's canned answer at that status.
It serves the answer as the media type `answer` held it to: a JSON type's as JSON, and any other type's as the text's own bytes, with that type as its `content-type`, as the `text/event-stream` of `GET /api/v1/going/requests/{id}/stream`.
A pathname no route names is Dispatch's own no-route answer, `404 {code:"NOT_FOUND", error:<pathname>}`.
A test that must serve a legacy or malformed answer on purpose, such as an older Dispatch's answer or a proxy's error page, gives the fake a `handler`, whose answer the fake serves as it is and holds to no document.
The rows of `packages/envoy-client/test/fake-dispatch.test.ts` hold these.

## Readers check what they read

A TypeScript reader checks an answer, a message, an event, a frame, a record or a file it reads against the schema the writer's document declares, and takes what a later writer may add.
An entry names the schemas its readers check in `checks`: `answers`, each such schema, and `requests`, each request schema.
Its step that runs `packages/contracts/scripts/gen-reader.ts` writes its reader module from its OpenAPI document into `packages/contracts/generated/<id>/`.
`types.ts` holds the document's types as gen-api.ts renders them.
`check.js` is one standalone Ajv module of the entry's checks alone, and `check.d.ts` holds its types.
`index.ts` exports the types, `is<Name>` for each answer check, `isRequest<Name>` for each request check, and `values`, the data of the entry's `values` output, typed by its schema.
The step refuses values its schema does not take, checked as the document states it.

The checks are compiled with Ajv 2020 in strict mode, with `discriminator` and ajv-formats (`packages/contracts/scripts/contracts-ajv.ts#readerAjv`).
The formats `int32`, `int64`, `float`, `double` and `base64` take any value.
The document's own keys (`openapi`, `info`, `paths`, `components`, `servers`, `tags`, `security`, `webhooks`, `jsonSchemaDialect`, `externalDocs`), `example`, `xml` and each `x-` key the document holds are vocabulary, so `x-extensible-enum` checks only its schema's `type: string`.
The document is added twice, each a resource of its own, and each check is compiled by its pointer, `urn:contracts:<id>#/components/schemas/<Name>`.
An answer check reads the document opened, with every `additionalProperties: false` removed at every depth, from `urn:contracts:<id>:answers`; a request check reads the document as emitted.
So an answer check takes a member it does not know and a value of an open set its list does not name, and refuses a required member missing or of another type.
A component a request and an answer share stays strict in the request.
In an answer, message, event, frame, record or file, an open set is `type: string` with `x-extensible-enum`; in a request it is `enum`.

`bun run contracts:check` reports three parts of the schemas an entry's readers read, as the writer emits them (`scripts/contracts/report.ts`).
Those are each answer schema of the entry's OpenAPI documents, and the root and each `$defs` schema of its JSON Schema documents.
An entry's documents are its steps' JSON outputs, other than a `values` output, and the JSON files its source paths name one by one, each an OpenAPI document or a JSON Schema.
The part `closed-objects` finds a schema with `additionalProperties: false`, `closed-sets` a schema with an `enum`, and `unbounded-integers` a schema with an `int64` member whose `maximum` is not at or below 9007199254740991.
Each part is on, and the check fails on each schema a part finds, naming the part and the schema.
An entry turns a part off in `report_off`, with its own reason, which names the child or the rule that ends it; its other parts stay on, and `bun run contracts:check` prints each part that is off with its reason.
The rows of `scripts/contracts/report.test.ts` and `packages/contracts/scripts/contracts-ajv.test.ts` hold these.

## A Go reader in another module

A Go reader whose module requires the owner's module imports the owner's package, and reads no generated copy of its types; review holds that.
A Go reader whose module cannot import the owner's package reads Go types that a step of the owner's entry writes with oapi-codegen from the owner's OpenAPI document.
So each Go type such a reader reads is a component schema of that document.
The step runs `go tool oapi-codegen` in `tools/`, with `GOWORK=off`, and a configuration of `generate: models` and `output-options: skip-prune: true`.
It writes one file per source into the reader's module, with Go's one-line header, and git tracks it (below, "The commit rule").
oapi-codegen cannot list what it writes, so the step's `list` prints the one file its `-o` names.

The fixture contract's gotypes step is that step, and `packages/contracts/scripts/testdata/gotypes` is a reader's module of its own, in no `go.work`.
Its `TestGeneratedAnswerDecodesUnknownFieldsAndOpenSet` decodes the fixture's answers into the committed `fixture/types_generated.go`, an unknown member and an unknown open-set value included; run it with `GOWORK=off go -C packages/contracts/scripts/testdata/gotypes test ./...`.
CI's `contracts / check` job runs all of that module's tests with `GOWORK=off` and `-count=1` after its pristine generated-file check and output-writing step, and uploads their Go test events.
No command runs a fixture entry, so the rows `generated Go types follow the fixture register` of `packages/contracts/scripts/contracts-gotypes.test.ts` run the entry's steps through the fixture register with the code of `bun run contracts`, into a directory of their own, and hold what they write with the checks of `bun run contracts:check`.
They fail, naming the file, where the committed file differs from the step's output or lacks its header.

## The commands

- `bun run contracts` first checks `packages/contracts/generated/stamp.json`.
  When it proves every output fresh, the command runs no step, writes nothing and prints its usual success line.
  Otherwise it runs every step of the register in dependency order and writes every output into the tree, then the stamp of the inputs it read, the outputs it wrote and the directory listings it read.
  The stamp also holds what the freshness check reads of each register entry: its file, and each step's output paths, `ts_closure` and input path patterns.
  The stamp records the generators' and command's TypeScript import closures, their package and compiler configurations, inherited configurations and the filename probes that select modules and configurations.
  It also records the emitter's complete repository Go compile and embed inputs, module and workspace metadata, and complete Go-package and embed-directory listings.
  An old or incomplete stamp cannot take the fast path.
  Reusing a generator run also reads every recorded file's bytes against its digest, since a restore or a copy can keep a file's size and times while its bytes change, and requires the same effective Go settings and actual Bun, Go, gofmt and compiler executable bytes.
  Only the write command makes those reads; the preload and Vite plugin validate the artifacts by their recorded keys and listings, without running or requiring Go.
  It needs `go` and `bun`, and names a missing one before any step runs.
  It reads its inputs before the steps run, and writes no stamp when an input or a directory listing it records changed while they ran, naming it, since the outputs may come from the earlier bytes (`scripts/contracts/run.ts#writeContracts`).
  It hashes the register before it parses it, and writes no stamp when a register file or the register's listing changed after that, naming it, since the stamp's entries of the register come from that parse.
  An output that already holds its render is left alone, and a changed one is written whole and renamed into place, its temporary file outside every directory the stamp lists: a run beside another over the same inputs changes no output and no listing.
  Two runs at once over inputs that change while they run are not made safe beyond that: the run that sees the change writes no stamp.

- Each package script that builds, type-checks or tests with an output (`bun test`, `bun build`, `vite build`, `tsc`) runs `bun run contracts` first, and no install script generates anything.
  Bazel's `//packages/contracts:generated` action runs the command once in a copy of `//:contracts_generation_inputs`, including the effective root Go workspace and the emitter's source-only Go/embed closure.
  `CONTRACTS_DISPATCH_BIN` is the internal Bazel-supplied path to a Dispatch binary built from the same checkout.
  The action supplies the target-configuration `//packages/envoy/cmd/dispatch:dispatch` binary.
  The write reuses it only when earlier steps leave every output in its Go package or embed directories byte-for-byte unchanged.
  A changed or newly created Go or embedded output there falls back to the registered `go run`; checks always compile through the scratch overlay and never substitute the binary.
  An unset value or a path that is not a file uses the registered command.
  An attempted non-executable binary fails rather than publishing a new stamp.
  These binary checks and errors apply only when generation runs; an already-fresh stamp returns before the binary is inspected.
  The binary is not part of the stamp's generator identity, so consumers need no `CONTRACTS_DISPATCH_BIN` to reuse the stamp.
  Copied Bun consumers that declare those inputs, or the fixture inputs, receive the generated tree and stamp before their scripts run.
  Their own `bun run contracts` then takes the fast path.
  The shared listing inputs include the watched Go directories' complete source populations and their child-directory entries, so a consumer's additional tests and BUILD files do not change those listings.
  No Go listing is filtered or accepted after it changes.
  Copied files retain the stamp's original `written_at_ns`; a changed file key still requires hashing its bytes, as in the preload and Vite plugin.
  Package scripts still run the command; direct Bun targets retain its ordered `before` hook.
  The full `contracts / check` target checks the pristine checkout before generation, then runs every root command test; a later invocation runs the independent Go decoder ([Contracts in the Bazel graph](#contracts-in-the-bazel-graph)).
  An image builds the outputs in the stage that runs the package script, which therefore holds Go and the register (`packages/envoy/docker/Dockerfile`'s web stage, `packages/daemon/docker/worker.Dockerfile`'s plugin stage).

- `bun run contracts:check` runs the same steps into a scratch directory, compiling Go through `go -overlay` so a compile reads the regenerated files rather than the committed copies, and fails naming each committed output that differs (`scripts/contracts/run.ts#checkContracts`).
  CI's `contracts / check` job runs it on the checkout as it came.

- A `bun test` whose `bunfig.toml` names `packages/contracts/scripts/stamp-preload.ts` (the root's, and each package's whose tests read an output), and the dashboard's `vite build`, fail at once when an output is missing or the stamp no longer matches an input or an output, naming `bun run contracts` and each path that differs (`packages/contracts/scripts/contracts-stamp.ts#assertContractsFresh`).
  While the register's files, its listing, and the register reader with the pins of its parsers hold what the stamp records, the check takes the register's entries from the stamp and parses no register file; otherwise it parses the register and names what it names from that.

## Contracts in the Bazel graph

`//:contracts_generation_inputs` declares the root command, register, generators, preloads, pins, effective root Go workspace and source-only emitter closure.
`//packages/contracts:generated` runs that command once as a Bazel action and publishes every registered output with its stamp as one tree artifact.
The action uses `bazel/bun/runner.sh` with a declared source manifest, an isolated copy and the normal pinned Bun install.
It passes the target-configuration `//packages/envoy/cmd/dispatch:dispatch` binary to the write command, sharing its Bazel compile cache with the service build and Go tests.
The binary's reuse and failure rules are in [The commands](#the-commands).
The action has `no-sandbox` and `requires-network`, since source discovery and generators still need host Go and module inputs, and fallback compilation uses the host build cache.
The CI action environment forwards only the host PATH and the same named Go paths and proxy as the copied tests.
Those environment values participate in the action key.
CI installs the pinned host Go version; the action assumes that installation does not change in place during a run.
The action does not hash undeclared host binaries.
The write command separately checks the actual generator executables before reusing a stamp, so an unexpected replacement regenerates instead of serving stale outputs, but can lose the shared action's reuse.
The toolchain identity leaves `-modcacherw` out of `GOFLAGS`: the flag only keeps the module cache writable, and the Go tool of `bazel/tools/with-tools.sh` sets it, so a target that runs that Go reuses a stamp written with the same SDK.
Copied Bun consumers that declare the generation or fixture inputs receive this tree through `bazel/bun/defs.bzl`.
The runner places it in each copy before its package script or ordered `GENERATE_CONTRACTS` hook runs.
That invocation checks the stamp and runs no generator when the inputs and outputs still match.
A `bun_build` action that names `contracts = "//packages/contracts:generated"` receives the same tree in its copy, with `//:contracts_generation_inputs` among its sources.
The action has no Go, so its script must not run the root command: `//packages/dispatch:web_dist` runs `build:web:generated` and `:typecheck_declarations` runs `typecheck:declarations:generated`, the parts of `build:web` and `typecheck:declarations` after `bun run contracts`, and Vite's stamp check still refuses missing or stale outputs.
The stamp keeps its original `written_at_ns` when copied; files whose metadata changed are hashed again.
`//:contracts_generation_listing_inputs` shares the complete source populations of the watched Go directories, including child-package entries, so extra test and BUILD files in a consumer do not invalidate an otherwise identical listing.
The stamp still refuses any changed listing; the compile closure remains an independent source-only declaration, not a compilation or a generated output.
Installed dependencies and `bun install` generate nothing.

The package's own targets stay separate from the full root check, `//scripts:bun_test_contracts_command`.
The root check runs in the real checkout, with its complete Git index, tracked and unignored source population, landing-base ref and immutable comparison objects.
It receives no generated-tree dependency and no runner overlay.
Its ordered preparation runs `bun run contracts:check` before writing anything, then `bun run contracts`.
Its final command runs every root command test with `--parallel=4` and JUnit reporting.
The target keeps its 15-minute bound.
The independent fixture Go decoder runs through `//packages/contracts:contracts_gotypes`, a step of its own from the checkout with `GOWORK=off` and `-count=1`.
No order joins the two targets.
CI selects both from the Bazel graph, as it selects every test.
Each test leg fetches main's history and points `origin/main` at the change's base (`.github/scripts/ci-leg.sh`), so the comparison commits that `scripts/contracts/comparison-sources.ts` reads from the metadata are commits of main the leg already holds.

## The generated layout

Every generated file that is not committed is under `packages/contracts/generated/<id>/`, the register entry's id: `types.ts`, the TypeScript types, and `index.ts`, which re-exports them, beside any document a step writes there.
An entry's reader module (above) adds `check.js` and `check.d.ts`, and its `index.ts` also exports the guards and the values.
A module outside `packages/contracts` imports one as `@legion/contracts/generated/<id>`, the package's one `./generated/*` export, and imports its types alone, or from a reader module also its guards and its values.
The export's `default` condition, which Node loads, names `dist/generated/<id>/index.js`, which the package's `build` and `build:dispatch` write beside `dist/src/`, a module for each module of `src/` they build (`packages/contracts/src/build-entries.test.ts`).

## The commit rule

A generated Go file is committed only where `go build` or `go test` reads it, one file per source, with Go's one-line `// Code generated ... DO NOT EDIT.` header.
Every other generated file is a build output that git ignores, except the tracked files a register entry marks `tracked` with its reason and the child that ends it.
Never edit a generated file: change its source and run its generator.
That is `bun run contracts` for each file it writes; `packages/contracts/src/dashboard-pages.json`, which the register holds as a source, is written by `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch`.
For conflicts in generated documents, merge their sources first.
Then run their generator.
`bun run contracts:check` fails on an output its entry marks `tracked` that git does not track or that names no reason or child, a generated file other than Go that git tracks with no such mark or that lies outside `packages/contracts/generated/`, any file under `packages/contracts/generated/` that git tracks and no entry names, a file at an entry's `baseline_path` that git tracks and that no entry names as an output or covers by a source path, and a committed Go file, marked `tracked` or not, without that one-line header before its `package` clause (`scripts/contracts/drift.ts#drift`).
It also fails on a Go output of more than one source whose entry names no `multiple_sources` child that ends that (`scripts/contracts/register-check.ts#checkRegister`).

## The wire-package import rule

A package a client imports to read the wire imports the standard library and named leaf packages only: no `net/http` and no server package.
`packages/envoy/listenerwire/deps_test.go` holds it for the listener's wire package, whose one leaf package is `packages/envoy/httpoutage`.
A wire package holds protocol declarations only, among them pure helpers that construct, parse or validate those declarations, and no transport or server implementation.
The program that writes a contract declares it in such a package, one a client in another module can import, which imports no server code.
Held by review, beside that test.

## The export-map rule

A module outside `packages/contracts` imports a generated module through an export of `packages/contracts/package.json`, never by a path into the package, and imports its types alone, or from a reader module also its guards and its values.
Held by the export-map instruction in `packages/daemon/internal/prompts/roles/core/reviewer.md`.

## The conditional-read rule

A read a client repeats carries an `ETag`, and an `If-None-Match` that still matches is answered `304 Not Modified`.
Held by the conditional-read instruction in `packages/daemon/internal/prompts/roles/core/reviewer.md`.

## One shape per operation

Each operation of a first-party HTTP API answers one shape per status, the shape its document declares.
Held by the one-shape-per-operation instruction in `packages/daemon/internal/prompts/roles/core/reviewer.md`.

## Integer bounds and null lists

A writer sends an empty list as `[]`, never `null`, and its schema says so: the list's `type` is `array` alone.
A list that a released writer can send as `null` keeps `null` in its schema and in its generated types, and its readers handle `null`.
The Dispatch server's emitter reflects a Go slice field without `omitempty` as `type: [array, null]`, and `nullable:"false"` on the field makes its `type` `array` alone.
A 64-bit integer reaches TypeScript as a number only with a declared bound below 2^53: a `maximum` at or below 9007199254740991.
`bun run contracts:check` fails on each schema with an `int64` member and no such bound (`unbounded-integers`, above), unless its entry turns that part off in `report_off` with a reason that names the child or the rule that ends it.
Review holds the lists of each writer's document.
The table `packages/test-fixtures/testdata/cases/integer-bounds-and-null-lists.json` holds both rules on the fixture contract's `Thing`, whose `list` is never `null`, whose `nullable_list` may be, and whose `count` has a `maximum` of 9007199254740991.
`TestIntegerBoundsAndNullListsAsSharedCases` in `packages/envoy/contracttest` checks each row's answer with `contracttest.Answer` and reads it back through the writer's `fixturedoc.Thing`.
The `integer bounds and null lists` rows of `packages/contracts/scripts/contracts-ajv.test.ts` check the same answers with the reader module's `isThing`, and run `reportOf` on the fixture's document with `count`'s `maximum` as emitted, removed or one above 9007199254740991.

## The change census

A pull request that adds a refusal, makes a field required, removes or renames a field, or changes a signature at a process or package boundary carries the `## Contract change census` of `.github/pull_request_template.md`: each register entry it changes, the search commands run at its head with the hits of each, each hit's disposition, and the rollout.
A change to a shared contract names the contract's owner and every consumer, and updates each consumer's spec and checks in the same change.
Held by review, which re-runs those commands at the head and reads a disposition for every hit (`packages/daemon/internal/prompts/roles/core/reviewer.md`).

## Agreeing a change with each reader's owner

Change a contract so that the readers already deployed can still read it: no rollout updates both sides at once.
A change that a deployed reader cannot read is agreed with that reader's owner first, and lands in the release after the one that stops reading the old shape.
Removing a route or a shape is such a change: it lands only in the release after every caller in each shipped program has stopped using it, so no caller still serving calls what is gone.
Held by the reader-owner agreement instruction in `packages/daemon/internal/prompts/roles/core/reviewer.md`.

## The refusal shape

Each API declares its refusal bodies in its emitted document: each operation names the body it answers at each refusal status.
Dispatch's two documents do, which `TestARefusalStatusAlsoAnswersThePlainErrorBody` and `TestTheV2DocumentListsEveryCodeItCanAnswer` in `packages/envoy/internal/dispatch/api/openapi_test.go` hold.
A new server refuses with one shape, Dispatch's `ErrorBody`: `{"code": "<CODE>", "error": "<sentence>"}`, a code a program branches on and the sentence a person reads.
It is `errorBody` in `packages/envoy/internal/dispatch/api/server.go`, which the emitter declares as `components.schemas.ErrorBody` of the `/api/v2` document.
Held by review for a new server.
