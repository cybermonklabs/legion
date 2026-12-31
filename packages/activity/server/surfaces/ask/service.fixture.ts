import { runService, type ServiceEntry } from "../../index";
import * as pulls from "../pulls";
import * as timeline from "../timeline";
import * as ask from "./index";

export const askServiceEntry: ServiceEntry = {
  path: import.meta.path,
  surfaces: [ask, pulls, timeline],
};

if (import.meta.main) await runService(() => askServiceEntry);
