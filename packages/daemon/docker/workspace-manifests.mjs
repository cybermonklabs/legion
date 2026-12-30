import { copyFileSync, existsSync, mkdirSync, readFileSync } from "node:fs";
import path from "node:path";

if (process.argv.length !== 4) {
  throw new Error("usage: bun workspace-manifests.mjs <context> <out>");
}
const [context, out] = process.argv.slice(2);
const lock = Bun.JSONC.parse(readFileSync(path.join(context, "bun.lock"), "utf8"));
const workspaces = Object.keys(lock.workspaces ?? {})
  .filter((workspace) => workspace !== "")
  .sort();
if (workspaces.length === 0) {
  throw new Error(`${context}/bun.lock lists no workspaces`);
}
for (const workspace of workspaces) {
  const manifest = path.join(workspace, "package.json");
  if (!existsSync(path.join(context, manifest))) {
    throw new Error(
      `bun.lock lists the workspace ${workspace}, but the build context holds no ${manifest}: check .dockerignore, and run bun install if the workspace is gone`
    );
  }
  mkdirSync(path.join(out, workspace), { recursive: true });
  copyFileSync(path.join(context, manifest), path.join(out, manifest));
  console.log(manifest);
}
