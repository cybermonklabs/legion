import { testRandomWalks, testSteps } from "../referenced-by-model-explore-fixture";
import { MOUNTED } from "../referenced-by-model-list-fixture";

testRandomWalks(MOUNTED, 108, 10, 12);

testSteps(MOUNTED, "Details, 65 rows, window 60, pages held", [
  "press",
  "fail page@60",
  "close",
  "evict",
  "open",
  "retry",
]);
