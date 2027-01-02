// The first preload of `test:web` and `test:harness`: renders the contribution index before any test
// module loads it. Bun finishes a preload's top-level await before it loads the next preload, and
// each parallel worker runs it; render.ts writes a module only when its text changes, through a
// rename, so the workers leave one whole file.
//
// Under `bazel test` (TEST_SRCDIR set) it renders nothing: a test's copy holds only its own inputs,
// and the generated modules come from the build's own action (:contributions_generated in
// packages/dispatch/BUILD.bazel). render.ts is loaded only here, so such a copy needs this file alone.

export {};

if (process.env.TEST_SRCDIR === undefined) {
  const { renderContributions } = await import("./render");
  await renderContributions();
}
