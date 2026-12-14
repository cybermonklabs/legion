import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { extname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import ts from "typescript";
import type { RatchetEntry } from "../../web/scripts/ratchets/ratchets";
import biomeIgnore from "../../web/scripts/ratchets/readers/biome-ignore";
import knownViolations from "../../web/scripts/ratchets/readers/known-violations";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { ratchetRepository, readersDirectory, writeInto } from "./ratchet-repository";

const scratch = temporaryDirectories("ratchet-readers");
const exhaustive = "lint/correctness/useExhaustiveDependencies";

const forms = [
  // web/src/features/issue-page/verification-filter/VerificationFilterBody.tsx:1203.
  [
    "line.ts",
    "// biome-ignore lint/a11y/useSemanticElements: a treeitem owns its rows",
    ["lint/a11y/useSemanticElements"],
    "a treeitem owns its rows",
  ],
  // web/src/features/issue-page/verification-filter/VerificationFilterBody.tsx:1167.
  [
    "jsx.tsx",
    "export const A = <p>{/* biome-ignore lint/a11y/noStaticElementInteractions lint/a11y/useKeyWithClickEvents: a\n     tree row handles clicks */}</p>;",
    ["lint/a11y/noStaticElementInteractions", "lint/a11y/useKeyWithClickEvents"],
    "a tree row handles clicks",
  ],
  // web/src/features/inbox/Inbox.tsx:216–217.
  [
    "continuation.tsx",
    "export const A = <p>{/* See above.\n     biome-ignore lint/a11y/useKeyWithClickEvents: explained above. */}</p>;",
    ["lint/a11y/useKeyWithClickEvents"],
    "explained above.",
  ],
  // e2e/__tests__/fixtures/zero-wait-probes.fixture.ts:213,227.
  [
    "range.ts",
    "// biome-ignore-start lint/suspicious/noVar: a binding is planted\nvar a = 1;\n// biome-ignore-end lint/suspicious/noVar: a binding is planted",
    ["lint/suspicious/noVar"],
    "a binding is planted",
  ],
  // e2e/__tests__/fixtures/row-callee-spellings.fixture.ts:66.
  ["format.ts", "// biome-ignore format: keep", ["format"], "keep"],
  // web/src/styles.css:1143.
  [
    "line.css",
    "/* biome-ignore lint/complexity/noImportantStyles: keep the inline style */",
    ["lint/complexity/noImportantStyles"],
    "keep the inline style",
  ],
  // web/src/theme/no-raw-colors.test.ts:250,252 (repeated suppression in the same file).
  [
    "duplicates.ts",
    "// biome-ignore format: same\nconst a = 1;\n// biome-ignore format: same\nconst b = 2;",
    ["format", "format"],
    "same",
  ],
  // A directive inside a string literal is not a comment.
  ["string.ts", 'const text = "// biome-ignore format: keep";', [], ""],
  // JSX text is not a comment, but a JSX expression can contain one.
  ["jsx-text.tsx", "export const A = <p>/* biome-ignore format: keep */</p>;", [], ""],
  [
    "jsx-comment.tsx",
    "export const A = <p>{/* biome-ignore format: keep */}</p>;",
    ["format"],
    "keep",
  ],
  [
    "owner.ts",
    `// biome-ignore ${exhaustive}: tracked separately`,
    [exhaustive],
    "tracked separately",
  ],
] as const;

test(
  "the Biome reader counts one entry per rule per suppression, including repeated comments",
  async () => {
    const files = Object.fromEntries(
      forms.map(([name, text]) => [`packages/dispatch/${name}`, text])
    );
    const repository = await ratchetRepository(import.meta.url, scratch, files);
    const expected = forms.flatMap(([name, , rules, reason]) =>
      rules.map((rule) => ({
        rule,
        owner: rule === exhaustive ? "INFRA-7736" : null,
        key: JSON.stringify([`packages/dispatch/${name}`, rule, reason]),
      }))
    );
    expect(sorted(await biomeIgnore.read(repository.root))).toEqual(sorted(expected));
  },
  rowLimit("short")
);

const workspace = fileURLToPath(new URL("../../../..", import.meta.url));
const git = hostTool("git");

function sorted(entries: readonly RatchetEntry[] | null): string[] | null {
  return entries?.map(({ rule, owner, key }) => JSON.stringify([rule, owner, key])).sort() ?? null;
}

const json = '{   "x"  :  2  }\n';
const config = '{   "compilerOptions"  :  {}  }\n';
const graph = "query Foo { x   y }\n";
const markup = "<p>  text  </p>\n";
const css = "color   :red; }\n";
const all = "// biome-ignore-all format: keep\n";
const html = "<!-- biome-ignore format: keep -->\n";

// With each input below: bunx biome format --stdin-file-path=packages/dispatch/<name>.
// Biome 2.5.15 keeps the spacing in each suppressed JSON file; the controls become
// `{ "x": 2 }` or `{ "compilerOptions": {} }`. It expands the control GraphQL query
// to one selection per line, leaves both Vue inputs unchanged, and reports the
// HTML formatter disabled for both. CSS keeps `color   :red;` only with the comment.
const textForms = [
  ["probe.jsonc", all + json, json],
  ["probe.code-workspace", all + json, json],
  ["probe.code-snippets", all + json, json],
  ["probe.sublime-settings", all + json, json],
  ["tsconfig.json", all + config, config],
  ["probe.graphql", `# biome-ignore format: keep\n${graph}`, graph],
  ["probe.html", html + markup, markup],
  ["probe.vue", html + markup, markup],
  ["probe.css", `a { /* biome-ignore format: keep */\n${css}`, `a {\n${css}`],
] as const;

test(
  "tracked non-script files count directive text anywhere, and recognized formats allow NUL",
  async () => {
    const root = "packages/proof-editor";
    const repository = await ratchetRepository(import.meta.url, scratch, {
      ...Object.fromEntries(
        textForms.flatMap(([path, present, absent]) => [
          [`${root}/present/${path}`, present],
          [`${root}/absent/${path}`, absent],
        ])
      ),
      [`${root}/probe.zz`]: "// biome-ignore lint/x: y",
      [`${root}/data.json`]: '"biome-ignore format: keep"',
      [`${root}/binary.png`]: "// biome-ignore format: ignored\n\0",
      [`${root}/nul.jsonc`]: `${all}${json}\0`,
      [`${root}/deleted.ts`]: "// biome-ignore format: deleted",
      "elsewhere.ts": "// biome-ignore format: outside both packages",
    });
    repository.write({
      [`${root}/untracked.ts`]: "// biome-ignore format: untracked",
      [`${root}/deleted.ts`]: null,
    });
    const expected = [
      ...textForms.map(([path]) => [`${root}/present/${path}`, "format", "keep"]),
      [`${root}/probe.zz`, "lint/x", "y"],
      [`${root}/data.json`, "format", 'keep"'],
      [`${root}/nul.jsonc`, "format", "keep"],
    ].map(([path, rule, reason]) => ({
      rule,
      owner: null,
      key: JSON.stringify([path, rule, reason]),
    }));
    expect(sorted(await biomeIgnore.read(repository.root))).toEqual(sorted(expected));
  },
  rowLimit("short")
);

test("the Biome reader has no input where neither package directory exists", async () => {
  expect(await biomeIgnore.read(scratch("no-packages"))).toBeNull();
});

test(
  "the ratchets command refuses a parenthesized rule rather than missing rules after its colon",
  async () => {
    const actualReader = fileURLToPath(
      new URL("../../web/scripts/ratchets/readers/biome-ignore.ts", import.meta.url)
    );
    const path = "packages/dispatch/probe.test.ts";
    const accepted = `// biome-ignore ${exhaustive} format: keep\nconst a = 1;\n`;
    const repository = await ratchetRepository(import.meta.url, scratch, {
      [`${readersDirectory}/biome-ignore.ts`]: `export { default } from ${JSON.stringify(actualReader)};\n`,
      [path]: accepted,
    });
    const rejected = `biome-ignore ${exhaustive}(options["a:b"]) format: keep`;
    repository.write({ [path]: `export {};\n// ${rejected}\n` });
    await repository.git("add", path);
    const invalid = await repository.ratchets();
    expect([invalid.code, invalid.output.split("\n").at(-2)]).toEqual([
      2,
      `ratchets: the reader biome-ignore threw over the head: ${path}:2: unsupported parenthesized rule in ${rejected}`,
    ]);
    repository.write({ [path]: accepted });
    const valid = await repository.ratchets();
    expect(valid.code).toBe(0);
    expect(valid.stdout).toContain("| biome-ignore | format | none | 1 | 1 | same |");
    expect(valid.stdout).toContain(`| biome-ignore | ${exhaustive} | INFRA-7736 | 1 | 1 | same |`);
  },
  rowLimit("short", "short", "short", "short")
);

const scriptExtensions = {
  ".ts": true,
  ".tsx": true,
  ".mts": true,
  ".cts": true,
  ".js": true,
  ".jsx": true,
  ".mjs": true,
  ".cjs": true,
} satisfies Record<string, true>;
const textExtensions = {
  ".json": true,
  ".jsonc": true,
  ".code-workspace": true,
  ".code-snippets": true,
  ".sublime-settings": true,
  ".css": true,
  ".graphql": true,
  ".html": true,
  ".vue": true,
  ".svelte": true,
  ".astro": true,
  ".json5": true,
  ".md": true,
  ".yaml": true,
  ".toml": true,
} satisfies Record<string, true>;

function commentBodies(path: string, source: string): string[] {
  const parsed = ts.createSourceFile(path, source, ts.ScriptTarget.Latest);
  const comments = new Map<number, number>();
  const jsx: ts.Node[] = [];
  const pending: ts.Node[] = [parsed];
  for (const node of pending) {
    if (ts.isJsxText(node)) {
      jsx.push(node);
    } else {
      const children = node.getChildren(parsed);
      if (children.length > 0) {
        pending.push(...children);
      } else {
        for (const range of [
          ...(ts.getLeadingCommentRanges(source, node.pos) ?? []),
          ...(ts.getTrailingCommentRanges(source, node.end) ?? []),
        ]) {
          comments.set(range.pos, range.end);
        }
      }
    }
  }
  return [...comments].flatMap(([start, end]) =>
    jsx.some((node) => node.pos <= start && start < node.end) ? [] : [source.slice(start + 2, end)]
  );
}

const directive = /biome-ignore(?:-all|-start)?\s+([^:\r\n]+):\s*(.*)/u;

function directiveLines(chunk: string, script: boolean): string[] {
  const cleaned = chunk.replace(/\*\/.*|-->.*|\}\s*$/u, "");
  return script
    ? cleaned.split(/\r\n?|\n/u).map((line) => line.trim().replace(/^\*\s*/u, ""))
    : [cleaned];
}

