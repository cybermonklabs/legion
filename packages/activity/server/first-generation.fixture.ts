import { runService, type ServiceEntry } from "./index";
import * as changeEffect from "./surfaces/change-effect";
import * as timeline from "./surfaces/timeline";

/**
 * The service of the first-generation rows, with the two surfaces they use. Each child process loads
 * its entry's surfaces before it starts, and those rows wait for the writer's start. The rows read
 * the Timeline summary, and Change Effect reads its settings when a refresh starts, which the setup
 * row makes fail.
 */
export const firstGenerationEntry: ServiceEntry = {
  path: import.meta.path,
  surfaces: [changeEffect, timeline],
};

if (import.meta.main) await runService(() => firstGenerationEntry);
