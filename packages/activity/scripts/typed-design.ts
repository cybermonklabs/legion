import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { type SourceFile, typedViolations } from "@legion/design/checks";

/**
 * The folders of the web interface whose scripts the typed design rules read. The rules need one
 * TypeScript program over every file they reach, so the package runs them once, here, rather than
 * once per surface.
 */
const FOLDERS = ["web/src/surfaces/pulls"];

const root = resolve(import.meta.dir, "..");
const sourceRoot = join(root, "web/src");
const notInterface = /(\.test|-browser|-fixture)\.tsx?$/;

function scriptsUnder(folder: string): SourceFile[] {
  const found: SourceFile[] = [];
  for (const name of readdirSync(folder).sort()) {
    const path = join(folder, name);
    if (statSync(path).isDirectory()) {
      if (name !== "node_modules" && name !== "__tests__") found.push(...scriptsUnder(path));
    } else if (/\.tsx?$/.test(name) && !notInterface.test(name)) {
      found.push({ path, text: readFileSync(path, "utf8") });
    }
  }
  return found;
}

const files = FOLDERS.flatMap((folder) => scriptsUnder(join(root, folder)));
if (files.length === 0) {
  console.error(`UNKNOWN: no script to read under ${FOLDERS.join(", ")}, so no rule was applied`);
  process.exit(2);
}
const found = await typedViolations(files, sourceRoot);
for (const { file, line, rule, text, says } of found) {
  console.error(`${relative(root, file)}:${line} ${rule} ${text}\n  ${says}`);
}
console.log(`typed design rules: ${files.length} files read, ${found.length} findings`);
if (found.length > 0) process.exit(1);
