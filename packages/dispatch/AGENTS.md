# Dispatch web app

The React app for Dispatch (`web/`) and its Playwright suite (`e2e/`).
The Go server's guide: `packages/envoy/cmd/dispatch/AGENTS.md`.
`README.md` has the commands, the local instance, and the accessibility and visual review.
`e2e/README.md` has the end-to-end suite, its projects and its Playwright configuration.
`e2e/acceptance/README.md` has the acceptance drivers.
`e2e/stub/README.md` has the stubbed layer.
Read [ARCHITECTURE.md](ARCHITECTURE.md) for the shared modules, layout and page design, editor boundary, and build and release.

## Reuse what exists

Before you write a component, hook, helper or server handler, look for one that does the same job:

- a button, menu, dialog, field, chip or icon: `packages/design/src/ui/index.ts`
- a part that several pages show: `web/src/components/`
- a hook or a plain function: `web/src/hooks/` and `web/src/lib/`
- a server query or handler: `packages/envoy/internal/dispatch/`
- anything else: `git grep` for the words on the screen, the route, or the data it reads

If one is close but lacks something, add that to it.
Do not write a second one.

To redesign a page, change that page's files.
Do not build the new page beside the old one.

When you replace something, delete the code, tests and instructions that only the old version used.
Keep each test of behavior that stays.

If you edit code that exists twice, leave one copy in the same pull request:

1. Keep the copy in the folders above, or else the one with more callers.
2. Change every caller to it.
3. Move over each test that only the other copy has.
4. Delete the other copy.

Do not delete a copy that a server of the previous release, a browser tab opened before the release, or stored data still uses.
Say in the pull request what still uses it, and leave the issue open until it is deleted.

## Code (paths under `web/src/`)

- Truncate inside a flex control with `components/TruncatedText.tsx`.

- Lint misses a namespace import (`import * as`) that shows an agent outside `features/refs/AgentName.tsx` (`ARCHITECTURE.md`), so review for it.

- Bumping a package that a file in the root `patches/` patches means redoing its patch: Bun skips a stale patch silently.

- In a unit test, silence `console.error` only with `quietConsoleError()` (`__tests__/act-warnings.ts` says why): a row's own spy or replacement turns the act rule off.
