const { createHash } = require("node:crypto");
const { execFileSync } = require("node:child_process");
const { readFileSync } = require("node:fs");
const { createRequire } = require("node:module");
const { dirname, join, resolve } = require("node:path");

const [mode, input] = process.argv.slice(2);
const expectedIntegrity = "sha512-2fRLTyb9r/2835k5cwcAwOj0DEc44FARnMp5veGsJ+mEAZdi52sNopLu07ZyElQUz058H43whzlERDIaaSw4rg==";
if (mode === "oracle") {
  const lock = JSON.parse(readFileSync(input, "utf8"));
  const pin = lock.packages?.["node_modules/commonmark"];
  if (pin?.version !== "0.31.2" || pin.integrity !== expectedIntegrity || pin.resolved !== "https://registry.npmjs.org/commonmark/-/commonmark-0.31.2.tgz") {
    throw new Error("The independent CommonMark tarball does not match the frozen package integrity");
  }
  process.stdout.write(JSON.stringify({ version: pin.version, integrity: pin.integrity, resolved: pin.resolved }, null, 2) + "\n");
} else if (mode === "build") {
  const repo = resolve(input);
  // proof-editor reaches micromark only through remark-parse and mdast-util-from-markdown; Bun's
  // isolated install links a package's own dependencies beside it alone.
  let from = join(repo, "packages/proof-editor/package.json");
  for (const name of ["remark-parse", "mdast-util-from-markdown", "micromark"]) from = createRequire(from).resolve(name);
  let micromark = dirname(from);
  for (;;) {
    try {
      if (JSON.parse(readFileSync(join(micromark, "package.json"), "utf8")).name === "micromark") break;
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
    }
    const parent = dirname(micromark);
    if (parent === micromark) throw new Error("Cannot identify installed micromark");
    micromark = parent;
  }
  const files = [
    join(micromark, "lib/initialize/document.js"),
    join(micromark, "dev/lib/initialize/document.js"),
    ...[
      "bun.lock", "patches/micromark@4.0.2.patch",
      "packages/envoy/internal/dispatch/mdengine/engine.js", "packages/dispatch/web/dist/index.html",
      "packages/dispatch/e2e/after-code-inputs.ts", "packages/dispatch/e2e/after-code-semantics.ts",
      "packages/dispatch/e2e/after-code-surfaces.ts", "packages/dispatch/e2e/after-code-ask-readers.ts",
      "packages/dispatch/e2e/after-code-keys.e2e.ts", "packages/dispatch/e2e/commonmark-oracle.cjs",
    ].map((path) => join(repo, path)),
  ].map((path) => {
    const bytes = readFileSync(path);
    return { path, bytes: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex") };
  });
  process.stdout.write(JSON.stringify({
    head: execFileSync("git", ["rev-parse", "HEAD"], { cwd: repo, encoding: "utf8" }).trim(),
    candidate: "8443166bacb002abb3f6103cb5410c693c9e14f0",
    inputsWrittenFor: "9828ae9e0bdac3e41ee31aaa328295352b876ea6",
    stackBase: "bd820770ac4475b2a67483b2efa509722a8e97ec",
    node: process.version,
    bun: execFileSync("bun", ["--version"], { encoding: "utf8" }).trim(),
    files,
  }, null, 2) + "\n");
} else {
  throw new Error("usage: node record-build.cjs oracle <package-lock.json> | build <checkout>");
}
