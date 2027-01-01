# Architecture connections

`arch-connect` reads Legion's source at one commit and writes the connections between Legion's programs: which code sends, serves, reads or starts what, and where the other end of each crossing is.
A page that draws Legion's architecture reads its output.
No Legion program imports this package, and no image ships it.

## Parts

- `cmd/arch-connect`: the Go generator.
  It reads the Go modules of a checkout at one revision and writes `legion-connections/1` rows with the source position of each end.
  The rows cover NATS, HTTP, WebSocket, GitHub webhook and PostgreSQL crossings, and the processes a program starts.
  A row that the generator cannot close records why: a missing receiver, a value known only at run time, or a path through the code it does not follow.
  The same binary runs the subcommands of `join` and the `recorded` subcommand.

- `ts/`: the TypeScript generator, run with `bun run main.ts`.
  It reads the TypeScript packages of the same checkout with the TypeScript compiler and writes rows in the same form.
  It needs the checkout's installed `node_modules`, given with `--dependencies`, and `typescript` and `@types` linked in `ts/node_modules`.

- `join/`: the `join`, `facts`, `sample` and `judged-record` subcommands.
  `join` joins the Go and TypeScript rows into lines between programs, with the placement of each end.
  `facts` turns the joined lines and the review records into the facts file that the page reads.
  `sample` draws a seeded sample of lines for review, and `judged-record` turns a file of verdicts on facts lines into a judged record that `facts` reads.

- `cmd/nats-observed`: matches the NATS rows against the NATS events of a recorded run.
  A recorded run only confirms a row or shows a fault; it never makes a row.

## Invariants

The facts output holds no text from the list that `facts --banned` names, one Go regular expression per line.
`facts` refuses to run without the list, and an empty list fails the check, so a missing list cannot let a text through.
The list stays outside the repository with the data it protects.

The generator command that an output records names each local path by its base name, so the output does not say where one machine keeps its files.

## Build and tests

The package is a Go module with its own `go.mod`, outside the root `go.work`, because its dependencies (the Go analysis tools, a PostgreSQL parser, a Dockerfile parser and a shell parser) are not the shipped modules' dependencies.
Build and test it from this directory with `GOWORK=off`: `go vet ./...` and `go test ./...`.
The Go tests need a C compiler, for the PostgreSQL parser, and Git.
The TypeScript tests run with `bun test` in `ts/`, with `ts/node_modules` linking `typescript`, `@types` and a Bun-installed `parse5`.

Bazel holds the package's files through `all_files()` only.
Its `BUILD.bazel` excludes `cmd` and `join` from Gazelle, so no Bazel target builds or tests the module yet.