function directiveReason(first: string, following: readonly string[]): string {
  const rest = [];
  for (const line of following) {
    if (directive.exec(line)?.index === 0) break;
    rest.push(line);
  }
  return [first, ...rest].join(" ").trim().replace(/\s+/gu, " ");
}

function chunkRecords(path: string, lines: readonly string[], script: boolean): RatchetEntry[] {
  const records: RatchetEntry[] = [];
  for (const [index, line] of lines.entries()) {
    const match = directive.exec(line);
    if (!match || (script && match.index !== 0)) continue;
    const reason = directiveReason(match[2], lines.slice(index + 1));
    for (const rule of match[1].trim().split(/\s+/u)) {
      records.push({
        rule,
        owner: rule === exhaustive ? "INFRA-7736" : null,
        key: JSON.stringify([path, rule, reason]),
      });
    }
  }
  return records;
}

// Start from full directive lines, rather than scanning from the directive word into its reason.
function referenceRecords(path: string, bytes: Buffer): RatchetEntry[] {
  const extension = extname(path);
  const script = Object.hasOwn(scriptExtensions, extension);
  if (!script && !Object.hasOwn(textExtensions, extension) && bytes.includes(0)) return [];
  const source = bytes.toString("utf8").replace(/^\uFEFF/u, "");
  if (!source.includes("biome-ignore")) return [];
  const chunks = script ? commentBodies(path, source) : source.split(/\r\n?|\n/u);
  return chunks.flatMap((chunk) => chunkRecords(path, directiveLines(chunk, script), script));
}

