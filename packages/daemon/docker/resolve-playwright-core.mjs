// Finds the playwright-core of the Playwright that packages/dispatch locks, from that package's
// package.json, and copies it.
//
//   bun resolve-playwright-core.mjs <package.json> --copy <dir>
//     Copies that playwright-core's files into <dir>, each link followed, so the copy holds no link
//     into Bun's store. The worker image's //packages/daemon/image/bun:playwright_core runs it
//     through bun_output (bazel/bun/defs.bzl), which names its output directory last.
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
if (args.length !== 3 || args[1] !== "--copy") {
  throw new Error("usage: bun resolve-playwright-core.mjs <package.json> --copy <dir>");
}
let found = path.resolve(args[0]);
for (const name of ["@playwright/test", "playwright", "playwright-core"]) {
  found = createRequire(found).resolve(`${name}/package.json`);
}
cpSync(path.dirname(found), args[2], { recursive: true, dereference: true });
