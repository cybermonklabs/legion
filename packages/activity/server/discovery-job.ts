import { askDependencies } from "./ask-runtime";
import { discover } from "./discovery";
import { openDiscovery } from "./discovery-store";
import { createStore } from "./store";

if (import.meta.main) {
  const path = process.env.ACTIVITY_DISCOVERY_DB;
  const address = process.env.ACTIVITY_DISPATCH_URL;
  if (!path || !address) throw new Error("Set ACTIVITY_DISCOVERY_DB and ACTIVITY_DISPATCH_URL.");
  const dispatch = new URL(address);
  if (dispatch.protocol !== "https:" || dispatch.username || dispatch.password)
    throw new Error("The Dispatch URL must use HTTPS without credentials.");
  const db = openDiscovery(path);
  try {
    const run = await discover(askDependencies(createStore()), db, dispatch);
    console.log(JSON.stringify(run));
    if (run.checks.every((check) => check.error)) process.exitCode = 1;
  } finally {
    db.close();
  }
}