test(
  "the Biome reader matches the independent tracked-file inventory of both packages",
  async () => {
    if (!git) throw new Error("no git on PATH");
    const inventory = await runBounded({
      from: import.meta.url,
      argv: [git, "ls-files", "-z", "--cached", "--", "packages/dispatch", "packages/proof-editor"],
      bound: "short",
      cwd: workspace,
      env: { ...versionControlEnvironment(scratch("home")), PATH: process.env.PATH ?? "" },
    });
    expect(inventory.code).toBe(0);
    const paths = [...new Set(inventory.stdout.split("\0"))].filter(Boolean);
    const expected = paths.flatMap((path) => {
      const file = join(workspace, path);
      return existsSync(file) ? referenceRecords(path, readFileSync(file)) : [];
    });
    expect(expected.length).toBeGreaterThan(0);
    expect(sorted(await biomeIgnore.read(workspace))).toEqual(sorted(expected));
  },
  rowLimit("short")
);

test(
  "a NUL in a staged copy of a tracked TypeScript file does not hide its suppressions",
  async () => {
    const path = "packages/dispatch/e2e/__tests__/fixtures/row-callee-spellings.fixture.ts";
    const text = readFileSync(join(workspace, path), "utf8");
    const repository = await ratchetRepository(import.meta.url, scratch, { [path]: text });
    const expected = referenceRecords(path, Buffer.from(text));
    expect(expected.length).toBeGreaterThan(0);
    expect(sorted(await biomeIgnore.read(repository.root))).toEqual(sorted(expected));
    const withNul = `${text}\nexport const nul = "\0";\n`;
    repository.write({ [path]: withNul });
    await repository.git("add", path);
    expect(sorted(referenceRecords(path, Buffer.from(withNul)))).toEqual(sorted(expected));
    expect(sorted(await biomeIgnore.read(repository.root))).toEqual(sorted(expected));
  },
  rowLimit("short", "short")
);

