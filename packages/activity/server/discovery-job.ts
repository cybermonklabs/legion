import { askDependencies } from "./ask-runtime";
import { discover } from "./discovery";
import { openDiscovery } from "./discovery-store";
import { discoverTree } from "./discovery-tree";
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
    const store = createStore();
    const deps = askDependencies(store);
    const end = new Date();
    const tree = await discoverTree(store, deps.complete, db, dispatch, end);
    console.log(JSON.stringify({ scope: "tree", ...tree }));
    const all = await discover(deps, db, dispatch, end);
    console.log(JSON.stringify({ scope: "all", ...all }));
    if ([tree, all].some((run) => run.checks.every((check) => check.error))) process.exitCode = 1;
  } finally {
    db.close();
  }
}
