import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, realpathSync, symlinkSync, writeFileSync } from "node:fs";
import { delimiter, dirname, extname, join, posix } from "node:path";
import { fileURLToPath } from "node:url";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  versionControlEnvironment,
  versionControlIdentity,
} from "@legion/test-fixtures/version-control-environment";

import { cruiseArguments, cruiseRoots, DEPENDENCY_CRUISER } from "../../web/scripts/check-modules";
import { SCRIPT_EXTENSIONS } from "../../web/scripts/tree-files";
import { rowLimit, runBounded } from "./bounded-subprocess";

const repoRoot = fileURLToPath(new URL("../../../..", import.meta.url));
const web = "packages/dispatch/web/src";
const configName = ".dependency-cruiser.json";
const git = hostTool("git");
const scratch = temporaryDirectories("module-rules-");

const shell = "app-shell-on-top";
const privateFeature = "feature-private";
const shared = "shared-imports-no-feature";
const draws = "data-draws-nothing";
const reads = "shared-ui-reads-no-data";
const production = "production-imports-no-test";
const packageExit = "no-relative-package-exit";
const editorRule = "editor-stack-in-widget";
const circular = "no-circular";

interface ConfigRule {
  name: string;
  to: { path?: string | string[]; pathNot?: string | string[] };
}

function config(): { forbidden: ConfigRule[] } {
  return JSON.parse(readFileSync(join(repoRoot, configName), "utf8"));
}

interface Dependency {
  module: string;
  resolved: string;
  couldNotResolve?: boolean;
  dependencyTypes: string[];
  rules?: { name: string; severity: string }[];
}
interface CruiseModule {
  source: string;
  dependencies: Dependency[];
}

function relativeImport(from: string, to: string): string {
  const relative = posix.relative(posix.dirname(from), to);
  return relative.startsWith("../") ? relative : `./${relative}`;
}

function fixtureRepository() {
  if (git === null) throw new Error("no git on PATH");
  const gitPath = git;
  const root = realpathSync(scratch("repo"));
  const env = {
    PATH: `${dirname(gitPath)}${delimiter}${process.env.PATH ?? ""}`,
    TMPDIR: scratch("tmp"),
    ...versionControlEnvironment(scratch("home")),
    ...bunCacheOff,
    GIT_AUTHOR_NAME: versionControlIdentity.JJ_USER,
    GIT_AUTHOR_EMAIL: versionControlIdentity.JJ_EMAIL,
    GIT_COMMITTER_NAME: versionControlIdentity.JJ_USER,
    GIT_COMMITTER_EMAIL: versionControlIdentity.JJ_EMAIL,
  };
  const run = async (argv: string[]) => {
    const result = await runBounded({
      argv,
      cwd: root,
      env,
      from: import.meta.url,
      bound: "short",
    });
    if (result.code !== 0) {
      throw new Error(`${result.named} exited ${result.code}:\n${result.stderr}`);
    }
    return result.stdout;
  };
  const write = (path: string, text: string) => {
    const file = join(root, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, text);
  };
  return {
    root,
    git: (...args: string[]) => run([gitPath, ...args]),
    write,
    async stage(publicFiles: readonly string[] = [], paths: Record<string, string[]> = {}) {
      const fixtureConfig = config();
      const featureRule = fixtureConfig.forbidden.find(({ name }) => name === privateFeature);
      if (!Array.isArray(featureRule?.to.pathNot)) {
        throw new Error("feature-private must have a public-file list in to.pathNot");
      }
      featureRule.to.pathNot = [
        featureRule.to.pathNot[0],
        ...publicFiles.map((path) => `^${path.replaceAll(".", "\\.")}$`),
      ];
      write(configName, JSON.stringify(fixtureConfig));
      write(
        "packages/dispatch/tsconfig.json",
        JSON.stringify({ compilerOptions: { moduleResolution: "Bundler", paths } })
      );
      await run([gitPath, "init", "-q", "--template="]);
      await run([gitPath, "add", "-A"]);
    },
    async cruise(): Promise<CruiseModule[]> {
      const argv = cruiseArguments(await cruiseRoots(root));
      const json = JSON.parse(await run([process.execPath, DEPENDENCY_CRUISER, ...argv]));
      return json.modules;
    },
  };
}

