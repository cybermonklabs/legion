import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import * as ts from "typescript";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { fixtureRepository, web } from "./check-modules-fixture";

// The web app reaches the editor stack - ProseMirror, Yjs, y-prosemirror, y-protocols, Milkdown,
// Hocuspocus - only through `@legion/proof-editor`, and `bun run check:modules` in packages/dispatch
// holds it to that: the rule `editor-stack-in-widget` of the root `.dependency-cruiser.json`
// refuses an import of them, in any form and by the name it writes, by every file under web/src but
// features/doc/editor.ts, the editor widget module. Each gate row plants files under web/src of a
// repository of its own (check-modules-fixture.ts) and runs the gate there. The Biome row lints a
// tree of its own that holds what Biome reads - the root's biome.json and the length file it
// extends, this package's package.json and its node_modules - for the bans Biome's
// `noRestrictedImports` keeps beside the gate.

const dispatch = fileURLToPath(new URL("../../", import.meta.url));
/** The configuration the package's Biome reads: the repository root's. */
const BIOME_CONFIG = fileURLToPath(new URL("../../../../biome.json", import.meta.url));
const RULE = "editor-stack-in-widget";
const scratch = temporaryDirectories("editor-import-rule");

/** One module of each banned family, a subpath of one among them. */
const FAMILIES = [
  "prosemirror-state",
  "prosemirror-model",
  "yjs",
  "y-prosemirror",
  "y-protocols/awareness",
  "@milkdown/core",
  "@milkdown/kit/prose/model",
  "@hocuspocus/provider",
];

/** Four forms of import, each as one line naming `specifier`. */
const FORMS = [
  (specifier: string, index: number) => `import { value${index} } from "${specifier}";`,
  (specifier: string, index: number) => `import type { Type${index} } from "${specifier}";`,
  (specifier: string, index: number) => `export { reexport${index} } from "${specifier}";`,
  (specifier: string, index: number) => `export const lazy${index} = () => import("${specifier}");`,
];

const EDITOR_IMPORTS = FAMILIES.flatMap((specifier, family) =>
  FORMS.map((form, kind) => form(specifier, family * FORMS.length + kind))
);

/** A file under web/src in each distinct override region of biome.json, and a test file. */
const REGIONS = [
  "features/doc/x.ts",
  "features/refs/x.ts",
  "features/doc/logic/x.ts",
  "features/doc/ui/x.tsx",
  "features/refs/AgentName.tsx",
  "features/refs/SessionName.tsx",
  "features/refs/routes.ts",
  "features/doc/x.test.ts",
];

/** A tree the lint runs in, with `files` planted under web/src; answers its packages/dispatch. */
function lintTree(files: Record<string, string>): string {
  const root = scratch();
  copyFileSync(BIOME_CONFIG, join(root, "biome.json"));
  // Biome's VCS settings read the root's ignore file; a tree without one stops the run.
  writeFileSync(join(root, ".gitignore"), "node_modules\n");
  const tree = join(root, "packages/dispatch");
  mkdirSync(join(tree, "e2e"), { recursive: true });
  copyFileSync(join(dispatch, "package.json"), join(tree, "package.json"));
  // The root biome.json extends it, and Biome stops on a missing extended file.
  copyFileSync(join(dispatch, "biome-lengths.json"), join(tree, "biome-lengths.json"));
  symlinkSync(join(dispatch, "node_modules"), join(tree, "node_modules"));
  for (const [path, text] of Object.entries(files)) {
    const file = join(tree, "web/src", path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, text);
  }
  return tree;
}

/** The lines of the `noRestrictedImports` diagnostics Biome reports, in order, by the file under
 *  web/src. Biome reports a file's diagnostics in no fixed order. */
async function restrictedLines(tree: string): Promise<Map<string, number[]>> {
  const { stdout, stderr } = await runBounded({
    argv: [
      join(tree, "node_modules/.bin/biome"),
      "check",
      "--reporter=github",
      "--max-diagnostics=none",
      "web/src",
      "e2e",
    ],
    bound: "short",
    cwd: tree,
    from: import.meta.url,
  });
  const found = new Map<string, number[]>();
  const prefix = `${join(tree, "web/src")}/`;
  for (const match of `${stdout}${stderr}`.matchAll(
    /^::error title=lint\/style\/noRestrictedImports,file=([^,]+),line=(\d+)/gm
  )) {
    const path = (match[1] ?? "").replace(prefix, "");
    found.set(path, [...(found.get(path) ?? []), Number(match[2])]);
  }
  for (const lines of found.values()) lines.sort((left, right) => left - right);
  return found;
}

