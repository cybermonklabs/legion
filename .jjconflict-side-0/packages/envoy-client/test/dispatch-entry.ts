import { join, resolve } from "node:path";

export const DISPATCH_SOURCE_ENTRY = resolve(import.meta.dir, "../bin/dispatch.ts");

export function dispatchEntry(): string {
  const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_DISPATCH_CLI_BUNDLE: bundle } = process.env;
  if (TEST_SRCDIR && bundle) return join(TEST_SRCDIR, bundle, "dispatch.js");
  if (TEST_SRCDIR || bundle) {
    throw new Error(
      "the dispatch entry under Bazel is the declared dispatch_cli_bundle: it needs TEST_SRCDIR and BUN_RUNNER_RUNFILE_ONLY_DISPATCH_CLI_BUNDLE together"
    );
  }
  return DISPATCH_SOURCE_ENTRY;
}
