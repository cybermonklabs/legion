import { setTimeout } from "node:timers/promises";
import { witness } from "./witness";

export const shared = await witness("shared-await", async () => {
  await setTimeout(250);
  return 42;
});
