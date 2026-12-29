import { createRequire } from "node:module";
import path from "node:path";

if (process.argv.length !== 3) {
  throw new Error("usage: node webkit-launch.mjs <playwright-core directory>");
}
const core = path.resolve(process.argv[2]);
const require = createRequire(import.meta.url);
const { version } = require(path.join(core, "package.json"));
const { webkit } = require(core);
const browser = await webkit.launch();
try {
  console.log(`webkit: Playwright ${version} launched WebKit ${browser.version()}`);
} finally {
  await browser.close();
}
