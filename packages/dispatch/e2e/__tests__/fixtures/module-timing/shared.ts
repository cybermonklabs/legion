import { setTimeout } from "node:timers/promises";
import { witness } from "./witness";

export const shared = await witness("shared-await", async () => {
  if (process.env.MODULE_TIMING_SLEEPS === "1") await setTimeout(250);
  return 42;
});
