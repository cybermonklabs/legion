/** Job: the reporter the module-timing fixture project loads under MODULE_TIMING_LIFECYCLE: its
 *  `onEnd` imports `reporter-dependency.ts` inside a witness, so the tests can hold the reporter's
 *  load and call the collector records. */
import { witness } from "./witness";

export default class TimingReporter {
  async onEnd() {
    // Static imports would move this load out of the reporter's end callback.
    await witness("reporter-end", () => import("./reporter-dependency"));
  }
}
