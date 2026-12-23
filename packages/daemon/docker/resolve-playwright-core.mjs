import { createRequire } from "node:module";
import path from "node:path";

if (process.argv.length !== 3) {
  throw new Error("usage: bun resolve-playwright-core.mjs <package.json>");
}
let found = path.resolve(process.argv[2]);
for (const name of ["@playwright/test", "playwright", "playwright-core"]) {
  found = createRequire(found).resolve(`${name}/package.json`);
}
console.log(path.dirname(found));
