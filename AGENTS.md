# Legion

Legion runs Oh My Pi coding agents on issues tracked in Dispatch and brings each one back as a pull request.
The Go daemon (`packages/daemon`) admits issues and runs an architect for each issue tree and the phase workers (planner, implementer, tester, reviewer, merger), in tmux panes or in one Agent Sandbox pod per issue.
Issues live in Dispatch, never in GitHub issues; Dispatch's server and Envoy, the event bus over NATS JetStream, are in `packages/envoy`.
`README.md` has the commands that build and test the repository.

## Architecture

`ARCHITECTURE.md` holds the design principles of the repository, its parts and how they connect, and links the `ARCHITECTURE.md` of each package.
Read it, and the `ARCHITECTURE.md` of each package a change touches, before you design the change.

An `ARCHITECTURE.md` records what the code cannot show: what a part is for, its boundaries and what crosses them, its invariants and the decisions behind them, and how it is built and run.
It lists no files and restates no code: it names a path only where a reader starts or where an invariant lives.
Change it in the same pull request when one of those changes, never for a new file or function.

## Layout

Each directory below that is marked "guide" has an `AGENTS.md` of its own.
Each package under `packages/` and `plugins/` has an `ARCHITECTURE.md`, which the root `ARCHITECTURE.md` lists.

- `packages/daemon/`: the daemon, the `legion` CLI, the role prompts it embeds (`internal/prompts/roles/`) and the worker image (`docker/`).

- `packages/envoy/` (guide): the Envoy listener, Dispatch's server and the secrets broker, in Go;
  `cmd/dispatch/` has a guide, and so does `infra/`, the Pulumi components.

- `packages/dispatch/` (guide): Dispatch's web app.

- `packages/proof-editor/` (guide): Dispatch's document editor.

- `packages/contracts/` (guide): the shared event contracts and Dispatch specs, and the Go generated from them.

- `packages/pi-envoy/` (guide): the Oh My Pi plugin every session loads, with the Envoy tools and the `dispatch` command.

- `plugins/pi-dispatch/`: the Oh My Pi plugin for Dispatch, with the `dispatch` command and the Dispatch skills; it is not on npm, no installer installs it, and no pod loads the copy the worker image carries.

- `packages/pi-legion/` (guide): the Oh My Pi plugin a Legion pane loads beside pi-envoy, with the Legion tool and the agents Legion's workers run.

- `packages/pi-shared/` (guide): the private package pi-envoy and pi-legion bundle.

- `packages/claude-envoy/` (guide): the Claude Code plugin, and the Codex CLI plugin `@sjawhar/codex-envoy` built from the same source.

- `dispatch/` (guide): the Go packages of Dispatch that stand outside `packages/envoy/`;
  `packages/envoy/AGENTS.md` applies to them too.

- `skills/` (guide): the skills Legion's agents load.

- `scripts/e2e/`: the end-to-end tests.

- `tools/moves/`: `legion-carry`, which carries an open pull request across a structural move, and the move maps under `registry/`;
  `tools/moves/README.md` says how to make a move and how to carry a branch.

- `.github/workflows/ci.yaml`: CI, which runs on a pull request the tests that `.github/scripts/ci-required.py` selects; `CONTRIBUTING.md` says which those are.

- Use the daemon Go build Job to run named Go tests and the guard scripts of `scripts/e2e` on the build cluster.

- To try a change to Dispatch, the listener or the broker on running servers or in a browser, run `packages/envoy/scripts/dev-stack-pod.sh up <name>`: it starts [a stack of your own checkout](docs/testing/a-dispatch-of-your-own-branch.md), with no approval and no slot to wait for.

## Pull requests and merging

- `CONTRIBUTING.md` holds the pull request process: the title, changelog fragments, the daemon API's version, Bun and the CI images and tools, `bun.lock` after a merge, and where deploys come from.

## Conventions

- This repository is public: no credential (a token, key or password), no customer's name and no private code goes in a file, a path, a commit or a pull request.
  Names of companies, repositories, hosts, buckets and cloud projects are not private.

- For portability, require Theorem deployment resource identifiers as configuration wherever executable code or a deployment manifest needs them.
  Put examples or placeholders in the local test rig.
  For example, have Legion require the broker writer's service account in `DISPATCH_BROKER_SERVICE_ACCOUNT`, the operator supply its own account, and the local rig supply an example account.
  Comments and documentation may refer to deployment resources within the privacy rule above.

- Do not add comments except the ones `tools/uncomment` keeps.
  It reads Go, TypeScript, JavaScript, Starlark and shell files.
  In TypeScript and JavaScript, it keeps a JSDoc comment that has an `@internal`, `@deprecated`, `@overload` or `@import` tag, and it removes a JSDoc comment of prose alone, on an exported name too.
  In JavaScript, it also keeps a JSDoc comment with a tag that TypeScript parses as a kind of its own, such as `@type`, `@param`, `@returns` or `@throws`, but not `@author` or `@see`, and it removes one whose tags are all of other kinds, such as `@example` or `@todo`.
  In Go, it keeps the doc comment of the package and of each exported function, method, type, constant and variable, and it removes the doc comment of a struct field or an interface method, outside the few paths that `tools/uncomment/policy.go` names.
  In each file it reads, it keeps a license header, a tool directive such as `@ts-expect-error`, `biome-ignore` or `//go:build`, a generated-file header, and markers such as `// Not parallel: <reason>` in Go, `// SLOW(>=2s): <why>` in TypeScript and the `@stack` header of an `.e2e.ts` file; `tools/uncomment` holds the whole list.
  It also keeps an architecture label: a whole comment line in the file's own comment syntax that starts with `arch:`, then `sends` or `receives`, then `id=`.
  A label describes a whole connection between two parts, and stands directly above one statement that truly sends or receives part of that connection.
  Its `via` names the protocol, and its `when` names the main switch that turns the connection on, not every condition.
  In a file it does not read, such as YAML, SQL or Python, add only a comment that a guide or a test asks for, a documentation comment on an exported name, or a tool directive.
  A document says what is true now, with no history and no Dispatch issue.
  A changelog fragment says what changed.
  A commit message says what changed and why.

- A skill, a role prompt, an `AGENTS.md` and an `ARCHITECTURE.md` name no person: write "a person", "the operator" or "the human".
  A login or a path that holds a name is fine.

- Point to another guide by plain path (`packages/x/AGENTS.md`), never as `@packages/x/AGENTS.md`:
  Oh My Pi and Claude Code paste an `@path` into every session started here.

- Guides and `ARCHITECTURE.md` files keep semantic line breaks: one sentence per line, and a blank line between list items; `scripts/semantic-line-breaks.ts` checks a file and fixes it.
  Add an item next to the one it belongs with, so two pull requests that edit one guide do not conflict.

- A pull request that adds, moves, deletes or edits a Go file runs `bazel run //:gazelle` from the repository root and commits the `BUILD.bazel` files it writes: `//:gazelle_test` refuses any `BUILD.bazel` that is not the one Gazelle writes.

- Version control is jj (Jujutsu).

## Documentation

- `skills/dispatch-writing-specs/references/anti-patterns.md`: the rules a spec, a requirement and a check follow, and the patterns to keep out of them.

- `docs/site/src/content/docs/legion/concepts.md`: admission, the design gate, the merge and the close.

- `STRATEGY.md`: what Legion and Dispatch are for.
