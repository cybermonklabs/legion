// Negative controls: a copy of the tool with one defect put in, for a check to run against and fail. Each edit names
// text that must occur exactly once in its file, so a control whose text no longer matches fails at once instead of
// running the unchanged tool. REAL is the tool itself, in the same shape.
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
import { HERE, tmpdir } from "./helpers.mjs";

const ROOT = path.join(HERE, "..");

function shape(root) {
  return {
    root,
    tool: path.join(root, "codegraph-base.mjs"),
    import: (file) => import(pathToFileURL(path.join(root, file)).href),
  };
}

export const REAL = shape(ROOT);

// A copy of the tool, tests left out, with each { file, from, to } applied: file is relative to the tool's directory.
export function mutant(...edits) {
  const root = tmpdir("cgb-mutant.");
  for (const entry of fs.readdirSync(ROOT)) {
    if (entry === "test") continue;
    fs.cpSync(path.join(ROOT, entry), path.join(root, entry), {
      recursive: true,
      dereference: true,
    });
  }
  for (const { file, from, to } of edits) {
    const target = path.join(root, file);
    const text = fs.readFileSync(target, "utf8");
    const count = text.split(from).length - 1;
    if (count !== 1)
      throw new Error(`mutant: ${file} holds ${count} copies of ${JSON.stringify(from)}, not 1`);
    fs.chmodSync(target, 0o644);
    fs.writeFileSync(
      target,
      text.replace(from, () => to)
    );
  }
  return shape(root);
}
