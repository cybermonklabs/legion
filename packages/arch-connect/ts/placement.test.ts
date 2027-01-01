import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import {
  type Entry,
  findEntries,
  type HtmlScripts,
  type Placement,
  parse5Scripts,
  placement,
  placementProgram,
  programId,
  shellWords,
} from "./placement";
import { compilerSetup } from "./project";

const root = mkdtempSync(join(tmpdir(), "arch-connect-ts-placement."));
const json = (value: unknown) => JSON.stringify(value, null, 2) + "\n";
const files: Record<string, string> = {
  "package.json": json({ name: "fixture", private: true }),
  "packages/pi-x/package.json": json({
    name: "@t/pi-x",
    omp: { extensions: ["extensions/x.ts"] },
    scripts: {
      build: "bun build extensions/x.ts --outdir dist --target bun && ../lib/scripts/more.sh dist",
    },
  }),
  "packages/pi-x/extensions/x.ts": `
import { shared } from "../../lib/src/shared";
import type { OnlyType } from "../../lib/src/types-only";
import { Thing } from "../../lib/src/thing";
import { used } from "../../lib/src/barrel";
let kept: Thing | undefined;
let typed: OnlyType | undefined;
export default async function extension() {
  shared(); used(); void kept; void typed;
  const lazy = await import("../../lib/src/lazy");
  return lazy;
}
`,
  "packages/lib/package.json": json({
    name: "@t/lib",
    scripts: { build: "bun build src/shared.ts src/orphan.ts --outdir dist" },
  }),
  "packages/lib/src/shared.ts": `import { deep } from "./deep";\nexport function shared() { return deep(); }\n`,
  "packages/lib/src/deep.ts": "export const deep = () => 1;\n",
  "packages/lib/src/types-only.ts":
    "export interface OnlyType { a: number }\nexport const sideValue = 1;\n",
  "packages/lib/src/thing.ts": "export class Thing { x = 1 }\n",
  "packages/lib/src/barrel.ts": `export { used } from "./used";\nexport { unused } from "./unused";\n`,
  "packages/lib/src/used.ts": "export function used() {}\n",
  "packages/lib/src/unused.ts": "export function unused() {}\n",
  "packages/lib/src/lazy.ts": `export * from "./lazy-part";\n`,
  "packages/lib/src/lazy-part.ts": "export const part = 2;\n",
  "packages/lib/src/orphan.ts": "export const orphan = 3;\n",
  "packages/lib/bin/cmd.ts": `import { shared } from "../src/shared";\nshared();\n`,
  "packages/cl/package.json": json({
    name: "@t/cl",
    files: ["dist/**", "role/**"],
    omp: { bin: ["bin"] },
  }),
  "packages/cl/bin/cmd": "#!/bin/sh\nexec bun dist/cmd.js\n",
  "packages/cl/scripts/build.ts": `
import { join } from "node:path";
export const BUNDLE_ENTRYPOINTS = {
  chan: "bin/chan.ts",
  hook: "hooks/hook.ts",
  idle: "bin/idle.ts",
  cmd: "../lib/bin/cmd.ts",
} as const;
async function bundleFrom(outdir: string, entrypoints: readonly string[]) {
  await Bun.build({ entrypoints, outdir, naming: "[name].[ext]" });
}
export async function buildBundles(outdir: string, entrypoints: readonly string[] = Object.values(BUNDLE_ENTRYPOINTS)) {
  await bundleFrom(outdir, entrypoints);
}
export async function build(out: string) {
  await buildBundles(join(out, "dist"));
  await buildBundles(join(out, "role"), ["src/role-server.ts"]);
}
`,
  "packages/cl/bin/chan.ts": `import { shared } from "../../lib/src/shared";\nshared();\n`,
  "packages/cl/bin/idle.ts": "export const idle = true;\n",
  "packages/cl/hooks/hook.ts": "export const hook = true;\n",
  "packages/cl/hooks/mod.ts": "export default {};\n",
  "packages/cl/src/role-server.ts": "export const role = true;\n",
  "packages/cl/.mcp.json": json({
    mcpServers: { envoy: { command: "bun", args: ["${CLAUDE_PLUGIN_ROOT}/dist/chan.js"] } },
  }),
  "packages/cl/hooks/hooks.json": json({
    hooks: {
      Stop: [
        {
          hooks: [
            {
              type: "command",
              command: "bun",
              args: ["${CLAUDE_PLUGIN_ROOT}/dist/hook.js", "stop"],
            },
          ],
        },
      ],
    },
    modules: ["./mod.ts"],
  }),
  "packages/cl/codex/package.json": json({ name: "@t/codex", bin: { cmd: "bin/cmd" } }),
  "packages/cl/codex/hooks/hooks.json": json({
    hooks: {
      SessionStart: [
        {
          hooks: [
            {
              type: "command",
              command: 'bun --config=/dev/null "${PLUGIN_ROOT}/dist/hook.js" start',
            },
          ],
        },
      ],
    },
  }),
  "packages/cl/test/hooks/hooks.json": json({
    hooks: {
      Stop: [
        {
          hooks: [
            { type: "command", command: "bun", args: ["${CLAUDE_PLUGIN_ROOT}/dist/idle.js"] },
          ],
        },
      ],
    },
  }),
  "packages/web/package.json": json({
    name: "@t/web",
    scripts: { "build:web": "bun --bun vite build --config web/vite.config.ts" },
  }),
  "packages/web/web/vite.config.ts": `import { defineConfig } from "vite";\nexport default defineConfig({ root: "web", build: { outDir: "dist" } });\n`,
  "packages/web/web/index.html":
    '<!doctype html>\n<html><head><script>window.x = 1</script></head>\n<body>\n<script type="module" src="/src/main.tsx"></script>\n</body></html>\n',
  "packages/web/web/src/main.tsx": `const worker = new Worker(new URL("./job.worker.ts", import.meta.url), { type: "module" });\nexport { worker };\n`,
  "packages/web/web/src/job.worker.ts": `import { shared } from "../../../lib/src/shared";\nshared();\n`,
};

