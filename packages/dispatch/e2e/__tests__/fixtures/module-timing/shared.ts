/** Job: awaited module work that both default specs of the module-timing fixture project import,
 *  witnessed as `shared-await`, so the tests can hold that the collector bills its load once, to
 *  the spec that loads it first. */
import { setImmediate } from "node:timers/promises";
import { witness } from "./witness";

export const shared = await witness("shared-await", () => setImmediate(42));
