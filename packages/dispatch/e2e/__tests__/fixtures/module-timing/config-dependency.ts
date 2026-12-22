import { event } from "./witness";

event("config-static-dependency", process.hrtime.bigint().toString());
export const configDependency = true;
