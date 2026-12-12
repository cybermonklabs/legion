import { witness } from "./witness";

export default class TimingReporter {
  async onEnd() {
    // Static imports would move this load out of the reporter's end callback.
    await witness("reporter-end", () => import("./reporter-dependency"));
  }
}
