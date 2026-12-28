import { join, resolve } from "node:path";

const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_DISPATCH_CLI_BUNDLE: bundle } = process.env;
if ((TEST_SRCDIR || bundle) && (!TEST_SRCDIR || !bundle)) {
  throw new Error("Dispatch rank tests require TEST_SRCDIR and their CLI bundle together");
}
export const dispatchRankEntry =
  TEST_SRCDIR && bundle
    ? join(TEST_SRCDIR, bundle, "dispatch.js")
    : resolve(import.meta.dir, "../bin/dispatch.ts");
