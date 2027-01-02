import { runService, type ServiceEntry } from "./index";
import * as experiment from "./surfaces/experiment";

/**
 * A service entry that serves the Experiment surface alone, for rows that watch its warm process.
 * Each child process of the service runs this file, so each loads one surface's modules instead of
 * every surface's.
 */
export const experimentEntry: ServiceEntry = { path: import.meta.path, surfaces: [experiment] };

if (import.meta.main) {
  await runService(() => experimentEntry);
}
