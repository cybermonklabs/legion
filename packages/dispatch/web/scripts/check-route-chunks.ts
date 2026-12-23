import { appendFileSync, chmodSync, copyFileSync, mkdirSync, mkdtempSync, readdirSync, statSync, symlinkSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ROUTES } from "../src/route-data";
import { mapSources, readManifest, repoPath, routeClosures, routePageChunks } from "./route-chunks";

const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_WEB_DIST } = process.env;
if (!TEST_SRCDIR || !BUN_RUNNER_RUNFILE_ONLY_WEB_DIST) {
  throw new Error("route_budget_test requires the production build in its Bazel runfiles");
}
const dist = join(TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_WEB_DIST);
const manifest = Bun.file(join(dist, ".vite", "manifest.json"));
console.log(
  `manifest sha256=${new Bun.CryptoHasher("sha256").update(await manifest.bytes()).digest("hex")}`
);

const route = ROUTES.find(({ id }) => id === "unsent-edits");
if (!route || route.load !== "lazy") throw new Error("proof requires lazy route unsent-edits");
const chunks = readManifest(dist);
const { staticKeys, pages } = routePageChunks(chunks, ROUTES, (key) => {
  const chunk = chunks.get(key);
  if (!chunk) throw new Error(`missing manifest chunk ${key}`);
  return mapSources(dist, chunk.file).map(repoPath);
});
const page = pages.get(route.id);
const closures = routeClosures(chunks, staticKeys, pages);
const file = page === undefined ? undefined : chunks.get(page)?.file;
if (!file || !/^assets\/[^/]+\.js$/.test(file)) throw new Error("no route asset for red proof");
const owners = [...closures].filter(([, keys]) => keys.some((key) => chunks.get(key)?.file === file));
if (
  owners.length !== 1 ||
  owners[0]?.[0] !== route.id ||
  staticKeys.some((key) => chunks.get(key)?.file === file)
) {
  throw new Error(`red proof asset is not exclusive to ${route.id}: ${file}`);
}
const overlay = mkdtempSync(join(tmpdir(), "route-cap-red-"));
mkdirSync(join(overlay, "assets"));
for (const name of readdirSync(dist)) {
  if (name !== "assets") symlinkSync(join(dist, name), join(overlay, name));
}
for (const name of readdirSync(join(dist, "assets"))) {
  if (`assets/${name}` !== file) symlinkSync(join(dist, "assets", name), join(overlay, "assets", name));
}
const original = join(dist, file);
const grown = join(overlay, file);
const before = statSync(original).size;
const padding = `\n/* route-cap-red ${"x".repeat(50_000)} */\n`;
copyFileSync(original, grown);
chmodSync(grown, 0o600);
appendFileSync(grown, padding);
const added = statSync(grown).size;
if (added !== before + Buffer.byteLength(padding) || statSync(original).size !== before) {
  throw new Error(`red proof asset sizes: original=${before} overlay=${added}`);
}
console.log(
  `red proof route=${route.id} asset=${file} owners=${owners.map(([id]) => id)} before=${before} after=${added} delta=${added - before} overlay=${overlay}`
);

let status = 0;
for (const script of ["today-chunks", "bundle-budget"]) {
  const { exitCode } = Bun.spawnSync([process.execPath, `web/scripts/${script}.ts`, overlay], {
    stdout: "inherit",
    stderr: "inherit",
  });
  console.log(`${script} exit=${exitCode}`);
  if (exitCode !== 0) status = exitCode;
}
process.exit(status);
