// Finds the playwright-core of the Playwright that packages/dispatch locks, from that package's
// package.json, and either prints its directory or copies it.
//
//   bun resolve-playwright-core.mjs <package.json>
//     Prints the directory of that playwright-core. The plugin-deps stage of
//     packages/daemon/docker/worker.Dockerfile runs this form with the stage's Bun, and copies the
//     directory it prints.
//   bun resolve-playwright-core.mjs <package.json> --copy <dir>
//     Copies that playwright-core's files into <dir>, each link followed, so the copy holds no link
//     into Bun's store. The worker image's //packages/daemon/image/bun:playwright_core runs this
//     form through bun_output (bazel/bun/defs.bzl), which names its output directory last.
//
// Bun's isolated linker does not hoist playwright-core at the root's node_modules. This walks the
// chain @playwright/test, playwright, playwright-core with Node's module resolution, resolving each
// package's package.json from the one before it, which answers with the real path rather than
// assuming where the package lies. Any error propagates: a package of the chain that does not
// resolve exits non-zero.
import { cpSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";

const args = process.argv.slice(2);
const copy = args.length === 3 && args[1] === "--copy";
if (args.length !== 1 && !copy) {
  throw new Error(
    "usage: bun resolve-playwright-core.mjs <package.json>, or bun resolve-playwright-core.mjs <package.json> --copy <dir>"
  );
}
let found = path.resolve(args[0]);
for (const name of ["@playwright/test", "playwright", "playwright-core"]) {
  found = createRequire(found).resolve(`${name}/package.json`);
}
if (copy) {
  cpSync(path.dirname(found), args[2], { recursive: true, dereference: true });
} else {
  console.log(path.dirname(found));
}
