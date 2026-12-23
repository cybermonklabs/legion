import { describe, test } from "bun:test";
import { nativeClusterEnabled } from "./cluster";

/**
 * Which native rows a run takes. LEGION_TEST_NATIVE_ROWS=service takes the rows on the catch-up
 * service (catchup-service.ts), `other` every other row, on the cluster's stand-ins or on no
 * cluster, and no value takes both, as `bun run test:native` does. The suite as one run nears a
 * medium Bazel test's timeout, so each Bazel target of these files sets one value.
 *
 * Each describe of a native file, and each row outside one, is gated on its kind here: a describe
 * on the service on `takesServiceRows`, one of the other rows on the cluster on
 * `takesStandInRows`, and the other rows on no cluster through `otherDescribe` and `otherTest`.
 */

const { LEGION_TEST_NATIVE_ROWS: ROWS = "" } = process.env;

// A value of neither kind would skip every row, and the run would pass with nothing proved.
if (ROWS !== "" && ROWS !== "service" && ROWS !== "other") {
  throw new Error(
    `LEGION_TEST_NATIVE_ROWS is ${JSON.stringify(ROWS)}: it takes service, other, or no value for both.`
  );
}

const takesOther = ROWS !== "service";

/**
 * Whether the run takes the rows on the catch-up service, which need the cluster. A file's
 * `hostGate` on `catchupRigMissing()` reads it too, so a run of the other rows needs no rig and
 * neither skips nor fails for want of one.
 */
export const takesServiceRows = ROWS !== "other" && nativeClusterEnabled;

/** Whether the run takes the other rows on the cluster, which run on its stand-ins. */
export const takesStandInRows = takesOther && nativeClusterEnabled;

/**
 * Bun's `describe` and `test` for the other rows on no cluster, or their skips. A file whose rows
 * are all of this kind imports them as `describe` and `test`.
 */
export const otherDescribe = takesOther ? describe : describe.skip;
export const otherTest = takesOther ? test : test.skip;
