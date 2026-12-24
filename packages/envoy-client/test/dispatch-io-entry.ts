import { join } from "node:path";

const { BUN_RUNNER_RUNFILE_ONLY_DISPATCH_IO: bundle, TEST_SRCDIR } = process.env;

export const dispatchIOEntry =
  TEST_SRCDIR && bundle
    ? join(TEST_SRCDIR, bundle, "dispatch.js")
    : join(import.meta.dir, "../bin/dispatch.ts");
