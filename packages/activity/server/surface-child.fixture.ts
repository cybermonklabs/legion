import { runService, type ServiceEntry } from "./index";
import { probe } from "./service.fixture";
import * as timeline from "./surfaces/timeline";

/**
 * A service with two surfaces, for the rows that start one to use the probe surface's child:
 * Timeline, whose publish prepares the indexes a read worker loads packed points from, and the
 * probe surface, whose main routes start a child that answers from its own read model. Each of the
 * service's child processes loads its entry's surfaces before it starts, so with every surface in
 * the entry each such row waits for all of them.
 */
export const surfaceChildEntry: ServiceEntry = {
  path: import.meta.path,
  surfaces: [timeline, probe],
};

if (import.meta.main) await runService(() => surfaceChildEntry);
