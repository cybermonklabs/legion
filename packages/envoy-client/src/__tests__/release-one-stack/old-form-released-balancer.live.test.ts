import { afterAll, beforeAll, describe } from "bun:test";
import { reportsTheBalancer } from "./old-form-balancer";
import { createStackHarness, stackEnabled } from "./stack-harness";

const harness = createStackHarness("old-form-released-balancer");
describe.skipIf(!stackEnabled)("the old form beside the older build, on a local stack", () => {
  beforeAll(() => harness.start());
  afterAll(() => harness.stop(), 5_000);

  harness.row("reports what the plugin does", () => reportsTheBalancer(harness, "P5"), 150_000);
});
