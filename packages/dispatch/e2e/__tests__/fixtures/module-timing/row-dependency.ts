import { setTimeout } from "node:timers/promises";

if (process.env.MODULE_TIMING_SLEEPS === "1") await setTimeout(250);
export const rowDependency = true;