/** `check:modules` over a repository whose web/src holds `files`: its status, what it printed,
 *  and the written name of each import its rule `editor-stack-in-widget` refuses, sorted, by the
 *  importer's path under web/src. The repository installs nothing, so no editor import resolves:
 *  the rule reads each by the name it writes. */
async function gate(files: Record<string, string>) {
  const fixture = fixtureRepository(scratch);
  fixture.write(`${web}/clean.ts`, "export {};\n");
  for (const [path, text] of Object.entries(files)) fixture.write(`${web}/${path}`, text);
  fixture.configure();
  fixture.known();
  await fixture.stage();
  const { status, lines, text } = await fixture.gate();
  const refused = new Map<string, string[]>();
  const refusal = new RegExp(`^new ${RULE}: ${web}/(\\S+) -> (\\S+);`);
  for (const line of lines) {
    const match = refusal.exec(line);
    if (!match?.[1] || !match[2]) continue;
    refused.set(match[1], [...(refused.get(match[1]) ?? []), match[2]].sort());
  }
  return { status, text, refused };
}

test(
  "check:modules refuses each editor library, in every import form, in each override region of biome.json under web/src",
  async () => {
    // A file holds one dependency on a module whatever forms name it, so each form has files of
    // its own: one in each region, naming every family.
    const files: Record<string, string> = {};
    for (const region of REGIONS) {
      FORMS.forEach((form, kind) => {
        const path = join(dirname(region), `form${kind}-${region.split("/").pop()}`);
        files[path] =
          `${FAMILIES.map((specifier, family) => form(specifier, family)).join("\n")}\n`;
      });
    }
    const { status, text, refused } = await gate(files);
    expect(status, text).toBe(1);
    expect(
      Object.keys(files)
        .sort()
        .map((path) => [path, refused.get(path)])
    ).toEqual(
      Object.keys(files)
        .sort()
        .map((path) => [path, [...FAMILIES].sort()])
    );
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "the widget module imports the editor stack while every other restriction still holds there, and the agent-name modules keep their exemptions",
  async () => {
    const otherRestrictions = [
      'import { fireEvent } from "@testing-library/react";',
      'import { actorLabel } from "@legion/contracts";',
      'import { AGENT_LIVE_PATH } from "../../app-route-paths";',
    ];
    const agentImports = [
      'import { fireEvent } from "@testing-library/react";',
      'import { actorLabel } from "@legion/contracts";',
      'import { AGENT_LIVE_PATH } from "../../app-route-paths";',
    ];
    const widget = [...EDITOR_IMPORTS, ...otherRestrictions];
    const exempt = ["features/refs/AgentName.tsx", "features/refs/SessionName.tsx"];
    const tree = lintTree({
      "features/doc/editor.ts": `${widget.join("\n")}\n`,
      ...Object.fromEntries(exempt.map((path) => [path, `${agentImports.join("\n")}\n`])),
      "features/refs/routes.ts": `${agentImports.join("\n")}\n`,
      // The same imports where no exemption applies: each is refused.
      "features/refs/y.ts": `${agentImports.join("\n")}\n`,
    });
    const found = await restrictedLines(tree);
    const first = EDITOR_IMPORTS.length + 1;
    expect(found.get("features/doc/editor.ts")).toEqual([first, first + 1, first + 2]);
    for (const path of [...exempt, "features/refs/routes.ts"]) {
      expect({ path, lines: found.get(path) }).toEqual({ path, lines: [1] });
    }
    expect(found.get("features/refs/y.ts")).toEqual([1, 2, 3]);
  },
  rowLimit("short")
);

test(
  "check:modules passes a tree whose one editor import is the widget module's",
  async () => {
    const { status, text, refused } = await gate({
      "features/doc/editor.ts": 'export type { Doc } from "yjs";\n',
      "features/refs/x.ts": 'export type { YDoc } from "@legion/proof-editor";\n',
    });
    expect({ status, refused: [...refused] }, text).toEqual({ status: 0, refused: [] });
  },
  rowLimit("short", "short", "short", "short")
);

// Biome 2.5.15's rule read no import type node and passed a CommonJS `require`: the gate reads both.
for (const [path, text] of [
  ["features/refs/_probe_type.ts", 'export type Bad = import("yjs").Doc;\n'],
  ["features/refs/_probe_type.cts", 'export type Bad = import("yjs").Doc;\n'],
  ["features/refs/_probe_cjs.cjs", 'module.exports = require("yjs");\n'],
] as const) {
  test(
    `check:modules refuses ${path}'s ${text.trim()}`,
    async () => {
      const gated = await gate({ [path]: text });
      expect({ status: gated.status, refused: [...gated.refused] }, gated.text).toEqual({
        status: 1,
        refused: [[path, ["yjs"]]],
      });
    },
    rowLimit("short", "short", "short", "short")
  );
}

test(
  "check:modules names every file that holds a forbidden import",
  async () => {
    const planted = Array.from({ length: 21 }, (_, index) => `features/refs/_probe_${index}.ts`);
    const { status, text, refused } = await gate(
      Object.fromEntries(planted.map((path) => [path, 'import "yjs";\n']))
    );
    expect(status, text).toBe(1);
    expect(planted.filter((path) => refused.get(path)?.join() !== "yjs")).toEqual([]);
  },
  rowLimit("short", "short", "short", "short")
);

/** Whether `name` is one of the editor stack's packages. */
function isEditorLibrary(name: string): boolean {
  return /^(?:prosemirror-|yjs$|y-prosemirror$|y-protocols$|@milkdown\/|@hocuspocus\/)/.test(name);
}

test("packages/dispatch/package.json declares no banned editor library", () => {
  const manifest = JSON.parse(readFileSync(join(dispatch, "package.json"), "utf8")) as Record<
    string,
    Record<string, string> | undefined
  >;
  const declared = ["dependencies", "devDependencies", "peerDependencies", "optionalDependencies"]
    .flatMap((field) => Object.keys(manifest[field] ?? {}))
    .sort();
  // The manifest's declarations were read: a manifest that declares nothing proves nothing.
  expect(declared).toContain("@legion/proof-editor");
  expect(declared.filter(isEditorLibrary)).toEqual([]);
});

test("no file under packages/dispatch/web declares DocumentJSON and its consumers import @legion/proof-editor/document-json", () => {
  const web = join(dispatch, "web");
  const declarations: string[] = [];
  const importers = new Set<string>();
  let read = 0;
  for (const path of new Bun.Glob("**/*.{ts,tsx,mts,cts}").scanSync({ cwd: web })) {
    if (path.split("/").some((part) => part === "node_modules" || part.startsWith("dist"))) {
      continue;
    }
    const source = ts.createSourceFile(
      path,
      readFileSync(join(web, path), "utf8"),
      ts.ScriptTarget.Latest
    );
    read += 1;
    for (const statement of source.statements) {
      if (
        (ts.isInterfaceDeclaration(statement) || ts.isTypeAliasDeclaration(statement)) &&
        statement.name.text === "DocumentJSON"
      ) {
        declarations.push(path);
      }
      if (
        ts.isImportDeclaration(statement) &&
        ts.isStringLiteral(statement.moduleSpecifier) &&
        statement.moduleSpecifier.text === "@legion/proof-editor/document-json" &&
        statement.importClause?.namedBindings !== undefined &&
        ts.isNamedImports(statement.importClause.namedBindings) &&
        statement.importClause.namedBindings.elements.some(
          (element) => element.name.text === "DocumentJSON"
        )
      ) {
        importers.add(path);
      }
    }
  }
  expect(read).toBeGreaterThan(0);
  expect(declarations).toEqual([]);
  for (const consumer of [
    "src/features/refs/markdown-parse.worker.ts",
    "src/__tests__/pmdoc-fixtures.ts",
    "src/features/refs/markdown-serializer.ts",
    "src/features/refs/parse-worker-fixture.ts",
  ]) {
    expect({ consumer, imports: importers.has(consumer) }).toEqual({ consumer, imports: true });
  }
});
