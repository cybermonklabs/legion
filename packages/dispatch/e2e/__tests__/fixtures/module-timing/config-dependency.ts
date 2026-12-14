/** Job: a static import of the module-timing fixture's `playwright.config.ts` that writes a
 *  witness as it loads, so the tests can hold that the collector places its load inside each
 *  config span. */
import { event } from "./witness";

event("config-static-dependency", process.hrtime.bigint().toString());
export const configDependency = true;