const violations = ".dependency-cruiser-known-violations.json";
const cycles = ".dependency-cruiser-known-feature-cycles.json";

test("the known reader distinguishes no files from empty arrays", async () => {
  const root = scratch("known");
  expect(await knownViolations.read(root)).toBeNull();
  writeInto(root, { [violations]: "[]", [cycles]: "[]" });
  expect(await knownViolations.read(root)).toEqual([]);
});

test("the known reader's keys ignore owner, whitespace and nested object key order", async () => {
  const root = scratch("keys");
  writeInto(root, {
    [violations]:
      '[{"to":"b.ts","rule":{"severity":"error","name":"no-circular"},"from":"a.ts","cycle":[{"name":"b.ts","dependencyTypes":["local"]}],"owner":"INFRA-11"}]',
    [cycles]: '[{"to":"b","from":"a","owner":"INFRA-12"}]',
  });
  const first = await knownViolations.read(root);
  writeInto(root, {
    [violations]:
      '[\n { "owner": "INFRA-13", "cycle": [{"dependencyTypes":["local"],"name":"b.ts"}], "from":"a.ts", "rule":{"name":"no-circular","severity":"error"}, "to":"b.ts" }\n]',
    [cycles]: '[\n  {"owner":"INFRA-14","from":"a","to":"b"}\n]',
  });
  const second = await knownViolations.read(root);
  expect(first?.map(({ rule, owner }) => [rule, owner])).toEqual([
    ["no-circular", "INFRA-11"],
    ["no-feature-cycle", "INFRA-12"],
  ]);
  expect(second?.map(({ owner }) => owner)).toEqual(["INFRA-13", "INFRA-14"]);
  expect(first?.map(({ key }) => key)).toEqual(second?.map(({ key }) => key));
  expect(second?.map(({ key }) => JSON.parse(key))).toEqual([
    {
      cycle: [{ dependencyTypes: ["local"], name: "b.ts" }],
      from: "a.ts",
      rule: { name: "no-circular", severity: "error" },
      to: "b.ts",
    },
    { from: "a", to: "b" },
  ]);
});

for (const file of [violations, cycles]) {
  test(`the known reader names an unparsable ${file}`, async () => {
    const root = scratch("bad-json");
    writeInto(root, { [file]: "[" });
    await expect(knownViolations.read(root)).rejects.toThrow(file);
  });
}
