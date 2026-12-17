// The Playwright config of the fixture harness that :import_closure_fixture_test walks
// (packages/dispatch/BUILD.bazel): its global setup and its stub stack's static server are roots
// of every closure, as e2e/playwright.config.ts's are.
export default {
  globalSetup: "./setup.ts",
  webServer: { command: "bun e2e/stub/static-server.ts" },
};
