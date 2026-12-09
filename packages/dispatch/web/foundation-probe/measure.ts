/** Run only after Dispatch's own Vite --manifest build. Gzip is GNU gzip -9 -n (no file-name or
 * timestamp header), independently for each served file; totals add compressed files, not a
 * recompressed concatenation. Raw route JS is the R3 manifest closure beyond the HTML entry's
 * static closure. Probe assets are in a separate output directory and never counted here. */
import { execFileSync } from "node:child_process";
import { existsSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { basename, join, resolve } from "node:path";
import { ROUTES } from "../src/route-data";

const [out, variant, destination] = process.argv.slice(2);
if (!out || !variant || !destination) throw new Error("usage: bun measure.ts <app-dist> <variant> <json>");
const dist = resolve(out);
type Chunk = { file: string; src?: string; isEntry?: boolean; isDynamicEntry?: boolean; imports?: string[]; dynamicImports?: string[]; css?: string[] };
const manifest: Record<string, Chunk> = JSON.parse(readFileSync(join(dist, ".vite/manifest.json"), "utf8"));
const entries = Object.keys(manifest).filter((key) => manifest[key].isEntry && manifest[key].src?.endsWith(".html"));
if (entries.length !== 1) throw new Error(`Expected one HTML entry, found ${entries.length}`);
function closure(roots: string[]): Set<string> {
  const reached = new Set<string>();
  const todo = [...roots];
  while (todo.length) {
    const key = todo.pop()!;
    if (reached.has(key)) continue;
    const chunk = manifest[key];
    if (!chunk) throw new Error(`Missing manifest chunk ${key}`);
    reached.add(key);
    todo.push(...(chunk.imports ?? []));
  }
  return reached;
}
const sizes = new Map<string, { file: string; raw: number; gzip9: number }>();
function size(file: string) {
  let measured = sizes.get(file);
  if (!measured) {
    const path = join(dist, file);
    measured = { file, raw: statSync(path).size, gzip9: execFileSync("gzip", ["-9", "-n", "-c", path], { maxBuffer: 32 * 1024 * 1024 }).byteLength };
    sizes.set(file, measured);
  }
  return measured;
}
function totals(files: string[]) {
  const rows = [...new Set(files)].sort().map(size);
  return { raw: rows.reduce((sum, row) => sum + row.raw, 0), gzip9: rows.reduce((sum, row) => sum + row.gzip9, 0), files: rows };
}
const entryClosure = closure(entries);
const entryFiles = [...entryClosure].map((key) => manifest[key].file).filter((file) => file.endsWith(".js"));
const allFiles = readdirSync(join(dist, "assets"), { recursive: true, encoding: "utf8" })
  .filter((file) => /\.(js|css)$/.test(file)).map((file) => `assets/${file}`);
const moduleByFile = new Map<string, string[]>();
for (const file of allFiles.filter((file) => file.endsWith(".js"))) {
  const map = join(dist, "source-maps", `${basename(file)}.map`);
  if (!existsSync(map)) throw new Error(`Missing source map ${map}`);
  const sources: string[] = JSON.parse(readFileSync(map, "utf8")).sources;
  moduleByFile.set(file, sources);
}
const allModules = [...new Set([...moduleByFile.values()].flat())].sort();
const expected = ["radix", "base-ui", "react-aria", "mantine"].includes(variant) ? variant : "today";
const variantModules = allModules.filter((source) => /\/components\/foundation\/(radix|base-ui|react-aria|mantine|today)\//.test(`/${source}`));
const unexpectedModules = variantModules.filter((source) => {
  const family = source.match(/\/foundation\/([^/]+)\//)?.[1];
  // today's transparent root is also used by Base UI and React Aria.
  return family !== expected && !(family === "today" && /\/today\/root\.tsx$/.test(source));
});
if (unexpectedModules.length) throw new Error(`Unused variants survived: ${unexpectedModules.join(", ")}`);
const mantineCssPresent = allFiles.filter((file) => file.endsWith(".css")).some((file) => readFileSync(join(dist, file), "utf8").includes("--mantine-"));
if (mantineCssPresent !== (variant === "mantine")) throw new Error(`Mantine CSS selection mismatch in ${variant}: ${mantineCssPresent}`);
for (const [family, pattern] of [["base-ui", /node_modules\/@base-ui\//], ["react-aria", /node_modules\/react-aria-components\//], ["mantine", /node_modules\/@mantine\//]] as const) {
  const present = allModules.some((source) => pattern.test(source));
  if (present !== (variant === family)) throw new Error(`Library selection mismatch for ${family} in ${variant}: ${present}`);
}
const routes = ROUTES.map((route) => {
  const source = `src/${route.module}`;
  const keys = Object.keys(manifest).filter((key) => manifest[key].src === source && manifest[key].isDynamicEntry);
  if (route.load === "lazy" && keys.length !== 1) throw new Error(`Route ${route.id} has ${keys.length} dynamic entries`);
  const own = route.load === "lazy" ? [...closure(keys)].filter((key) => !entryClosure.has(key)) : [];
  const files = own.map((key) => manifest[key].file).filter((file) => file.endsWith(".js"));
  const css = own.flatMap((key) => manifest[key].css ?? []);
  return { id: route.id, paths: route.paths, module: route.module, load: route.load, js: totals(files), css: totals(css), budgetRaw: null, budgetStatus: "NOT_ON_BASELINE" };
});
const legacy = ["components/DisplayMenu.tsx", "components/PanelTrigger.tsx", "components/AnchoredPanel.tsx", "components/MultiSelect.tsx", "features/shell/useDialog.ts", "features/refs/RefPreview.tsx"];
const result = {
  schema: 1,
  commit: execFileSync("git", ["rev-parse", "HEAD"], { encoding: "utf8" }).trim(),
  baseline: "f6e969538d9747d457ad3cf40e39593b7e7e07c6",
  variant,
  command: `VITE_FOUNDATION=${variant} DISPATCH_BUILD=$COMMIT bun run build:web --manifest`,
  compression: "GNU gzip -9 -n -c, one member per file; totals sum members",
  entry: size(manifest[entries[0]].file),
  entryStaticClosure: totals(entryFiles),
  entryCss: totals([...entryClosure].flatMap((key) => manifest[key].css ?? [])),
  entryLimitRaw: 8 * 1024 * 1024,
  routes,
  allJs: totals(allFiles.filter((file) => file.endsWith(".js"))),
  allCss: totals(allFiles.filter((file) => file.endsWith(".css"))),
  allJsCss: totals(allFiles),
  variantModules,
  unexpectedModules,
  mantineCssPresent,
  candidateLibraryModules: allModules.filter((source) => /node_modules\/(?:@base-ui\/|@mantine\/|@radix-ui\/|react-aria(?:-components)?\/|react-stately\/|cmdk\/)/.test(source)),
  retainedLegacyModules: legacy.map((suffix) => ({ module: suffix, files: [...moduleByFile].filter(([, modules]) => modules.some((source) => source.endsWith(`/web/src/${suffix}`))).map(([file]) => file) })),
  rawRouteBudgetsPresent: existsSync(join(import.meta.dir, "../route-budgets.json")),
};
writeFileSync(destination, `${JSON.stringify(result, null, 2)}\n`);
console.log(`FOUNDATION_VARIANT_BEGIN ${variant}`);
console.log(JSON.stringify(result));
console.log(`FOUNDATION_VARIANT_END ${variant}`);
