import { cpSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ROUTES } from "../src/route-data";
import { mapSources, readManifest, repoPath, routePageChunks, writtenScripts } from "./route-chunks";

const { TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_WEB_DIST } = process.env;
if (!TEST_SRCDIR || !BUN_RUNNER_RUNFILE_ONLY_WEB_DIST) {
  throw new Error("route_budget_test requires the production build in its Bazel runfiles");
}
const dist = join(TEST_SRCDIR, BUN_RUNNER_RUNFILE_ONLY_WEB_DIST);
const manifest = Bun.file(join(dist, ".vite", "manifest.json"));
console.log(
  `manifest sha256=${new Bun.CryptoHasher("sha256").update(await manifest.bytes()).digest("hex")}`
);

let status = 0;
for (const script of ["today-chunks", "bundle-budget"]) {
  const { exitCode } = Bun.spawnSync([process.execPath, `web/scripts/${script}.ts`, dist], {
    stdout: "inherit",
    stderr: "inherit",
  });
  console.log(`${script} exit=${exitCode}`);
  if (exitCode !== 0) status = exitCode;
}
if (status !== 0) process.exit(status);

const caps = JSON.parse(readFileSync("web/route-budgets.json", "utf8"));
const built = readManifest(dist);
const { pages } = routePageChunks(built, ROUTES, (key) =>
  mapSources(dist, built.get(key)!.file).map(repoPath)
);
const raw = JSON.parse(readFileSync(join(dist, ".vite/manifest.json"), "utf8"));
const scripts = writtenScripts(dist);
if (!scripts.size || [...scripts.keys()].some((file) =>
  readFileSync(join(dist, file), "utf8").includes("__dispatchQueryActivity")
)) throw new Error("expected nonempty production assets with no query activity test hook");
console.log(`production hook control: read ${scripts.size} JavaScript assets, no __dispatchQueryActivity`);

function fault(name: string, expected: RegExp, plant: (web: string, out: string) => void) {
  const root = mkdtempSync(join(tmpdir(), `route-contract-${name}-`));
  const web = join(root, "packages/dispatch/web");
  const out = join(web, "dist");
  for (const dir of ["scripts", "src", "dist/.vite", "dist/assets", "dist/source-maps"]) {
    mkdirSync(join(web, dir), { recursive: true });
  }
  for (const file of ["bundle-budget.ts", "route-chunks.ts"]) {
    cpSync(`web/scripts/${file}`, join(web, "scripts", file));
  }
  writeFileSync(join(web, "src/route-data.ts"), `export const ROUTES = ${JSON.stringify(ROUTES)};\n`);
  writeFileSync(join(web, "route-budgets.json"), JSON.stringify(caps));
  writeFileSync(join(out, ".vite/manifest.json"), JSON.stringify(raw));
  for (const dir of ["assets", "source-maps"]) {
    for (const name of readdirSync(join(dist, dir))) {
      symlinkSync(join(dist, dir, name), join(out, dir, name));
    }
  }
  plant(web, out);
  const result = Bun.spawnSync([process.execPath, join(web, "scripts/bundle-budget.ts"), out]);
  const diagnostics = result.stderr.toString().trim().split("\n")
    .filter((line) => !line.startsWith("bundle-budget: a new or grown route "));
  if (result.exitCode !== 1 || diagnostics.length !== 1 || !expected.test(diagnostics[0]!)) {
    throw new Error(`${name} exit=${result.exitCode}: ${result.stderr.toString()}`);
  }
  console.log(`control ${name} exit=${result.exitCode}: ${diagnostics[0]}`);
}

fault("missing-budget", /^bundle-budget: route unsent-edits has no budget /, (web) => {
  const { "unsent-edits": removed, ...remaining } = caps;
  if (removed !== 20252) throw new Error("expected unchanged unsent-edits cap");
  writeFileSync(join(web, "route-budgets.json"), JSON.stringify(remaining));
});
fault("unknown-budget", /^bundle-budget: web\/route-budgets\.json holds a budget for proof-unknown,/, (web) => {
  writeFileSync(join(web, "route-budgets.json"), JSON.stringify({ ...caps, "proof-unknown": 0 }));
});
fault("missing-chunk", /^bundle-budget: route unsent-edits: no chunk .* holds src\/proof-missing\.tsx/, (web) => {
  const changed = ROUTES.map((route) =>
    route.id === "unsent-edits" ? { ...route, module: "proof-missing.tsx" } : route
  );
  writeFileSync(join(web, "src/route-data.ts"), `export const ROUTES = ${JSON.stringify(changed)};\n`);
});
fault("no-routes", /^bundle-budget: UNKNOWN: the route table holds no route,/, (web) => {
  writeFileSync(join(web, "src/route-data.ts"), "export const ROUTES = [];\n");
});
fault("entry-static-import", /^bundle-budget: route entry is over its budget:/, (_web, out) => {
  const page = pages.get("issue");
  if (!page || !raw["index.html"]) throw new Error("missing issue or HTML entry");
  const changed = structuredClone(raw);
  changed["index.html"].imports = [...(changed["index.html"].imports ?? []), page];
  writeFileSync(join(out, ".vite/manifest.json"), JSON.stringify(changed));
});
fault("other-dynamic-import", /^bundle-budget: route other is over its budget:/, (_web, out) => {
  const page = pages.get("unsent-edits");
  if (!page) throw new Error("missing unsent-edits page");
  const changed = structuredClone(raw);
  const key = "src/proof-dynamic.ts";
  changed[page].dynamicImports = [...(changed[page].dynamicImports ?? []), key];
  changed[key] = { file: "assets/proof-dynamic.js", src: key, isDynamicEntry: true };
  writeFileSync(join(out, ".vite/manifest.json"), JSON.stringify(changed));
  writeFileSync(join(out, "assets/proof-dynamic.js"), `/*${"x".repeat(300_000)}*/`);
  writeFileSync(join(out, "source-maps/proof-dynamic.js.map"), JSON.stringify({
    version: 3, sources: ["packages/dispatch/web/src/proof-dynamic.ts"], mappings: "",
  }));
});
