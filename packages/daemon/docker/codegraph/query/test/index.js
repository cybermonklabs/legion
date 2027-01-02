// `node --test packages/daemon/docker/codegraph/query/test/` runs this directory as one module, and Node resolves a
// directory to its index.js: it loads every *.test.mjs file beside it. `node --test '<dir>/*.test.mjs'` runs them one
// process per file instead.
const fs = require("node:fs");
const path = require("node:path");
const { pathToFileURL } = require("node:url");

for (const name of fs
  .readdirSync(__dirname)
  .filter((n) => n.endsWith(".test.mjs"))
  .sort()) {
  import(pathToFileURL(path.join(__dirname, name)).href).catch((error) => {
    process.exitCode = 1;
    console.error(`cannot load ${name}:`, error);
  });
}