const id = (file: string) => programId(`packages/${file}`);
let entries: Entry[];
let placed: Placement;
const program = (file: string) => placed.programs.find((entry) => entry.id === id(file));

beforeAll(async () => {
  for (const [file, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, file)), { recursive: true });
    writeFileSync(join(root, file), text);
  }
  const dependencies = dirname(readlinkSync(join(import.meta.dir, "node_modules", "typescript")));
  const html: HtmlScripts = (await parse5Scripts(dependencies)).scripts;
  const setup = compilerSetup(root, join(root, "node_modules"));
  entries = findEntries(root, html);
  const built = placementProgram(
    [...entries.map((entry) => join(root, entry.file)), join(root, "packages/lib/src/orphan.ts")],
    setup.options,
    setup.host,
    root
  );
  placed = placement(built, root, setup.resolved, entries);
});

test("shellWords splits quotes and operators", () => {
  expect(shellWords(`bun --config=/dev/null "\${PLUGIN_ROOT}/dist/a b.js" x&&y 'q r'|z`)).toEqual([
    "bun",
    "--config=/dev/null",
    "${PLUGIN_ROOT}/dist/a b.js",
    "x",
    "&&",
    "y",
    "q r",
    "|",
    "z",
  ]);
});

test("entries come from manifests and bundle scripts, not from library builds", () => {
  expect(placed.programs.map((entry) => entry.id).sort()).toEqual(
    [
      "cl/bin/chan.ts",
      "cl/bin/idle.ts",
      "cl/hooks/hook.ts",
      "cl/hooks/mod.ts",
      "cl/src/role-server.ts",
      "lib/bin/cmd.ts",
      "pi-x/extensions/x.ts",
      "web/web/src/main.tsx",
    ]
      .map(id)
      .sort()
  );
});

test("Oh My Pi extensions are started by code, with the package script's output", () => {
  expect(program("pi-x/extensions/x.ts")).toMatchObject({
    outputs: ["dist/x.js"],
    production: { started_by: "code", file: "packages/pi-x/package.json", line: 5 },
    built: [{ file: "packages/pi-x/package.json", line: 9 }],
  });
});

