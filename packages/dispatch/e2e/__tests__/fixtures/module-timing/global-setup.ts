/** Job: the module-timing fixture project's global setup under MODULE_TIMING_LIFECYCLE or
 *  MODULE_TIMING_AMBIGUOUS, and its global teardown as well under the latter: it imports
 *  `setup-dependency.ts` inside its `global-setup` witness and returns a cleanup that imports
 *  `cleanup-dependency.ts` inside its own, so the tests can hold the hook spans the collector
 *  records. */
import { witness } from "./witness";

export default async function setup() {
  // Static imports cannot witness a module first loading during the hook's execution.
  await witness("global-setup", () => import("./setup-dependency"));
  return async () => {
    await witness("global-cleanup", () => import("./cleanup-dependency"));
  };
}
