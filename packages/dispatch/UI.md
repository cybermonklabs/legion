# Changing a Dispatch page

How to change a page of the web app and see it at phone and desktop size in a few seconds, with no
Go server, database or build. `README.md` has each command's full behaviour.

## The loop

1. From this package, run `bun run ui`. It prints the page to open and the fake's
   `/__fake/report` address. Use `--scenario <name>` for another world and `--port <n>` for
   another page port.
2. Edit `web/src`. The open page redraws in about a second. An edit to a file the fake loads, such
   as a scenario or an endpoint under `e2e/fake/`, restarts the fake.
3. Open the page at 1440 px and at 390 px, and do what a person does: press, type, go Back.
4. Read `/__fake/report` after each look. All three lists must be empty:
   - `unanswered`: a request the fake does not model got 501. Add the read to the fake (below)
     before you trust what the page shows; a 501 draws an error state, not your change.
   - `offContract`: an answer that the API contract does not hold, or that lacks a header the page
     needs. Fix the fake's answer, not the page.
   - `hidden`: an endpoint that never answers because one listed before it takes its requests.

## Adding to the fake

- The fake is shared: `bun run ui` and the stubbed browser rows (`e2e/stub/README.md`) answer from
  the same endpoints, worlds and live frames in `e2e/fake/`.
- Each read has one implementation, in the group file of its area under `e2e/fake/endpoints/`.
  Every scenario that needs the read lists that group. Do not add a scenario-only copy of a read
  that a group answers: it hides the shared one for every request it takes. For a deliberately
  different answer, list `...replacing(group, own)` (`e2e/fake/hidden.ts`).
- Answer from the world (`e2e/fake/world.ts`), so a write the page makes shows in every later read.
  Refuse what the server refuses, with its status and code, and leave every other form of the
  request unanswered so the report names it.
- A new world goes in `e2e/fake/scenarios/<name>.ts` and in the list in
  `e2e/fake/scenarios/index.ts`.
- Check with `bun test e2e/fake/` and `bun run typecheck`.

## Checking against the real service

The fake shows what the page does with the answers you model. Before you call a change done,
repeat the same steps against a real Dispatch with synthetic data:

- `bun run dispatch:local` starts a seeded local Dispatch and prints its address (`README.md`,
  "Local instance"). Give it a disposable database in `DATABASE_URL`, since it empties the database.
- `DISPATCH_API=<that address> bun run dev` draws the same working tree against it.
- Where this machine cannot build the Go server, build the test server elsewhere from the same
  commit (`go build -tags testhooks -o <file> ./cmd/dispatch` in `packages/envoy`) and name it in
  `DISPATCH_E2E_SERVER_BIN` (`e2e/README.md`).

Compare what a person sees at each step and width, and the status and shape of each answer. A
difference means the fake or the page is wrong; fix it before the pull request.
