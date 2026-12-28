import { afterAll, beforeAll, describe } from "bun:test";
import { reportsTheOldForm } from "./old-form";
import { createStackHarness, stackEnabled } from "./stack-harness";

const harness = createStackHarness("old-form-older");
describe.skipIf(!stackEnabled)("the old form beside the older build, on a local stack", () => {
  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  harness.row("reports what the plugin does", () => reportsTheOldForm(harness, "P1"), 140_000);
});
