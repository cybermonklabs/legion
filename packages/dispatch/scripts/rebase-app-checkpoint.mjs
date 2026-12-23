import { readFileSync, realpathSync, writeFileSync } from "node:fs";
import { dirname, relative, resolve, sep } from "node:path";

const checkpoint = resolve("typecheck_app_checkpoint/app.tsbuildinfo");
const directory = dirname(checkpoint);
const store = resolve("../../node_modules/.bun");
const prefix = store + sep;
const installedStore = realpathSync(store);
const info = JSON.parse(readFileSync(checkpoint, "utf8"));

// The checkpoint build has its own copy of the install. The test uses the
// declared install through a symlink. Preserve file IDs and content hashes:
// TypeScript still checks those hashes when it opens the checkpoint.
if (installedStore === store) throw new Error("expected a symlink to the declared Bun store");
if (!Array.isArray(info.fileNames) || !info.fileNames.every((name) => typeof name === "string")) {
  throw new Error("TypeScript checkpoint has no file-name table");
}
let rebased = 0;
for (let i = 0; i < info.fileNames.length; i++) {
  const path = resolve(directory, info.fileNames[i]);
  if (path.startsWith(prefix)) {
    info.fileNames[i] = relative(directory, installedStore + sep + path.slice(prefix.length));
    rebased++;
  }
}
if (rebased === 0) throw new Error("TypeScript checkpoint names no files in the Bun store");
writeFileSync(checkpoint, JSON.stringify(info));