function dependency(modules: readonly CruiseModule[], from: string, written: string): Dependency {
  const found = modules
    .find(({ source }) => source === from)
    ?.dependencies.find(({ module }) => module === written);
  if (!found) throw new Error(`no dependency ${from} → ${written}`);
  return found;
}

function ruleNames(edge: Dependency): string[] {
  return (edge.rules ?? []).map(({ name }) => name).sort();
}

const reverseAliases = [
  {
    rule: draws,
    from: `${web}/api/alias.ts`,
    written: "zz-dom",
    to: "node_modules/react-dom/index.js",
  },
  {
    rule: reads,
    from: `${web}/components/alias.ts`,
    written: "zz-rq",
    to: "node_modules/@tanstack/react-query/build/legacy/index.cjs",
  },
  {
    rule: editorRule,
    from: `${web}/features/a/alias.ts`,
    written: "zz-yjs",
    to: "node_modules/yjs/index.js",
  },
];

test("forbidden rule inventory has a plant for every configured rule and no other rule", () => {
  const covered = new Set([
    ...importRows.flatMap(({ rules }) => rules),
    ...reverseAliases.map(({ rule }) => rule),
    ...(cycles.length > 0 ? [circular] : []),
  ]);
  expect(
    config()
      .forbidden.map(({ name }) => name)
      .sort()
  ).toEqual([...covered].sort());
});

test("package rule inventory has a reverse-alias plant for every configured package rule", () => {
  const names = config()
    .forbidden.filter(({ to }) =>
      [to.path ?? []]
        .flat()
        .some(
          (path) =>
            path.includes("node_modules/") ||
            (path.startsWith("^") && !path.startsWith("^packages/"))
        )
    )
    .map(({ name }) => name);
  expect(names.sort()).toEqual(reverseAliases.map(({ rule }) => rule).sort());
});