test("bundle outputs follow the build script's folder and entry list", () => {
  expect(program("cl/bin/chan.ts")?.outputs).toEqual(["dist/chan.js"]);
  expect(program("cl/src/role-server.ts")).toMatchObject({
    outputs: ["role/role-server.js"],
    built: [{ file: "packages/cl/scripts/build.ts", line: 17 }],
    production: null,
  });
  expect(program("cl/bin/chan.ts")?.built).toEqual([
    {
      file: "packages/cl/scripts/build.ts",
      line: 4,
      why: "packages/cl/scripts/build.ts bundles it into dist/chan.js",
    },
  ]);
});

test("plugin manifests start bundles: MCP servers, hook args and hook command strings", () => {
  expect(program("cl/bin/chan.ts")?.production).toMatchObject({
    started_by: "code",
    file: "packages/cl/.mcp.json",
    line: 6,
  });
  const hook = program("cl/hooks/hook.ts")?.production;
  expect(hook).toMatchObject({
    started_by: "code",
    file: "packages/cl/codex/hooks/hooks.json",
    line: 8,
  });
  expect(hook?.why).toContain("Codex starts the SessionStart hook");
  expect(hook?.also?.map((start) => `${start.file}:${start.line}`)).toEqual([
    "packages/cl/hooks/hooks.json:10",
  ]);
});

test("hook modules are entries that the host loads as source", () => {
  expect(program("cl/hooks/mod.ts")).toMatchObject({
    outputs: [],
    production: { started_by: "code", file: "packages/cl/hooks/hooks.json", line: 19 },
  });
});

test("a bin command runs the bundle of the same name, started by a person", () => {
  const cmd = program("lib/bin/cmd.ts");
  expect(cmd?.name).toBe("cmd command");
  expect(cmd?.production).toMatchObject({
    started_by: "person",
    file: "packages/cl/codex/package.json",
    line: 4,
  });
  expect(cmd?.production?.also?.map((start) => `${start.file}:${start.line}`)).toEqual([
    "packages/cl/package.json:9",
  ]);
});

test("a bundle nothing starts is listed as not production; a test folder's manifest starts nothing", () => {
  expect(program("cl/bin/idle.ts")?.production).toBeNull();
  expect(placed.not_production.map((entry) => entry.id).sort()).toEqual([
    id("cl/bin/idle.ts"),
    id("cl/src/role-server.ts"),
  ]);
  expect(placed.not_production[0].why).toBe(
    "built and shipped (packages/cl/scripts/build.ts:6); no start found"
  );
});

test("the Vite page's module script is the web app's entry", () => {
  expect(program("web/web/src/main.tsx")).toMatchObject({
    production: { started_by: "person", file: "packages/web/web/index.html", line: 4 },
    built: [{ file: "packages/web/package.json", line: 4 }],
  });
});

test("a shared file names every entry that imports it", () => {
  expect(placed.by_file["packages/lib/src/shared.ts"]).toEqual(
    [
      id("cl/bin/chan.ts"),
      id("lib/bin/cmd.ts"),
      id("pi-x/extensions/x.ts"),
      id("web/web/src/main.tsx"),
    ].sort()
  );
  expect(placed.by_file["packages/lib/src/deep.ts"]).toEqual(
    placed.by_file["packages/lib/src/shared.ts"]
  );
});

test("imports read only as types are not followed", () => {
  expect(placed.by_file["packages/lib/src/types-only.ts"]).toEqual([]);
  expect(placed.by_file["packages/lib/src/thing.ts"]).toEqual([]);
});

test("a re-export is followed only to the declaration the importer uses", () => {
  expect(placed.by_file["packages/lib/src/used.ts"]).toEqual([id("pi-x/extensions/x.ts")]);
  expect(placed.by_file["packages/lib/src/unused.ts"]).toEqual([]);
});

test("dynamic imports and workers are followed with all their exports", () => {
  expect(placed.by_file["packages/lib/src/lazy-part.ts"]).toEqual([id("pi-x/extensions/x.ts")]);
  expect(placed.by_file["packages/web/web/src/job.worker.ts"]).toEqual([
    id("web/web/src/main.tsx"),
  ]);
});

test("a file no entry reaches is placed nowhere and listed", () => {
  expect(placed.by_file["packages/lib/src/orphan.ts"]).toEqual([]);
  expect(placed.not_reached).toContain("packages/lib/src/orphan.ts");
  expect(placed.counts.not_reached).toBe(placed.not_reached.length);
});
