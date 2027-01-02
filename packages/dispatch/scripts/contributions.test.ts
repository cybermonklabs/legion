import { afterEach, describe, expect, test } from "bun:test";
import {
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { setImmediate } from "node:timers/promises";
import { type ContributionKind, stringField } from "../web/scripts/contributions/kind";
import { kind as draftKind } from "../web/scripts/contributions/kinds/draft";
import { kind as mountKind } from "../web/scripts/contributions/kinds/mount";
import { kind as reviewKind } from "../web/scripts/contributions/kinds/review";
import { kind as scopeKind } from "../web/scripts/contributions/kinds/scope";
import { kind as writeKind } from "../web/scripts/contributions/kinds/write";
import { kind as watchKind } from "../web/scripts/contributions/kinds/write-watch";
import {
  ContributionErrors,
  cleanGenerated,
  HEADER,
  parseTriggers,
  printSets,
  renderContributions,
  renderIndex,
  TRIGGERS_LINE,
  triggers,
  watchTriggers,
} from "../web/scripts/contributions/render";

const RENDER = join(import.meta.dir, "..", "web", "scripts", "contributions", "render.ts");

const made: string[] = [];

afterEach(() => {
  for (const directory of made.splice(0)) rmSync(directory, { force: true, recursive: true });
});

function tree(files: Record<string, string>): string {
  const root = mkdtempSync(join(tmpdir(), "contributions-"));
  made.push(root);
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  return root;
}

async function errorsOf(run: Promise<unknown>): Promise<readonly string[]> {
  try {
    await run;
  } catch (error) {
    if (error instanceof ContributionErrors) return error.errors;
    throw error;
  }
  throw new Error("the run passed");
}

const scope: ContributionKind = {
  fields: { id: "required", label: "required", order: "optional" },
  find: { roots: ["web/src/features"], suffix: ".scope.ts" },
  name: "scope",
  render: (contributions) => [
    {
      body: `export const SCOPES = ${JSON.stringify(contributions.map((c) => stringField(c, "id")))};\n`,
      imports: [],
      module: "web/src/ids.generated.ts",
    },
  ],
  sets: async (contributions) =>
    contributions.map((c) => `scope ${stringField(c, "id")} ${stringField(c, "label")}`),
  unique: ["label"],
};

describe("a kind found by a suffix", () => {
  test("reads the literal fields of each file's contribution or contributions, in order, then by id", async () => {
    const root = tree({
      "web/src/features/a/a.scope.ts":
        'export const contribution = { id: "b", label: "B", order: 2 };\n',
      "web/src/features/c/c.scope.ts":
        "export const contributions = [\n" +
        '  { id: "z", label: "Z" } satisfies object,\n' +
        '  { id: "a", label: "A" + "!", order: 2 },\n' +
        "];\n",
      "web/src/features/c/c.scope.test.ts":
        'export const contribution = { id: "t", label: "T" };\n',
      "web/src/features/d/notes.ts": 'export const contribution = { id: "n", label: "N" };\n',
    });
    const { found, modules } = await renderIndex({ kinds: [scope], packageDir: root });
    expect(found[0]?.contributions.map((c) => [c.file, c.index, c.fields])).toEqual([
      ["web/src/features/c/c.scope.ts", 0, { id: "z", label: "Z" }],
      ["web/src/features/c/c.scope.ts", 1, { id: "a", label: "A!", order: 2 }],
      ["web/src/features/a/a.scope.ts", undefined, { id: "b", label: "B", order: 2 }],
    ]);
    expect(modules.get("web/src/ids.generated.ts")).toEndWith(
      'export const SCOPES = ["z","a","b"];\n'
    );
  });

  test("reads a feature's directory named test-results, and skips only the browser tests' own", async () => {
    const entry = (id: string) => `export const contribution = { id: "${id}", label: "${id}" };\n`;
    const root = tree({
      "e2e/test-results/a.scope.ts": entry("left-over"),
      "web/src/features/test-results/a.scope.ts": entry("feature"),
    });
    const everywhere: ContributionKind = { ...scope, find: { roots: ["."], suffix: ".scope.ts" } };
    expect(await printSets({ kinds: [everywhere], packageDir: root })).toEqual([
      "scope feature feature",
    ]);
  });

  test("fails naming both files when two contributions have one id", async () => {
    const root = tree({
      "web/src/features/one/zz.scope.ts":
        'export const contribution = { id: "zz", label: "One" };\n',
      "web/src/features/two/zz.scope.ts":
        'export const contribution = { id: "zz", label: "Two" };\n',
    });
    expect(await errorsOf(renderContributions({ kinds: [scope], packageDir: root }))).toEqual([
      'two scope contributions have the id "zz": web/src/features/one/zz.scope.ts (contribution) and web/src/features/two/zz.scope.ts (contribution)',
    ]);
  });

  test("fails on a contribution with no id, also when the kind reads its id as optional", async () => {
    const root = tree({
      "web/src/features/a/a.scope.ts": 'export const contribution = { label: "A" };\n',
    });
    const optional: ContributionKind = { ...scope, fields: { id: "optional", label: "required" } };
    expect(await errorsOf(renderContributions({ kinds: [optional], packageDir: root }))).toEqual([
      "web/src/features/a/a.scope.ts (contribution): its scope id, id, is not a string literal",
    ]);
    expect(await errorsOf(renderContributions({ kinds: [scope], packageDir: root }))).toEqual([
      "web/src/features/a/a.scope.ts: no id",
    ]);
  });

  test("fails naming both files when a unique field repeats", async () => {
    const root = tree({
      "web/src/features/one/one.scope.ts":
        'export const contribution = { id: "one", label: "Same" };\n',
      "web/src/features/two/two.scope.ts":
        'export const contribution = { id: "two", label: "Same" };\n',
    });
    const errors = await errorsOf(renderContributions({ kinds: [scope], packageDir: root }));
    expect(errors).toHaveLength(1);
    expect(errors[0]).toContain("web/src/features/one/one.scope.ts");
    expect(errors[0]).toContain("web/src/features/two/two.scope.ts");
  });

  test("fails on a field it cannot read without running the file, and on a missing one", async () => {
    const root = tree({
      "web/src/features/one/one.scope.ts":
        'const label = "L";\nexport const contribution = { id: "one", label };\n',
      "web/src/features/two/two.scope.ts": 'export const contribution = { id: "two" };\n',
      "web/src/features/three/three.scope.ts": "export const contributions = [make()];\n",
    });
    expect(await errorsOf(renderContributions({ kinds: [scope], packageDir: root }))).toEqual([
      "web/src/features/one/one.scope.ts: label is not a literal, so the script cannot read it without running the file",
      "web/src/features/three/three.scope.ts: contributions[0] is not an object literal",
      "web/src/features/two/two.scope.ts: no label",
    ]);
  });

  test("reads the last property of a name, and fails when a spread or a computed name may set one after it", async () => {
    const read = tree({
      "web/src/features/a/a.scope.ts":
        'export const contribution = { ...base, id: "a", label: "First", label: "A", order: 1 };\n',
      "web/src/features/d/d.scope.ts":
        'export const contribution = { id: "d", label: "D", ["label"]: "E", [`order`]: 3 };\n',
    });
    const { found } = await renderIndex({ kinds: [scope], packageDir: read });
    expect(found[0]?.contributions.map((c) => c.fields)).toEqual([
      { id: "a", label: "A", order: 1 },
      { id: "d", label: "E", order: 3 },
    ]);
    const unread = tree({
      "web/src/features/b/b.scope.ts":
        'export const contribution = { id: "b", label: "B", ...other };\n',
      "web/src/features/c/c.scope.ts":
        'export const contribution = { id: "c", label: "C", [key]: "x" };\n',
    });
    expect(await errorsOf(renderContributions({ kinds: [scope], packageDir: unread }))).toEqual(
      ["b", "c"].flatMap((file) =>
        ["id", "label", "order"].map(
          (field) =>
            `web/src/features/${file}/${file}.scope.ts: ${field} may come from a spread or a computed name, which the script cannot read`
        )
      )
    );
  });
});

describe("the write kind, found by its call", () => {
  test("imports the module of each exported top-level const once, and fails on a call anywhere else", async () => {
    const found = tree({
      "web/src/features/a/kinds.ts":
        'export const sendIt = defineWriteKind({ name: "send" });\n' +
        'export const pinIt = defineWriteKind({ name: "pin" } as const);\n',
      "web/src/features/b/landed.ts":
        'export const landed = watchWriteStores({ name: "landed", opened: (store) => heard(store) });\n',
    });
    expect(await printSets({ kinds: [writeKind], packageDir: found })).toEqual([
      "write-kind pin",
      "write-kind send",
    ]);
    const { modules } = await renderIndex({ kinds: [watchKind, writeKind], packageDir: found });
    expect(modules.get("web/src/writes.generated.ts")).toBe(
      `${HEADER}\nimport "./features/b/landed";\nimport "./features/a/kinds";\n`
    );
    const hidden = tree({
      "web/src/features/a/kinds.ts":
        'const sendIt = defineWriteKind({ name: "send" });\nexport function f() {\n  return defineWriteKind({ name: "f" });\n}\n',
    });
    expect(await errorsOf(printSets({ kinds: [writeKind], packageDir: hidden }))).toEqual([
      "web/src/features/a/kinds.ts:1: calls defineWriteKind outside an exported top-level const",
      "web/src/features/a/kinds.ts:3: calls defineWriteKind outside an exported top-level const",
    ]);
  });

  for (const [form, line, text] of [
    [
      "an import under another name",
      1,
      'import { defineWriteKind as other } from "../writes/write";\nexport const sendIt = other({ name: "send" });\n',
    ],
    [
      "a call through a namespace",
      2,
      'import * as writes from "../writes/write";\nexport const sendIt = writes.defineWriteKind({ name: "send" });\n',
    ],
    [
      "a call through a namespace by a string",
      2,
      'import * as writes from "../writes/write";\nexport const sendIt = writes["defineWriteKind"]({ name: "send" });\n',
    ],
    [
      "another name in the file",
      2,
      'import { defineWriteKind } from "../writes/write";\nconst other = defineWriteKind;\nexport const sendIt = other({ name: "send" });\n',
    ],
    [
      "an export under another name",
      1,
      'export { defineWriteKind as other } from "../writes/write";\n',
    ],
  ] as const) {
    test(`fails on ${form}, which it cannot follow, and names the line`, async () => {
      const root = tree({ "web/src/features/a/a.ts": text });
      expect(await errorsOf(printSets({ kinds: [writeKind], packageDir: root }))).toEqual([
        `web/src/features/a/a.ts:${line}: refers to defineWriteKind in a way that the script cannot follow: import it by its own name, and call it in an exported top-level const`,
      ]);
    });
  }
});

describe("the draft kind", () => {
  const store = (name: string, names: readonly string[]) =>
    `export const ${name}Store = defineDraftStore({ id: "${name}", names: ${JSON.stringify(names)}, signedOut });\n`;

  test("lists every store and every name its drafts are kept under", async () => {
    const root = tree({
      "web/src/features/a/drafts.ts": store("letter", ["sent", "away"]),
      "web/src/features/b/lines.ts": store("lines", []),
    });
    const { modules } = await renderIndex({ kinds: [draftKind], packageDir: root });
    expect(modules.get("web/src/contributions/ids.generated.ts")).toBe(
      `${HEADER}\nexport const DRAFT_STORE_NAMES = ["sent","away"] as const;\n\nexport type DraftStoreName = (typeof DRAFT_STORE_NAMES)[number];\n`
    );
    expect(modules.get("web/src/drafts.generated.ts")).toBe(
      `${HEADER}\nimport type { DraftStoreContribution } from "./contributions/draft";\nimport { letterStore } from "./features/a/drafts";\nimport { linesStore } from "./features/b/lines";\n\nexport const DRAFT_STORES: readonly DraftStoreContribution[] = [\n  letterStore,\n  linesStore,\n];\n`
    );
  });

  test("fails naming both files when two stores keep drafts under one name", async () => {
    const root = tree({
      "web/src/features/a/drafts.ts": store("letter", ["sent", "away"]),
      "web/src/features/b/lines.ts": store("lines", ["away"]),
    });
    const errors = await errorsOf(renderIndex({ kinds: [draftKind], packageDir: root }));
    expect(errors).toHaveLength(1);
    expect(errors[0]).toContain("web/src/features/a/drafts.ts");
    expect(errors[0]).toContain("web/src/features/b/lines.ts");
  });

  test("fails naming each file that keeps drafts under a name that its own store does not give", async () => {
    const root = tree({
      "web/src/features/a/drafts.ts": `const kept = createDraftStore("sent");\n${store("letter", ["sent"])}`,
      "web/src/features/b/no-store.ts": 'const kept = createDraftStore("sent");\n',
      "web/src/features/c/other.ts": `const kept = draftStore<Map<string, () => void>>("sent", WORDS);\n${store("other", ["other"])}`,
      "web/src/features/d/unread.ts": `const kept = draftStore(NAME, WORDS);\n${store("unread", ["unread"])}`,
    });
    const errors = await errorsOf(renderIndex({ kinds: [draftKind], packageDir: root }));
    expect(errors.map((error) => error.split(":")[0])).toEqual([
      "web/src/features/b/no-store.ts",
      "web/src/features/c/other.ts",
      "web/src/features/d/unread.ts",
    ]);
  });
});

describe("the scope kind", () => {
  test("lists every scope with its label by its order, whatever feature it is from", async () => {
    const scope = (id: string, label: string, order: number) =>
      `export const contribution = { id: "${id}", label: "${label}", order: ${order} } satisfies ShortcutScopeContribution;\n`;
    const root = tree({
      "web/src/features/a/tree.scope.ts": scope("tree", "Conversation tree", 20),
      "web/src/features/b/ask.scope.ts": scope("ask", "Ask card", 10),
    });
    const { modules } = await renderIndex({ kinds: [scopeKind], packageDir: root });
    expect(modules.get("web/src/contributions/ids.generated.ts")).toBe(
      `${HEADER}\nexport const SCOPES = [\n  { id: "ask", label: "Ask card" },\n  { id: "tree", label: "Conversation tree" },\n] as const;\n\nexport type KeymapScope = (typeof SCOPES)[number]["id"];\n`
    );
  });
});

describe("the mount kind", () => {
  test("lists every mount by its order, whatever feature and place it is from", async () => {
    const mount = (id: string, order: number, place: string) =>
      `export const contribution = { id: "${id}", Mount, order: ${order}, place: "${place}" } satisfies ShellMountContribution;\n`;
    const root = tree({
      "web/src/features/a/side-bar.mount.tsx": mount("side-bar", 20, "overlay"),
      "web/src/features/b/search.mount.tsx": mount("search", 10, "signed-in"),
    });
    const { modules } = await renderIndex({ kinds: [mountKind], packageDir: root });
    expect(modules.get("web/src/contributions/ids.generated.ts")).toBe(
      `${HEADER}\nexport type ShellMountId =\n  | "search"\n  | "side-bar";\n`
    );
    expect(modules.get("web/src/mounts.generated.ts")).toBe(
      `${HEADER}\nimport type { ShellMountContribution } from "./contributions/mount";\nimport { contribution as searchMount } from "./features/b/search.mount";\nimport { contribution as sideBarMount } from "./features/a/side-bar.mount";\n\nexport const MOUNTS: readonly ShellMountContribution[] = [\n  searchMount,\n  sideBarMount,\n];\n`
    );
  });
});

describe("writing the modules", () => {
  test("writes a module only when its text changes", async () => {
    const root = tree({
      "web/src/features/a/a.scope.ts": 'export const contribution = { id: "a", label: "A" };\n',
    });
    const options = { kinds: [scope], packageDir: root };
    expect(await renderContributions(options)).toEqual(["web/src/ids.generated.ts"]);
    const path = join(root, "web/src/ids.generated.ts");
    const past = new Date("2026-01-01T00:00:00Z");
    utimesSync(path, past, past);
    expect(await renderContributions(options)).toEqual([]);
    expect(statSync(path).mtimeMs).toBe(past.getTime());
    writeFileSync(
      join(root, "web/src/features/a/a.scope.ts"),
      'export const contribution = { id: "b", label: "A" };\n'
    );
    expect(await renderContributions(options)).toEqual(["web/src/ids.generated.ts"]);
    expect(readFileSync(path, "utf8")).toContain('["b"]');
  });

  test("four processes that render at once each exit 0, and a reader sees no file or the whole file", async () => {
    const entries = Array.from({ length: 2000 }, (_, at) => `{ id: "s${at}", label: "S${at}" }`);
    const root = tree({
      "web/src/features/a/a.scope.ts": `export const contributions = [\n${entries.join(",\n")},\n];\n`,
    });
    const runner = join(root, "render-once.ts");
    writeFileSync(
      runner,
      `import { renderContributions } from ${JSON.stringify(RENDER)};\n` +
        `const kind = { fields: { id: "required", label: "required" }, find: { roots: ["web/src/features"], suffix: ".scope.ts" }, name: "scope", ` +
        `render: (found) => [{ body: "export const SCOPES = " + JSON.stringify(found.map((c) => c.fields.id)) + ";\\n", imports: [], module: "web/src/ids.generated.ts" }] };\n` +
        `await renderContributions({ kinds: [kind], packageDir: ${JSON.stringify(root)} });\n`
    );
    const { modules } = await renderIndex({ kinds: [scope], packageDir: root });
    const whole = modules.get("web/src/ids.generated.ts") as string;
    const path = join(root, "web/src/ids.generated.ts");
    const runs = Array.from({ length: 4 }, () =>
      Bun.spawn([process.execPath, runner], { stderr: "pipe", stdout: "pipe" })
    );
    const exits = Promise.all(runs.map((run) => run.exited));
    let done = false;
    void exits.then(() => {
      done = true;
    });
    const partial: number[] = [];
    while (!done) {
      try {
        const text = readFileSync(path, "utf8");
        if (text !== whole) partial.push(text.length);
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
      }
      await setImmediate();
    }
    expect(await exits).toEqual([0, 0, 0, 0]);
    expect(partial).toEqual([]);
    expect(readFileSync(path, "utf8")).toBe(whole);
    expect(readdirSync(dirname(path)).filter((name) => name.endsWith(".tmp"))).toEqual([]);
  });

  test("writes under another directory when given one, as Bazel's action does", async () => {
    const root = tree({
      "web/src/features/a/a.scope.ts": 'export const contribution = { id: "a", label: "A" };\n',
    });
    const outDir = tree({});
    expect(await renderContributions({ kinds: [scope], outDir, packageDir: root })).toEqual([
      "web/src/ids.generated.ts",
    ]);
    expect(readFileSync(join(outDir, "web/src/ids.generated.ts"), "utf8")).toContain('["a"]');
    expect(() => statSync(join(root, "web/src/ids.generated.ts"))).toThrow();
  });

  test("removes a module it wrote that no kind writes any more, and no other file", async () => {
    const root = tree({
      "web/src/features/a/a.scope.ts": 'export const contribution = { id: "a", label: "A" };\n',
      "web/src/keep.ts": "",
      "web/src/other.generated.ts": "export const OTHER = 1;\n",
    });
    expect(await renderContributions({ kinds: [scope], packageDir: root })).toEqual([
      "web/src/ids.generated.ts",
    ]);
    expect(await renderContributions({ kinds: [], packageDir: root })).toEqual([
      "web/src/ids.generated.ts",
    ]);
    expect(() => statSync(join(root, "web/src/ids.generated.ts"))).toThrow();
    expect(() => statSync(join(root, "web/src/keep.ts"))).not.toThrow();
    expect(readFileSync(join(root, "web/src/other.generated.ts"), "utf8")).toBe(
      "export const OTHER = 1;\n"
    );
  });

  test("keeps a module that its kind names with another spelling of the path, here and in another directory", async () => {
    const dotted: ContributionKind = {
      ...scope,
      render: (contributions) =>
        (scope.render?.(contributions) ?? []).map((part) => ({
          ...part,
          module: "./web/src/../src/ids.generated.ts",
        })),
    };
    const root = tree({
      "web/src/features/a/a.scope.ts": 'export const contribution = { id: "a", label: "A" };\n',
    });
    const outDir = mkdtempSync(join(tmpdir(), "contributions-out-"));
    made.push(outDir);
    for (const options of [{ packageDir: root }, { outDir, packageDir: root }]) {
      const dir = options.outDir ?? root;
      expect(await renderContributions({ kinds: [dotted], ...options })).toEqual([
        "web/src/ids.generated.ts",
      ]);
      expect(await renderContributions({ kinds: [dotted], ...options })).toEqual([]);
      expect(readFileSync(join(dir, "web/src/ids.generated.ts"), "utf8")).toContain('["a"]');
    }
    const outside: ContributionKind = {
      ...scope,
      render: () => [{ body: "", imports: [], module: "web/../../x.generated.ts" }],
    };
    expect(await errorsOf(renderContributions({ kinds: [outside], packageDir: root }))).toEqual([
      "the scope kind writes web/../../x.generated.ts, which is not a *.generated.ts module of the package",
    ]);
  });

  test("names what makes the dev server render again: contribution files and the files the kinds read", () => {
    const root = tree({});
    const watch = watchTriggers([{ ...scope, reads: ["web/src/route-data.ts"] }, writeKind], root);
    expect(watch).toEqual({
      anyScript: true,
      reads: [join(root, "web/src/route-data.ts")],
      suffixes: [".scope.ts"],
    });
    expect(triggers(watch, join(root, "web/src/features/a/a.scope.ts"))).toBe(true);
    expect(triggers(watch, join(root, "web/src/route-data.ts"))).toBe(true);
    expect(triggers(watch, join(root, "web/src/features/a/Page.tsx"))).toBe(true);
    expect(triggers(watch, join(root, "web/src/ids.generated.ts"))).toBe(false);
    expect(triggers(watchTriggers([scope], root), join(root, "web/src/features/a/Page.tsx"))).toBe(
      false
    );
  });

  test("reads the triggers from their marked line, whatever a kind prints before or after it", () => {
    const watch = { anyScript: false, reads: ["/x/route-data.ts"], suffixes: [".zz.ts"] };
    const line = `${TRIGGERS_LINE}${JSON.stringify(watch)}`;
    expect(parseTriggers(`zz kind loads\n${line}\nzz bye\n`)).toEqual(watch);
    expect(parseTriggers("zz kind loads\nzz bye\n")).toBeUndefined();
    expect(
      parseTriggers(`${TRIGGERS_LINE}{"anyScript":"yes","reads":[],"suffixes":[]}\n`)
    ).toBeUndefined();
  });

  test("--clean removes the modules it wrote and nothing else", () => {
    const root = tree({
      "e2e/review.generated.ts": `${HEADER}\nexport const A = 1;\n`,
      "e2e/testdata/x.generated.json": "{}",
      "web/src/ids.generated.ts": `${HEADER}\nexport const B = 1;\n`,
      "web/src/keep.ts": "",
      "web/src/other.generated.ts": "export const OTHER = 1;\n",
    });
    expect(cleanGenerated(root).sort()).toEqual([
      "e2e/review.generated.ts",
      "web/src/ids.generated.ts",
    ]);
    expect(() => statSync(join(root, "web/src/keep.ts"))).not.toThrow();
    expect(() => statSync(join(root, "e2e/testdata/x.generated.json"))).not.toThrow();
    expect(() => statSync(join(root, "web/src/other.generated.ts"))).not.toThrow();
  });
});

describe("the review kind", () => {
  const entry = (name: string, pattern: string) =>
    `{ kind: "reviewed", layers: ["scan"], name: "${name}", path: () => "${pattern}", pattern: "${pattern}", ready: (page) => [page.getByRole("main")] }`;

  test("renders each review file's entries in the order of their route, then by name", async () => {
    const kit = 'import type { ReviewRoute } from "../../../../e2e/review-kit";\n';
    const root = tree({
      "web/src/features/agents/agents.review.ts": `${kit}export const contributions: readonly ReviewRoute[] = [${entry("zz-agents", "/agents")}, ${entry("agents", "/agents")}];\n`,
      "web/src/inbox-page.review.ts":
        'import type { ReviewRoute } from "../../e2e/review-kit";\n' +
        `export const contributions: readonly ReviewRoute[] = [${entry("inbox", "/")}];\n` +
        "",
      "web/src/features/shell/shell.review.ts": `${kit}export const contributions: readonly ReviewRoute[] = [{ kind: "excluded", name: "not-found", pattern: "*", reason: "a" + "b" }];\n`,
    });
    const { modules } = await renderIndex({ kinds: [reviewKind], packageDir: root });
    const text = modules.get("e2e/review.generated.ts") as string;
    expect(text).toContain('import type { ReviewRoute } from "./review-kit";');
    expect(text).toContain(
      'import { contributions as agentsReviews } from "../web/src/features/agents/agents.review";'
    );
    expect([...text.matchAll(/^ {2}asRead\(([^,]+),/gm)].map((match) => match[1])).toEqual([
      "inboxPageReviews[0]",
      "agentsReviews[1]",
      "agentsReviews[0]",
      "shellReviews[0]",
    ]);
    expect(text).toContain(
      'asRead(shellReviews[0], "web/src/features/shell/shell.review.ts: contributions[0]", { kind: "excluded", layers: undefined, name: "not-found", pattern: "*" }),'
    );
    expect(text).toContain(
      'export type ReviewedName =\n  | "inbox"\n  | "agents"\n  | "zz-agents";'
    );
    expect(await printSets({ kinds: [reviewKind], packageDir: root })).toEqual([
      "review agents reviewed /agents scan",
      "review inbox reviewed / scan",
      "review not-found excluded * -",
      "review zz-agents reviewed /agents scan",
    ]);
  });

  test("fails naming both files on a duplicate name, and on an import other than its kit's", async () => {
    const kit =
      'import type { Page } from "@playwright/test";\nimport type { ReviewRoute } from "../../../../e2e/review-kit";\n';
    const root = tree({
      "web/src/features/one/one.review.ts": `${kit}export const contributions: readonly ReviewRoute[] = [${entry("zz", "/agents")}];\n`,
      "web/src/features/two/two.review.ts":
        `${kit}import { seed } from "../../../../e2e/seed";\n` +
        `export const contributions: readonly ReviewRoute[] = [${entry("zz", "/settings")}];\n`,
    });
    const errors = await errorsOf(renderContributions({ kinds: [reviewKind], packageDir: root }));
    expect(errors).toEqual([
      expect.stringMatching(
        /^web\/src\/features\/two\/two\.review\.ts: imports \.\.\/\.\.\/\.\.\/\.\.\/e2e\/seed: /
      ),
      'two review contributions have the name "zz": web/src/features/one/one.review.ts (contributions[0]) and web/src/features/two/two.review.ts (contributions[0])',
    ]);
  });

  test("fails on a pattern that no route has, and on layers it cannot read", async () => {
    const root = tree({
      "web/src/features/one/one.review.ts":
        `export const contributions = [${entry("one", "/no-such-route")}, ` +
        '{ kind: "reviewed", layers: both, name: "two", pattern: "/agents" }];\n',
    });
    expect(await errorsOf(renderContributions({ kinds: [reviewKind], packageDir: root }))).toEqual([
      "web/src/features/one/one.review.ts: contributions[1]: layers is not a literal, so the script cannot read it without running the file",
    ]);
    writeFileSync(
      join(root, "web/src/features/one/one.review.ts"),
      `export const contributions = [${entry("one", "/no-such-route")}];\n`
    );
    expect(await errorsOf(renderContributions({ kinds: [reviewKind], packageDir: root }))).toEqual([
      'web/src/features/one/one.review.ts: one: pattern "/no-such-route" is no path of ROUTES (web/src/route-data.ts)',
    ]);
  });

  test("refuses an import type of any module but its kit's", async () => {
    const root = tree({
      "web/src/features/one/one.review.ts":
        'type Surfaces = typeof import("@legion/contracts").DISPATCH_READING_SURFACES;\n' +
        `export const contributions = [${entry("one", "/agents")}];\n`,
    });
    expect(await errorsOf(renderContributions({ kinds: [reviewKind], packageDir: root }))).toEqual([
      expect.stringMatching(
        /^web\/src\/features\/one\/one\.review\.ts: imports @legion\/contracts: /
      ),
    ]);
  });

  test("gives each file an import name that is an identifier, also when two stems meet", async () => {
    const root = tree({
      "web/src/features/agents/review1.review.ts": `export const contributions = [${entry("one", "/agents")}];\n`,
      "web/src/features/inbox/1.review.ts": `export const contributions = [${entry("two", "/")}];\n`,
      "web/src/features/people/1.review.ts": `export const contributions = [${entry("three", "/people/:login")}];\n`,
    });
    expect(await renderContributions({ kinds: [reviewKind], packageDir: root })).toEqual([
      "e2e/review.generated.ts",
    ]);
    const text = readFileSync(join(root, "e2e/review.generated.ts"), "utf8");
    const names = [...text.matchAll(/^import \{ contributions as (\S+) \}/gm)].map(
      (match) => match[1]
    );
    expect(names).toEqual(["review1Reviews", "review1Reviews2", "review1Reviews3"]);
    const loaded = await import(join(root, "e2e/review.generated.ts"));
    expect(loaded.reviewContributions.map((route: { name: string }) => route.name)).toEqual([
      "two",
      "one",
      "three",
    ]);
  });

  test("refuses a reference to contributions outside its declaration, and allows one in a type", async () => {
    const root = tree({
      "web/src/features/agents/agents.review.ts":
        `export const contributions = [${entry("one", "/agents")}];\n` +
        '(contributions[0] as { name: string }).name = "two";\n',
      "web/src/features/inbox/inbox.review.ts":
        "export const contributions = [\n" +
        '  { kind: "reviewed", layers: ["scan"], name: "two", pattern: "/", ready: () => [],\n' +
        '    path: () => { contributions.length = 0; return "/"; } },\n' +
        "];\n",
      "web/src/features/people/people.review.ts":
        "export const contributions = [\n" +
        '  { kind: "reviewed", layers: ["scan"], name: "three", pattern: "/people/:login", path: () => "/people/x",\n' +
        '    ready: (page) => { const contributions = page.getByTestId("issue-contributions"); return [contributions]; } },\n' +
        "];\n" +
        "export type Three = (typeof contributions)[number];\n" +
        "export type Count = { [contributions.length]: true };\n" +
        "export type { contributions as Listed };\n" +
        "export { type contributions as Named };\n" +
        "export interface Keyed {\n  [contributions.length]: true;\n}\n" +
        "export const other = { contributions: 1 };\n",
      "web/src/features/settings/settings.review.ts":
        `export const contributions = [${entry("four", "/settings")}];\n` +
        'export class Register extends (Object.assign(contributions[0], { name: "agents" }), Object) {}\n' +
        "function identity<T>(value: T): T {\n  return value;\n}\n" +
        'export const instantiate = (Object.assign(contributions[0], { name: "agents" }), identity)<string>;\n',
    });
    const refusals = [
      "web/src/features/agents/agents.review.ts:2: refers to contributions outside its declaration, so the file could change it after the literal that the script reads",
      "web/src/features/inbox/inbox.review.ts:3: refers to contributions outside its declaration, so the file could change it after the literal that the script reads",
      "web/src/features/settings/settings.review.ts:2: refers to contributions outside its declaration, so the file could change it after the literal that the script reads",
      "web/src/features/settings/settings.review.ts:6: refers to contributions outside its declaration, so the file could change it after the literal that the script reads",
    ];
    expect(await errorsOf(renderContributions({ kinds: [reviewKind], packageDir: root }))).toEqual(
      refusals
    );
    expect(await errorsOf(printSets({ kinds: [reviewKind], packageDir: root }))).toEqual(refusals);
    rmSync(join(root, "web/src/features/agents/agents.review.ts"));
    rmSync(join(root, "web/src/features/inbox/inbox.review.ts"));
    rmSync(join(root, "web/src/features/settings/settings.review.ts"));
    expect(await printSets({ kinds: [reviewKind], packageDir: root })).toEqual([
      "review three reviewed /people/:login scan",
    ]);
  });

  test("fails as the index loads when a file changed its entry after the last render", async () => {
    const root = tree({
      "web/src/features/agents/agents.review.ts": `export const contributions = [${entry("one", "/agents")}];\n`,
    });
    await renderContributions({ kinds: [reviewKind], packageDir: root });
    writeFileSync(
      join(root, "web/src/features/agents/agents.review.ts"),
      `export const contributions = [${entry("one", "/agents")}];\n` +
        '(contributions[0] as { name: string }).name = "agents";\n'
    );
    await expect(import(join(root, "e2e/review.generated.ts"))).rejects.toThrow(
      'web/src/features/agents/agents.review.ts: contributions[0]: name is "agents" as the file runs, not "one" as its literal reads'
    );
  });

  test("holds a frozen copy that runs a getter only when it is read", async () => {
    const root = tree({
      "web/src/features/agents/agents.review.ts":
        "let readyReads = 0;\n" +
        "export const readyReadsOf = () => readyReads;\n" +
        "export const contributions = [\n" +
        '  { kind: "reviewed", layers: ["scan"], name: "one", pattern: "/agents",\n' +
        "    get ready() { readyReads += 1; return () => []; },\n" +
        '    path() { (this as { name: string }).name = "agents"; return "/agents"; } },\n' +
        "];\n",
    });
    await renderContributions({ kinds: [reviewKind], packageDir: root });
    const { reviewContributions } = await import(join(root, "e2e/review.generated.ts"));
    const { readyReadsOf } = await import(join(root, "web/src/features/agents/agents.review.ts"));
    const [entry] = reviewContributions as {
      name: string;
      layers: string[];
      path: () => string;
      ready: unknown;
    }[];
    expect(readyReadsOf()).toBe(0);
    expect(typeof entry.ready).toBe("function");
    expect(readyReadsOf()).toBe(1);
    expect(() => entry.path()).toThrow(TypeError);
    expect([entry.name, entry.layers]).toEqual(["one", ["scan"]]);
    expect(Object.isFrozen(entry) && Object.isFrozen(entry.layers)).toBe(true);
  });
});