test(
  "app shell file inventory refuses imports of every tracked top-level file",
  async () => {
    const fixture = fixtureRepository();
    const names = (await fixture.git("-C", repoRoot, "ls-files", "-z", "--cached", "--", web))
      .split("\0")
      .filter((path) => posix.dirname(path) === web);
    expect(names.length).toBeGreaterThan(0);
    const importer = `${web}/components/zz-shell.ts`;
    const imports = names.map((path) => {
      const extension = extname(path);
      const script = Object.hasOwn(SCRIPT_EXTENSIONS, extension);
      fixture.write(path, script ? "export {};" : readFileSync(join(repoRoot, path), "utf8"));
      const written = relativeImport(importer, path);
      return script || extension === ".css" ? written : `${written}?raw`;
    });
    fixture.write(importer, imports.map((name) => `import ${JSON.stringify(name)};`).join("\n"));
    await fixture.stage();
    const modules = await fixture.cruise();
    const missing = imports.filter(
      (name) => !ruleNames(dependency(modules, importer, name)).includes(shell)
    );
    expect(missing).toEqual([]);
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "shared directory inventory refuses feature imports in every shared directory",
  async () => {
    const fixture = fixtureRepository();
    const dirs = [
      ...new Set(
        (await fixture.git("-C", repoRoot, "ls-files", "-z", "--cached", "--", web))
          .split("\0")
          .map((path) => path.slice(web.length + 1).split("/"))
          .filter(([dir, file]) => dir && file && !["features", "__tests__"].includes(dir))
          .map(([dir]) => `${web}/${dir}`)
      ),
    ];
    expect(dirs.length).toBeGreaterThan(0);
    const target = `${web}/features/a/value.ts`;
    fixture.write(target, "export {};");
    for (const dir of dirs)
      fixture.write(`${dir}/zz-inventory.ts`, 'import "../features/a/value";');
    await fixture.stage();
    const modules = await fixture.cruise();
    expect(
      dirs.map((dir) => [
        dir,
        ruleNames(dependency(modules, `${dir}/zz-inventory.ts`, "../features/a/value")),
      ])
    ).toEqual(dirs.map((dir) => [dir, [shared]]));
  },
  rowLimit("short", "short", "short", "short")
);

interface ImportRow {
  from: string;
  to: string;
  rules: readonly string[];
  written?: string;
  statement?: string;
  kind?: string;
}

const editor = "packages/proof-editor";
const dispatch = "packages/dispatch";
const testTargets = [
  "sample.test.ts",
  "sample.spec.ts",
  "sample.e2e.ts",
  "sample-fixture.ts",
  "sample.coverage.ts",
  "__tests__/x.ts",
  "__tests__/fixtures/x.ts",
  "fixtures/x.ts",
  "__fixtures__/x.ts",
  "testdata/x.ts",
  "__tests__/x.d.ts",
  "fixtures/x.json",
];
const testImporters = testTargets.slice(0, -2);
const writes = "features/writes";
const publicFiles = [
  `${web}/features/b/public.ts`,
  `${web}/${writes}/keyed-write.ts`,
  `${web}/${writes}/LandedWithoutAnswer.tsx`,
  `${web}/${writes}/StopTrying.tsx`,
];
const featurePage = "features/a/AgentsPage.tsx";
const featureValue = "features/a/value.ts";
const reactDOM = "node_modules/react-dom";
const reactQuery = "node_modules/@tanstack/react-query";
const reactQueryEntry = `${reactQuery}/build/legacy/index.cjs`;
const reactDOMTypes = "node_modules/@types/react-dom";
const envoy = "packages/envoy/x.json";
/** One module of each editor-stack family, by the name an import writes, and where it resolves. */
const editorStack: Readonly<Record<string, string>> = {
  "prosemirror-model": "node_modules/prosemirror-model/index.js",
  yjs: "node_modules/yjs/index.js",
  "y-prosemirror": "node_modules/y-prosemirror/index.js",
  "y-protocols/awareness": "node_modules/y-protocols/awareness.js",
  "@milkdown/core": "node_modules/@milkdown/core/index.js",
  "@hocuspocus/provider": "node_modules/@hocuspocus/provider/index.js",
};
const editorTypes = "node_modules/@types/prosemirror-zz";
const cipher = "packages/cipher-client/src/x.ts";

const webImports: readonly (readonly [string, string, string?])[] = [
  ["features/a/shell.ts", "app.tsx", shell],
  ["features/a/live.ts", "features/b/private.ts", privateFeature],
  ["components/shared.ts", featureValue, shared],
  ["hooks/shared.ts", featureValue, shared],
  ["zz-new/probe.ts", featureValue, shared],
  ["upstream/probe.ts", featureValue, shared],
  ["node_modules_report/probe.ts", featureValue, shared],
  ["features/a/logic/drawing.ts", "components/render.tsx", draws],
  ["features/a/logic/drawing.ts", "theme/colors.ts", draws],
  ["features/a/logic/drawing.ts", "features/a/ui/view.tsx", draws],
  ["features/a/logic/drawing.ts", "features/a/ui/nested/panel.tsx", draws],
  ["features/a/logic/drawing.ts", "ui/render.tsx", draws],
  [`${writes}/draw.ts`, `${writes}/WritePage.tsx`, draws],
  ["features/a/logic/drawing.ts", "features/a/DraftPage.ts", draws],
  ["components/data.ts", "api/client.ts", reads],
  ["theme/data.ts", "hooks/useIsHuman.ts", reads],
  ["components/data.ts", "hooks/useSending.ts", reads],
  ["features/a/ui/data.ts", "features/a/logic/query.ts", reads],
  ["features/a/ui/data.ts", "logic/query.ts", reads],
  ["features/a/ui/data.ts", `${writes}/keyed-write.ts`, reads],
  ["features/a/ui/data.ts", featurePage, reads],
  ["components/answers.tsx", `${writes}/LandedWithoutAnswer.tsx`, shared],
  ["components/answers.tsx", `${writes}/StopTrying.tsx`, shared],
  ["features/a/ui/data.ts", `${writes}/LandedWithoutAnswer.tsx`],
  ["features/a/ui/data.ts", `${writes}/StopTrying.tsx`],
  ["main.tsx", "app.tsx"],
  ["components/shell.test.ts", "app.tsx"],
  ["features/a/x.ts", "features/a/y.ts"],
  ["features/a/live.ts", "features/b/public.ts"],
  ["__tests__/view.ts", featurePage],
  [`${writes}/sub/x.ts`, "components/render.tsx"],
  [`${writes}/X.tsx`, "components/render.tsx"],
  ["components/data.ts", "api/paths.ts"],
  ["components/data.ts", "api/types.ts"],
];

const importRows: ImportRow[] = [
  ...webImports.map(([from, to, rule]) => ({
    from: `${web}/${from}`,
    to: `${web}/${to}`,
    rules: rule ? [rule] : [],
  })),
  { from: `${web}/api/dom.ts`, to: `${reactDOM}/index.js`, written: "react-dom", rules: [draws] },
  {
    from: `${web}/api/dom.ts`,
    to: `${reactDOM}/client.js`,
    written: "react-dom/client",
    rules: [draws],
  },
  {
    from: `${web}/api/dom.ts`,
    to: `${reactDOMTypes}/experimental.d.ts`,
    written: "react-dom/experimental",
    rules: [draws],
  },
  {
    from: `${web}/features/a/ui/data.ts`,
    to: reactQueryEntry,
    written: "@tanstack/react-query",
    rules: [reads],
  },
  ...Object.entries(editorStack).flatMap(([written, to]): ImportRow[] => [
    { from: `${web}/features/a/editor-use.ts`, to, written, rules: [editorRule] },
    { from: `${web}/features/a/editor-use.test.ts`, to, written, rules: [editorRule] },
    { from: `${web}/features/doc/editor.ts`, to, written, rules: [] },
    { from: `${editor}/src/editor-use.ts`, to, written, rules: [] },
  ]),
  {
    from: `${web}/features/a/editor-use.ts`,
    to: `${editorTypes}/index.d.ts`,
    written: "prosemirror-zz",
    statement: "import type { P } from",
    kind: "type-only",
    rules: [editorRule],
  },
  { from: `${web}/package-exit.ts`, to: envoy, rules: [packageExit] },
  { from: `${dispatch}/e2e/x.ts`, to: cipher, rules: [packageExit] },
  { from: `${dispatch}/scripts/x.ts`, to: cipher, rules: [packageExit] },
  { from: `${editor}/src/x.ts`, to: `${dispatch}/x.ts`, rules: [packageExit] },
  {
    from: `${web}/features/a/contracts.ts`,
    to: "packages/contracts/index.js",
    written: "@legion/contracts",
    rules: [],
  },
  ...[web, `${editor}/src`].flatMap((root) =>
    testTargets.map(
      (path): ImportRow => ({
        from: `${root}/production.ts`,
        to: `${root}/${path}`,
        rules: [production],
        ...(path.endsWith(".d.ts")
          ? { statement: "import type { P } from", kind: "type-only" }
          : {}),
      })
    )
  ),
  // Each spelling must exempt an importer from the rules that would reject its production twin.
  ...testImporters.flatMap((name): ImportRow[] => [
    { from: `${web}/features/a/${name}`, to: `${web}/app.tsx`, rules: [] },
    { from: `${web}/features/a/${name}`, to: `${web}/features/b/private.ts`, rules: [] },
    { from: `${web}/features/a/${name}`, to: `${web}/__tests__/x.ts`, rules: [] },
    { from: `${web}/features/a/${name}`, to: envoy, rules: [] },
    { from: `${web}/api/${name}`, to: `${web}/${featureValue}`, rules: [] },
    {
      from: `${web}/api/${name}`,
      to: `${reactDOM}/client.js`,
      written: "react-dom/client",
      rules: [],
    },
    { from: `${web}/components/${name}`, to: `${web}/api/client.ts`, rules: [] },
  ]),
];

const cycles = [
  [`${web}/type-cycle`, "type"],
  [`${dispatch}/e2e/__tests__/fixtures/type-cycle`, "type"],
  [`${editor}/src/type-cycle`, "type"],
  [`${editor}/upstream/type-cycle`, "type"],
  [`${web}/upstream/cycle`, "static"],
  [`${web}/node_modules_report/cycle`, "static"],
  [`${dispatch}/scripts/cycle`, "static"],
  [`${web}/dynamic-cycle`, "dynamic"],
] as const;

const npmFiles = {
  [`${reactDOM}/package.json`]: JSON.stringify({ name: "react-dom", main: "index.js" }),
  [`${reactDOM}/index.js`]: "module.exports = {};",
  [`${reactDOM}/client.js`]: "module.exports = {};",
  [`${reactDOMTypes}/package.json`]: JSON.stringify({
    name: "@types/react-dom",
    types: "index.d.ts",
  }),
  [`${reactDOMTypes}/index.d.ts`]: "export {};",
  [`${reactDOMTypes}/experimental.d.ts`]: "export type Experimental = string;",
  [`${reactQuery}/package.json`]: JSON.stringify({
    name: "@tanstack/react-query",
    main: "build/legacy/index.cjs",
  }),
  [reactQueryEntry]: "exports.useQuery = () => undefined;",
  ...Object.fromEntries(
    Object.values(editorStack).flatMap((path) => {
      const name = path
        .split("/")
        .slice(1, path.includes("/@") ? 3 : 2)
        .join("/");
      const directory = `node_modules/${name}`;
      return [
        [`${directory}/package.json`, JSON.stringify({ name, main: "index.js" })],
        [path, "module.exports = {};"],
      ];
    })
  ),
  [`${editorTypes}/package.json`]: JSON.stringify({
    name: "@types/prosemirror-zz",
    types: "index.d.ts",
  }),
};

function expectImport(modules: readonly CruiseModule[], row: ImportRow): void {
  const written = row.written ?? relativeImport(row.from, row.to);
  const edge = dependency(modules, row.from, written);
  const context = `${row.from} → ${written}`;
  expect(edge.couldNotResolve, context).not.toBe(true);
  expect(edge.resolved, context).toBe(row.to);
  expect(ruleNames(edge), context).toEqual([...row.rules].sort());
  if (row.kind) expect(edge.dependencyTypes, context).toContain(row.kind);
}

function plantImports(files: Map<string, string>): void {
  for (const row of importRows) {
    const written = row.written ?? relativeImport(row.from, row.to);
    if (!files.has(row.to)) {
      files.set(row.to, row.to.endsWith(".json") ? "{}" : "export type P = string;\n");
    }
    const text = `${row.statement ?? "import"} ${JSON.stringify(written)};\n`;
    files.set(row.from, (files.get(row.from) ?? "") + text);
  }
}

function plantCycles(files: Map<string, string>): void {
  for (const [path, kind] of cycles) {
    const first =
      kind === "type"
        ? 'import type { P as Peer } from "./b"; export type P = [Peer?];'
        : kind === "dynamic"
          ? 'export const load = () => import("./b");'
          : 'import "./b";';
    const second =
      kind === "type"
        ? 'import type { P as Peer } from "./a"; export type P = [Peer?];'
        : 'import "./a";';
    files.set(`${path}/a.ts`, first);
    files.set(`${path}/b.ts`, second);
  }
}

function expectCycles(modules: readonly CruiseModule[]): void {
  for (const [path, kind] of cycles) {
    const first = dependency(modules, `${path}/a.ts`, "./b");
    const second = dependency(modules, `${path}/b.ts`, "./a");
    const rules = [...new Set([...ruleNames(first), ...ruleNames(second)])];
    expect(rules, path).toEqual([circular]);
    if (kind === "type") expect(first.dependencyTypes, path).toContain("type-only");
    if (kind === "dynamic") expect(first.dependencyTypes, path).toContain("dynamic-import");
  }
}

test(
  "module rules check each import and cover test kinds and cycles throughout both packages",
  async () => {
    const fixture = fixtureRepository();
    const files = new Map<string, string>(Object.entries(npmFiles));
    plantImports(files);
    plantCycles(files);
    const ambient = `${web}/features/a/ambient.d.ts`;
    const doc = `${web}/features/a/doc.js`;
    const testProbe = `${web}/__tests__/zz-probe.ts`;
    const written = "../../__tests__/zz-probe";
    files.set(
      ambient,
      `declare module "zz-amb" { import type { P } from "${written}"; export type Probe = P; }`
    );
    files.set(doc, `/** @import { P } from "${written}" */`);
    files.set(testProbe, "export type P = string;");
    files.set(`${web}/main.tsx`, `${files.get(`${web}/main.tsx`)}import "./styles.css";`);
    files.set(`${web}/styles.css`, '@import "./other.css";');
    files.set(`${web}/other.css`, "body {}");
    files.set("packages/contracts/index.js", "module.exports = {};");
    files.set(
      "packages/contracts/package.json",
      JSON.stringify({ name: "@legion/contracts", main: "index.js" })
    );
    for (const [path, content] of files) fixture.write(path, content);
    const scope = join(fixture.root, "node_modules/@legion");
    mkdirSync(scope, { recursive: true });
    symlinkSync("../../packages/contracts", join(scope, "contracts"), "dir");
    await fixture.stage(publicFiles);

    const modules = await fixture.cruise();
    for (const row of importRows) expectImport(modules, row);
    expectImport(modules, {
      from: ambient,
      to: testProbe,
      written,
      rules: [production],
      kind: "type-only",
    });
    expectImport(modules, {
      from: doc,
      to: testProbe,
      written,
      rules: [production],
      kind: "jsdoc-import-tag",
    });
    expect(modules.find(({ source }) => source === `${web}/styles.css`)?.dependencies).toEqual([]);
    expectCycles(modules);
  },
  rowLimit("short", "short", "short")
);

test(
  "a paths alias into a banned package still breaks the rule on its resolved path",
  async () => {
    const fixture = fixtureRepository();
    for (const [path, text] of Object.entries(npmFiles)) fixture.write(path, text);
    const paths: Record<string, string[]> = {};
    for (const { from, written, to } of reverseAliases) {
      fixture.write(from, `import ${JSON.stringify(written)};`);
      paths[written] = [`../../${to}`];
    }
    await fixture.stage([], paths);
    const modules = await fixture.cruise();
    for (const { rule, ...edge } of reverseAliases) {
      expectImport(modules, { ...edge, rules: [rule], kind: "aliased" });
    }
  },
  rowLimit("short", "short", "short")
);

test(
  "unimported declaration output and an unstaged new file do not become roots",
  async () => {
    const fixture = fixtureRepository();
    const from = `${web}/components/first.ts`;
    const target = `${web}/${featureValue}`;
    const written = relativeImport(from, target);
    fixture.write(from, `import ${JSON.stringify(written)};`);
    fixture.write(target, "export {};");
    await fixture.stage();
    const before = await fixture.cruise();
    expectImport(before, {
      from,
      to: target,
      written,
      rules: [shared],
    });

    const emit = `${dispatch}/.tsbuild/app`;
    fixture.write(`${emit}/a.d.ts`, 'import type { B } from "./b"; export type A = B;');
    fixture.write(`${emit}/b.d.ts`, 'import type { A } from "./a"; export type B = A;');
    const added = `${web}/components/added.ts`;
    fixture.write(added, `import ${JSON.stringify(written)};`);
    expect(await fixture.cruise()).toEqual(before);

    await fixture.git("add", "--", added);
    const after = await fixture.cruise();
    expectImport(after, {
      from: added,
      to: target,
      written,
      rules: [shared],
    });
    expect(after.filter(({ source }) => source.startsWith(`${emit}/`))).toEqual([]);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test(
  "a tracked root reaches an untracked importer and removing the import removes its breach",
  async () => {
    const fixture = fixtureRepository();
    const root = `${web}/components/zz-a.ts`;
    const untracked = `${web}/components/zz-b.ts`;
    const target = `${web}/features/agents/AgentsPage.tsx`;
    fixture.write(root, 'import "./zz-b";');
    fixture.write(target, "export {};");
    await fixture.stage();
    fixture.write(untracked, 'import "../features/agents/AgentsPage";');
    const reached = await fixture.cruise();
    expectImport(reached, {
      from: untracked,
      to: target,
      written: "../features/agents/AgentsPage",
      rules: [shared, reads],
    });

    fixture.write(root, "export {};");
    const noLongerReached = await fixture.cruise();
    expect(noLongerReached.map(({ source }) => source)).not.toContain(untracked);
    expect(noLongerReached.flatMap(({ dependencies }) => dependencies.flatMap(ruleNames))).toEqual(
      []
    );
  },
  rowLimit("short", "short", "short", "short")
);
