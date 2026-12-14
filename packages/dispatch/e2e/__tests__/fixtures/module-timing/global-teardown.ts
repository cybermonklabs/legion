/** Job: the module-timing fixture project's global teardown under MODULE_TIMING_LIFECYCLE: it
 *  imports `teardown-dependency.ts` inside its `global-teardown` witness, so the tests can hold
 *  the teardown span the collector records. */
import { witness } from "./witness";

export default async function teardown() {
  // Static imports would move this load out of the teardown execution span.
  await witness("global-teardown", () => import("./teardown-dependency"));
}
