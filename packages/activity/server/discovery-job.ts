import { mkdir, realpath, stat } from "node:fs/promises";
import { dirname, resolve } from "node:path";
import { openReadModel } from "./model";
import { createReader } from "./sources/store";
import { controllerResponseInputSchema } from "./surfaces/overview/discovery/contract";
import { runDiscovery } from "./surfaces/overview/discovery/scan";
import { recordControllerResponse } from "./surfaces/overview/discovery/storage";

async function main(args: string[]) {
  if (!process.env.ACTIVITY_DISCOVERY_DB)
    throw new Error("Set ACTIVITY_DISCOVERY_DB to the Discovery database path.");
  const dbPath = resolve(process.env.ACTIVITY_DISCOVERY_DB);
  if (args.length === 2 && args[0] === "record-controller") {
    const input = controllerResponseInputSchema.parse(await Bun.file(args[1] ?? "").json());
    console.log(JSON.stringify(recordControllerResponse(dbPath, input)));
    return;
  }
  if (args.length !== 0)
    throw new Error("Run with no arguments to scan, or use record-controller <response.json>.");
  if (!process.env.ACTIVITY_DB_PATH)
    throw new Error("Set ACTIVITY_DB_PATH to the read model database path.");
  const dispatchOrigin = process.env.ACTIVITY_DISPATCH_URL;
  if (!dispatchOrigin)
    throw new Error("Set ACTIVITY_DISPATCH_URL so Discovery can link to Dispatch evidence.");
  const modelPath = await realpath(process.env.ACTIVITY_DB_PATH);
  const modelFile = await stat(modelPath);
  const candidateFile = await stat(dbPath).catch((cause: NodeJS.ErrnoException) => {
    if (cause.code === "ENOENT") return null;
    throw cause;
  });
  if (candidateFile && candidateFile.dev === modelFile.dev && candidateFile.ino === modelFile.ino)
    throw new Error("Use a Discovery database separate from the Activity read model.");
  const store = createReader(process.env);
  const model = openReadModel(modelPath);
  try {
    await mkdir(dirname(dbPath), { recursive: true, mode: 0o700 });
    const scan = await runDiscovery({ model, dbPath, store, dispatchOrigin });
    console.log(JSON.stringify(scan));
  } finally {
    model.close();
  }
}

if (import.meta.main) await main(process.argv.slice(2));
