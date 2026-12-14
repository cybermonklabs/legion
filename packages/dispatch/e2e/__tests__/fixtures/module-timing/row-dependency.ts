/** Job: the module `second.fixture.ts` imports inside its row, with witnessed awaited work of its
 *  own, so the tests can hold that the collector counts its load as row work and not as
 *  collection. */
import { setImmediate } from "node:timers/promises";
import { witness } from "./witness";

await witness("row-dependency-await", () => setImmediate());
export const rowDependency = true;
