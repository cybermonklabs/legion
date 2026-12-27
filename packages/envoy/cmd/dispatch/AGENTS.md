# Dispatch server (Go)

`cmd/dispatch` builds `envoy-dispatch`, the Dispatch server; the web app has its own guide, `packages/dispatch/AGENTS.md`.
`packages/envoy/ARCHITECTURE.md`, "The Dispatch server", holds what the server holds, where its settings and routes live, and where its state lives.
The [server guides](../../../../docs/site/src/content/docs/dispatch/server/) hold the operator details.
The site's sidebar lists each page of that directory, so a new guide adds only its own page, and no heading or link in `README.md`.
The migration rules are in [`internal/pgmigrate`](../../internal/pgmigrate), the [store's README](../../internal/dispatch/store/README.md) and "Invariants" of [`packages/envoy/ARCHITECTURE.md`](../../ARCHITECTURE.md), and every error code the API's error writers render is declared in [`apicode/codes.go`](../../internal/dispatch/api/apicode/codes.go).
The [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) lists the settings.
The [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) and [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) list the routes.

## Rules

- A route is a file of its own (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server").
  A branch made before routes moved into files adopts the layout with `go run ./cmd/dispatch-route-adopt -C <that worktree>`, run from `packages/envoy` of a checkout that holds the command, on a clean tree:
  it merges origin's `main` branch unless given a revision, and refuses a tree that is mid-merge, naming the commands that return it (`git merge --abort`;
  under jj `jj abandon @`, then `jj edit` of the merge's first parent, or `jj new` on it where it holds work), and refuses a tree that has changes, saying to commit them or stash them with `git stash -u` under git, or to describe them and run `jj new` under jj.
  Each command it names carries the tree it adopts (`git -C <tree>`, `jj -R <tree>`).

- Two builds serve one database while a release rolls ([Running more than one process](../../../../docs/site/src/content/docs/dispatch/server/processes.md), "Two builds at once").
  Remove a route only in the release after the one that stops calling it, and expand a migration in one release and contract it in the next (the store's README, "Rolling releases").

- A deployment can run an older build than `main`, so a pull request whose behaviour needs a deployed server says so in its body.
