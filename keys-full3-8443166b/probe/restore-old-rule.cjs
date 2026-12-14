const { createHash } = require("node:crypto");
const { readFileSync, writeFileSync, realpathSync } = require("node:fs");
const { createRequire } = require("node:module");
const { dirname, join, resolve, sep } = require("node:path");

const repo = realpathSync(process.argv[2] ?? "");
// proof-editor reaches micromark only through remark-parse and mdast-util-from-markdown; Bun's
// isolated install links a package's own dependencies beside it alone.
let from = join(repo, "packages/proof-editor/package.json");
for (const name of ["remark-parse", "mdast-util-from-markdown", "micromark"]) from = createRequire(from).resolve(name);
let root = dirname(from);
for (;;) {
  try {
    const metadata = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
    if (metadata.name === "micromark") {
      if (metadata.version !== "4.0.2") throw new Error("Expected the candidate's micromark 4.0.2");
      break;
    }
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
  }
  const parent = dirname(root);
  if (parent === root) throw new Error("Cannot identify the installed micromark package");
  root = parent;
}
const files = ["lib/initialize/document.js", "dev/lib/initialize/document.js"];
const edits = files.map((relative) => {
  const path = realpathSync(join(root, relative));
  if (!path.startsWith(resolve(repo, "node_modules") + sep)) {
    throw new Error("The control refuses a dependency tree outside this disposable checkout");
  }
  const before = readFileSync(path, "utf8");
  const marker = "childFlow.currentConstruct !== codeIndented &&";
  if (before.split(marker).length !== 2) throw new Error(`${relative}: expected the single PR273 condition`);
  const after = before.includes(`        ${marker}\n`)
    ? before.replace(`        ${marker}\n`, "")
    : before.replace(`${marker} `, "");
  if (after === before || after.includes(marker)) throw new Error(`${relative}: cannot restore only the interruption condition`);
  return { path, relative, before, after };
});
const digest = (text) => createHash("sha256").update(text).digest("hex");
for (const { path, after } of edits) writeFileSync(path, after);
process.stdout.write(JSON.stringify({
  control: "Only PR273's interruption exception removed; UI, probe and every other patch unchanged",
  files: edits.map(({ path, relative, before, after }) => ({ path, relative, before: digest(before), after: digest(after) })),
}, null, 2) + "\n");
