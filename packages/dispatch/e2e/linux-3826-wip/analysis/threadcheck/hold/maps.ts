// Runs keepSourceMaps, as written in the reply-pairs file, against two stub dists laid out as
// the builds lay them out (assets/*.js beside source-maps/*.js.map), then lists what it copied.
import { copyFile, mkdir, mkdtemp, readdir, writeFile } from "node:fs/promises";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const source = readFileSync(
  "/legion/workspaces/cybermonklabs/legion/linux-3826/packages/dispatch/e2e/inbox-thread-reply-pairs.ts",
  "utf8"
);
const text = /async function keepSourceMaps[\s\S]*?\n}\n/.exec(source)?.[0];
if (text === undefined) throw new Error("keepSourceMaps was not found");
const root = await mkdtemp(join(import.meta.dir, "maps-"));
for (const build of ["a", "b"]) {
  await mkdir(join(root, build, "assets"), { recursive: true });
  await mkdir(join(root, build, "source-maps"), { recursive: true });
  await writeFile(join(root, build, "assets", `index-${build}.js`), "code");
  await writeFile(join(root, build, "assets", `index-${build}.css`), "style");
  await writeFile(join(root, build, "source-maps", `index-${build}.js.map`), "{}");
  await writeFile(join(root, build, "source-maps", `index-${build}.css.map`), "{}");
}
let distRoot = root;
const webDistOf = (build: string) => join(distRoot, build);
const info = { outputPath: (...parts: string[]) => join(root, "out", ...parts) };
Object.assign(globalThis, { copyFile, mkdir, readdir, join, webDistOf, info });
const transpiler = new Bun.Transpiler({ loader: "ts" });
eval(transpiler.transformSync(`globalThis.__keep = ${text.replace("async function keepSourceMaps", "async function")};`));
await (Reflect.get(globalThis, "__keep") as (info: unknown) => Promise<void>)(info);
for (const build of ["a", "b"]) console.log(build, (await readdir(join(root, "out", "source-maps", build))).sort().join(" "));
const missing = await mkdtemp(join(import.meta.dir, "maps-missing-"));
await mkdir(join(missing, "a", "assets"), { recursive: true });
distRoot = missing;
await (Reflect.get(globalThis, "__keep") as (info: unknown) => Promise<void>)({ outputPath: (...parts: string[]) => join(missing, "out", ...parts) }).catch((error: unknown) => console.log("a dist with no source-maps/:", String(error).slice(0, 90)));
console.log(root, missing);
