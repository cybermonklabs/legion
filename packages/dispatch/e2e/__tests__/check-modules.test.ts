import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, rmSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  BIOME,
  type Breach,
  checkModules,
  collectBreaches,
  cruiseArguments,
} from "../../web/scripts/check-modules";
import { FEATURE_CYCLES_FILE, MODULE_VIOLATIONS_FILE } from "../../web/scripts/known-files";
import { rowLimit } from "./bounded-subprocess";
import { configName, features, fixtureRepository, repoRoot, web } from "./check-modules-fixture";

const scratch = temporaryDirectories("check-modules-");
const placeholder = "export const value = 1;\n";
const anchor = `${web}/zz-ab.ts`;
const owner = "INFRA-1";
const sharedRule = "shared-imports-no-feature";
const cycleRule = "no-circular";
const featureRule = "no-feature-cycle";
const publicRule = "feature-private";
const dataRule = "data-draws-nothing";
const uiRule = "shared-ui-reads-no-data";
const registry = "tools/moves/registry";
const publicFile = (path: string) => `^${features}/${path}$`;
const owned = (breach: Breach) => ({ ...breach, owner });

// Each capture below runs Bun on dependency-cruiser 18.9.0 with:
// --config .dependency-cruiser.json --exclude '^$' --output-type json <tracked script files>
// The working directory is the fixture tree constructed beside the capture.
// Each stage accounts for two bounded children (git init and git add). A gate that refuses
// before the cruise or reuses a capture adds no bounded child unless it runs Biome.
test(
  "passes exactly the tracked script roots; refuses a staged glob before running",
  async () => {
    const f = fixtureRepository(scratch);
    const glob = `${web}/zz[ab].ts`;
    f.configure();
    f.write(glob, placeholder);
    f.write(`${web}/notes.md`, "not a script");
    f.write("packages/proof-editor/src/a.mts", placeholder);
    await f.stage();
    f.write(`${web}/zza.ts`, placeholder);
    const refused = await f.gate();
    expect(refused.status).toBe(2);
    expect(refused.text).toContain(glob);
    expect(refused.calls).toEqual([]);

    await f.git("mv", "--", glob, anchor);
    const clean = await f.gate(); // Capture over the two staged scripts, with no dependencies.
    expect(clean.status).toBe(0);
    expect(clean.calls).toEqual([
      [
        "--config",
        configName,
        "--exclude",
        "^$",
        "--output-type",
        "json",
        anchor,
        "packages/proof-editor/src/a.mts",
      ],
    ]);
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "refuses non-file Git modes and disk entries before running; skips a deleted root",
  async () => {
    const f = fixtureRepository(scratch);
    const link = `${web}/zz.ts`;
    const vendor = `${web}/vendor.ts`;
    f.configure();
    f.write(`${web}/api/alive.ts`, placeholder);
    await f.stage();
    await f.git("commit", "-qm", "base");
    const base = await f.git("rev-parse", "HEAD");
    symlinkSync("api", join(f.root, link));
    await f.git("add", "--", link);
    let refused = await f.gate();
    expect(refused.status).toBe(2);
    expect(refused.text).toContain(`${link} (index mode 120000)`);
    expect(refused.calls).toEqual([]);

    await f.git("rm", "-f", "--", link);
    f.write(`${vendor}/untracked.ts`, placeholder);
    await f.git("update-index", "--add", "--cacheinfo", `160000,${base},${vendor}`);
    refused = await f.gate();
    expect(refused.status).toBe(2);
    expect(refused.text).toContain(`${vendor} (index mode 160000)`);
    expect(refused.calls).toEqual([]);
    await f.git("update-index", "--force-remove", "--", vendor);

    f.write(link, placeholder);
    await f.git("add", "--", link);
    const graph = await f.capture(); // Both regular files, before changing one to executable.
    const regular = await f.gate({}, graph);
    expect(regular.status).toBe(0);
    expect(regular.calls[0]).toContain(link);
    chmodSync(join(f.root, link), 0o755);
    await f.git("update-index", "--chmod=+x", "--", link);
    expect(await f.git("ls-files", "-s", "--", link)).toStartWith("100755 ");
    const executable = await f.gate({}, graph);
    expect(executable.status).toBe(0);
    expect(executable.calls[0]).toContain(link);
    await f.git("update-index", "--chmod=-x", "--", link);

    rmSync(join(f.root, link));
    f.write(`${link}/a.ts`, placeholder);
    refused = await f.gate();
    expect(refused.status).toBe(2);
    expect(refused.text).toContain(`${link} (not a regular file on disk)`);
    expect(refused.calls).toEqual([]);
    rmSync(join(f.root, link), { recursive: true });
    symlinkSync("api", join(f.root, link));
    refused = await f.gate();
    expect(refused.status).toBe(2);
    expect(refused.text).toContain(`${link} (not a regular file on disk)`);
    expect(refused.calls).toEqual([]);
    expect(await f.git("ls-files", "-s", "--", link)).toStartWith("100644 ");

    rmSync(join(f.root, link));
    const deleted = await f.gate(); // Only api/alive.ts remains on disk.
    expect(deleted.status).toBe(0);
    expect(deleted.calls).toEqual([cruiseArguments([`${web}/api/alive.ts`])]);
  },
  rowLimit(
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short"
  )
);

test(
  "each rule of one dependency needs its own entry; each rotation matches the cycle",
  async () => {
    const f = fixtureRepository(scratch);
    const a = `${web}/api/a.ts`;
    const b = `${features}/b/b.ts`;
    f.configure();
    f.write(a, f.import(a, b));
    f.write(b, f.import(b, a));
    await f.stage();
    const result = await f.capture(); // An api → feature → api cycle.
    const breaches = collectBreaches(result, f.rules());
    const shared = breaches.modules.filter(({ rule }) => rule.name === sharedRule);
    const circles = breaches.modules.filter(({ rule }) => rule.name === cycleRule);
    expect(shared.map(({ from, to }) => [from, to])).toEqual([[a, b]]);
    expect(circles.map(({ from, to }) => [from, to]).sort()).toEqual([
      [a, b],
      [b, a],
    ]);
    expect(circles[0]?.cycle).toHaveLength(2);
    f.known([...shared, ...circles.slice(0, 1)].map(owned));
    expect((await f.gate({}, result)).status).toBe(0);
    f.known(circles.slice(0, 1).map(owned));
    const missingShared = await f.gate({}, result);
    expect(missingShared.status).toBe(1);
    expect(missingShared.text).toContain(`new ${sharedRule}: ${a} -> ${b}`);
    f.known(shared.map(owned));
    const missingCycle = await f.gate({}, result);
    expect(missingCycle.status).toBe(1);
    expect(missingCycle.text).toContain(`new ${cycleRule}: ${a} -> ${b}`);
  },
  rowLimit("short", "short", "short")
);

test(
  "a reversed cycle and a cycle with different members are new, and the old ring is stale",
  async () => {
    const f = fixtureRepository(scratch);
    const [a, b, c, d] = ["a", "b", "c", "d"].map((name) => `packages/proof-editor/src/${name}.ts`);
    const ring = (nodes: string[]) => {
      for (const [i, node] of nodes.entries())
        f.write(node, f.import(node, nodes[(i + 1) % nodes.length]));
    };
    f.configure();
    f.write(d, placeholder);
    ring([a, b, c]);
    await f.stage();
    const before = collectBreaches(await f.capture(), f.rules()).modules; // a → b → c → a.
    expect(before).toHaveLength(3);
    f.known(before.slice(0, 1).map(owned));
    ring([a, c, b]);
    const reversed = await f.gate(); // a → c → b → a.
    expect(reversed.status).toBe(1);
    expect(reversed.text).toContain(`new ${cycleRule}: ${a} -> ${c}`);
    expect(reversed.text).toContain(`stale ${cycleRule}:`);
    f.write(c, placeholder);
    ring([a, b, d]);
    const changed = await f.gate(); // a → b → d → a.
    expect(changed.status).toBe(1);
    expect(changed.text).toContain(`new ${cycleRule}: ${b} -> ${d}`);
    expect(changed.text).toContain(`stale ${cycleRule}:`);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "finds a new ring on the same members even when dependency-cruiser's summary is unchanged",
  async () => {
    const f = fixtureRepository(scratch);
    const path = (name: string) => `packages/proof-editor/src/${name}.ts`;
    const edges = { a: "df", b: "e", c: "af", d: "c", e: "a", f: "b" };
    f.configure();
    for (const [from, targets] of Object.entries(edges)) {
      f.write(path(from), Array.from(targets, (to) => f.import(path(from), path(to))).join(""));
    }
    await f.stage();
    const before = await f.capture(); // A six-module graph whose summary keeps one cycle.
    const baseline = before.summary.violations;
    expect(baseline?.length).toBeGreaterThan(0);
    f.known(baseline?.map(owned));
    expect((await f.gate({}, before)).status).toBe(0);
    f.write(path("e"), f.import(path("e"), path("a")) + f.import(path("e"), path("d")));
    const after = await f.capture(); // Same six modules, with e → d added.
    expect(after.summary.violations).toEqual(baseline);
    const found = await f.gate({}, after);
    expect(found.status).toBe(1);
    expect(found.text).toContain(`new ${cycleRule}:`);
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "a production import of a test target breaks the file rule without adding a feature edge",
  async () => {
    const f = fixtureRepository(scratch);
    const a = `${features}/a/live.ts`;
    const b = `${features}/b/live.ts`;
    const testFile = `${features}/b/helper.test.ts`;
    const publicPath = `${features}/a/public.ts`;
    f.configure([publicFile("a/public\\.ts")]);
    f.write(a, f.import(a, testFile));
    f.write(b, f.import(b, publicPath));
    f.write(testFile, placeholder);
    f.write(publicPath, placeholder);
    await f.stage();
    const graph = await f.capture(); // a → b test target, b → a public target.
    const found = await f.gate({}, graph);
    expect(found.status).toBe(1);
    expect(found.text).toContain(`new production-imports-no-test: ${a} -> ${testFile}`);
    expect(found.text).not.toContain(`new ${featureRule}:`);
    expect(found.text).toContain("0 feature-directory edges inside a cycle");

    const rules = f.rules();
    const production = rules.find(({ name }) => name === "production-imports-no-test");
    if (!production?.to) throw new Error("fixture needs a production-imports-no-test target");
    production.to.path = "\\.spec\\.ts$";
    expect(collectBreaches(graph, rules).featureCycles).toEqual([
      { from: "a", to: "b" },
      { from: "b", to: "a" },
    ]);
    production.to.path = ["\\.spec\\.ts$"];
    expect(() => collectBreaches(graph, rules)).toThrow(
      "production-imports-no-test must have one string in to.path"
    );
    expect(() =>
      collectBreaches(
        graph,
        rules.filter((rule) => rule !== production)
      )
    ).toThrow("production-imports-no-test must have one string in to.path");
  },
  rowLimit("short", "short", "short")
);

test(
  "feature names include tracked and on-disk directories, even when nothing is cruised in them",
  async () => {
    const f = fixtureRepository(scratch);
    const bad = `${features}/a.b/zz.ts`;
    const aDash = `${features}/a-b/private.ts`;
    const other = `${features}/other/private.ts`;
    f.configure();
    f.write(bad, f.import(bad, aDash) + f.import(bad, other));
    for (const path of [
      aDash,
      other,
      ...["fooBar", "foo_bar", "__tests__"].map((name) => `${features}/${name}/zz.ts`),
    ]) {
      f.write(path, placeholder);
    }
    await f.stage();
    mkdirSync(join(f.root, features, "c.d"));
    f.write(`${features}/e.f/README.md`, "nothing to cruise");
    const result = await f.capture(); // Imports from a.b to a-b and to other.
    const privateBreaches = collectBreaches(result, f.rules()).modules.filter(
      ({ rule }) => rule.name === publicRule
    );
    expect(privateBreaches.map(({ from, to }) => [from, to])).toEqual([[bad, other]]);
    const found = await f.gate({}, result);
    expect(found.status).toBe(1);
    for (const name of ["a.b", "c.d", "e.f"])
      expect(found.text).toContain(`invalid feature directory: ${name}`);
    for (const name of ["fooBar", "foo_bar", "__tests__"])
      expect(found.text).not.toContain(`invalid feature directory: ${name}`);
  },
  rowLimit("short", "short", "short")
);

test(
  "checks written package names and reverse aliases, counting a resolved and written hit once",
  async () => {
    const f = fixtureRepository(scratch);
    const api = `${web}/api/live.ts`;
    const component = `${web}/components/live.ts`;
    f.configure([], {
      "react-dom": ["web/src/zz-target.ts"],
      "@tanstack/react-query": ["web/src/api/paths.ts"],
      "zz-dom": ["../../node_modules/react-dom/client.js"],
    });
    f.write(api, 'import "react-dom";\nimport "react-dom/client";\nimport "zz-dom";\n');
    f.write(component, 'import "@tanstack/react-query";\n');
    f.write(`${web}/zz-target.ts`, placeholder);
    f.write(`${web}/api/paths.ts`, placeholder);
    f.write(`${web}/api/test.test.ts`, 'import "react-dom";\n');
    f.write("node_modules/react-dom/package.json", '{"name":"react-dom","version":"1.0.0"}');
    f.write("node_modules/react-dom/client.js", "module.exports = {};\n");
    await f.stage();
    const result = await f.capture(); // Three API imports, the aliased UI import, and one API test import.
    const breaches = collectBreaches(result, f.rules()).modules;
    expect(
      breaches
        .filter(({ rule }) => rule.name === dataRule)
        .map(({ unresolvedTo }) => unresolvedTo)
        .sort()
    ).toEqual(["react-dom", "react-dom/client", "zz-dom"]);
    const uiBreaches = breaches.filter(({ rule }) => rule.name === uiRule);
    expect(uiBreaches.map(({ from, to }) => [from, to])).toEqual([
      [component, `${web}/api/paths.ts`],
    ]);
    f.known(breaches.map(owned));
    expect((await f.gate({}, result)).status).toBe(0);
    f.known(breaches.filter(({ rule }) => rule.name !== uiRule).map(owned));
    const missing = await f.gate({}, result);
    expect(missing.status).toBe(1);
    expect(missing.text).toContain(`new ${uiRule}: ${component} -> ${web}/api/paths.ts`);
    f.known(breaches.map(owned));
    f.write(component, placeholder);
    const stale = await f.gate(); // Same API imports, no UI import.
    expect(stale.status).toBe(1);
    expect(stale.text).toContain(`stale ${uiRule}: ${component} -> ${web}/api/paths.ts`);
    expect(stale.text).toContain("--prune");
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "keys an npm import by its written name, so a version move keeps its known entry",
  async () => {
    const f = fixtureRepository(scratch);
    const component = `${web}/components/live.ts`;
    const link = join(f.root, "node_modules/@tanstack/react-query");
    // Bun installs a package under node_modules/.bun/<name>@<version>+<peer hash>/ and links it.
    const install = (version: string) => {
      const store = `.bun/@tanstack+react-query@${version}/node_modules/@tanstack/react-query`;
      f.write(`node_modules/${store}/package.json`, '{"name":"@tanstack/react-query"}');
      f.write(`node_modules/${store}/index.js`, "module.exports = {};\n");
      rmSync(link, { force: true });
      mkdirSync(join(f.root, "node_modules/@tanstack"), { recursive: true });
      symlinkSync(`../${store}`, link, "dir");
    };
    f.configure();
    f.write(component, 'import "@tanstack/react-query";\n');
    install("1.0.0+0f58469d");
    await f.stage();
    const before = await f.capture(); // The UI import, resolved under @1.0.0.
    const breaches = collectBreaches(before, f.rules()).modules;
    expect(breaches.map(({ rule }) => rule.name)).toEqual([uiRule]);
    f.known(breaches.map(owned));
    install("2.0.0+9a1c22e7");
    const moved = await f.gate(); // The same import, resolved under @2.0.0.
    expect(moved.lines).toContain(`${uiRule}: 1 entries, 0 new, 0 stale`);
    expect(moved.status).toBe(0);
    expect(breaches.map(({ to }) => to)).toEqual(["@tanstack/react-query"]);
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "dependency-cruiser accepts the committed baseline without owners and an empty baseline",
  async () => {
    const f = fixtureRepository(scratch);
    f.configure();
    f.write(anchor, placeholder);
    await f.stage();
    const entries: { owner: string }[] = JSON.parse(
      readFileSync(join(repoRoot, MODULE_VIOLATIONS_FILE), "utf8")
    );
    for (const baseline of [entries.map(({ owner: _owner, ...entry }) => entry), []]) {
      f.write("baseline.json", JSON.stringify(baseline));
      const result = await f.cruise([
        "--ignore-known",
        "baseline.json",
        ...cruiseArguments([anchor]),
      ]);
      expect(result.code, result.stderr).toBe(0);
    }
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "dependency-cruiser and the gate reject a captured baseline with a malformed dependencyTypes",
  async () => {
    const f = fixtureRepository(scratch);
    const from = `${web}/api/live.ts`;
    const to = `${features}/a/live.ts`;
    f.configure();
    f.write(from, f.import(from, to));
    f.write(to, placeholder);
    await f.stage();
    // Bun dependency-cruiser --config .dependency-cruiser.json --exclude '^$' --output-type baseline
    // over the staged from/to files above: one shared-imports-no-feature breach.
    const capture = await f.cruise([
      "--config",
      configName,
      "--exclude",
      "^$",
      "--output-type",
      "baseline",
      from,
      to,
    ]);
    expect(capture.code, capture.stderr).toBe(0);
    const entries = JSON.parse(capture.stdout);
    expect(entries).toHaveLength(1);
    const broken = { ...entries[0], dependencyTypes: "local" };
    f.write("baseline.json", JSON.stringify([broken]));
    const rejected = await f.cruise([
      "--ignore-known",
      "baseline.json",
      ...cruiseArguments([from]),
    ]);
    expect(rejected.code).not.toBe(0);
    expect(rejected.stderr).toContain("dependencyTypes must be array");
    f.known([{ ...broken, owner }]);
    const gate = await f.gate(); // Same tree, reading the malformed entry itself.
    expect(gate.status).toBe(1);
    expect(gate.text).toContain("dependencyTypes must be array");
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "a public entry encodes one whole filename, not its regular-expression lookalike",
  async () => {
    const f = fixtureRepository(scratch);
    const importer = `${features}/inbox/live.ts`;
    const publicEntries = [
      "doc/view\\+card\\.ts",
      "doc/a\\x241b\\.ts",
      "doc/\\(x\\)\\[y\\]\\.json",
    ].map(publicFile);
    const publicNames = ["view+card.ts", "a$1b.ts", "(x)[y].json"];
    const privateNames = ["viewcard.ts", "adocb.ts", "xy.json"];
    f.configure(publicEntries);
    f.write(
      importer,
      [...publicNames, ...privateNames]
        .map((name) => f.import(importer, `${features}/doc/${name}`))
        .join("")
    );
    for (const name of [...publicNames, ...privateNames])
      f.write(`${features}/doc/${name}`, name.endsWith(".json") ? "{}" : placeholder);
    await f.stage();
    const result = await f.gate(); // All six cross-feature imports, with three exact public entries.
    expect(result.status).toBe(1);
    const hits = result.lines.filter((line) => line.startsWith(`new ${publicRule}:`));
    expect(hits).toHaveLength(privateNames.length);
    for (const name of privateNames) {
      expect(hits).toContainEqual(
        expect.stringContaining(`${importer} -> ${features}/doc/${name}`)
      );
    }
    for (const name of publicNames) expect(result.text).not.toContain(`-> ${features}/doc/${name}`);
    f.configure([publicFile("doc/view+card\\.ts")]);
    const malformed = await f.gate(); // Same imports with a raw '+' in the exception.
    expect(malformed.status).toBe(1);
    expect(malformed.text).toContain("not an encoded public file");
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "public entries must name a tracked file under features and be one anchored path",
  async () => {
    const f = fixtureRepository(scratch);
    const path = `${features}/a/public.ts`;
    f.write(anchor, placeholder);
    f.configure([publicFile("a/public\\.ts")]);
    await f.stage();
    const anchorGraph = await f.capture(); // Only the anchor is tracked and present.
    const absent = await f.gate({}, anchorGraph);
    expect(absent.status).toBe(1);
    expect(absent.text).toContain(`stale public file: ${path}`);
    f.write(path, placeholder);
    const untracked = await f.gate({}, anchorGraph); // The file exists but is not a root.
    expect(untracked.status).toBe(1);
    expect(untracked.text).toContain(`stale public file: ${path}`);
    await f.git("add", "--", path);
    const trackedGraph = await f.capture(); // Both files are tracked.
    expect((await f.gate({}, trackedGraph)).status).toBe(0);
    f.configure([`${features}/a/.*`]);
    const unanchored = await f.gate({}, trackedGraph); // Only the public exception changed.
    expect(unanchored.status).toBe(1);
    expect(unanchored.text).toContain("not an encoded public file");
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "feature cycles take one edge per pair, including type-only and dynamic imports",
  async () => {
    const f = fixtureRepository(scratch);
    const [a, b, c] = ["a", "b", "c"].map((name) => `${features}/${name}/public.ts`);
    const same = `${features}/a/same.ts`;
    const testImporter = `${features}/b/live.test.ts`;
    const body = "export type T = string;\n";
    f.configure(["a", "b", "c"].map((name) => publicFile(`${name}/public\\.ts`)));
    f.write(a, body + f.import(a, b, "dynamic") + f.import(a, same));
    f.write(same, f.import(same, b));
    f.write(b, body);
    f.write(c, body + f.import(c, a));
    f.write(testImporter, f.import(testImporter, a));
    await f.stage();
    const oneWay = await f.gate(); // a → b twice, c → a, no production path out of b.
    expect(oneWay.status).toBe(0);
    expect(oneWay.text).toContain("0 feature-directory edges inside a cycle");
    f.write(b, body + f.import(b, a, "type"));
    const added = await f.capture(); // b now imports a's type; a and b are mutually reachable.
    const breaches = collectBreaches(added, f.rules());
    const twoWay = await f.gate({}, added);
    expect(twoWay.status).toBe(1);
    expect(twoWay.text).toContain("2 feature-directory edges inside a cycle");
    for (const edge of ["a -> b", "b -> a"])
      expect(twoWay.text).toContain(`new ${featureRule}: ${edge}`);
    f.known(
      breaches.modules.slice(0, 1).map(owned),
      breaches.featureCycles.map((edge) => ({ ...edge, owner }))
    );
    f.write(b, body + f.import(b, a, "type") + f.import(b, c, "dynamic"));
    const third = await f.gate(); // b → c brings c and its existing c → a edge into the cycle.
    expect(third.status).toBe(1);
    expect(third.text).toContain("4 feature-directory edges inside a cycle");
    expect(third.text).toContain(`new ${featureRule}: c -> a`);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "only a new tracked registry directory excuses stale entries or stale public files",
  async () => {
    const f = fixtureRepository(scratch);
    const publicPath = `${features}/a/public.ts`;
    const from = `${web}/api/live.ts`;
    const to = `${features}/a/private.ts`;
    f.configure([
      publicFile("a/public\\.ts"),
      publicFile("a/private\\.ts"),
      publicFile("b/private\\.ts"),
    ]);
    f.write(anchor, placeholder);
    f.write(publicPath, placeholder);
    f.write(to, placeholder);
    f.write(`${features}/b/private.ts`, placeholder);
    f.write(from, f.import(from, to));
    f.write(`${registry}/old/README.md`, "old");
    await f.stage();
    await f.git("add", "--", registry);
    await f.git("commit", "-qm", "base");
    const base = await f.git("rev-parse", "HEAD");
    const badBase = await f.gate({ base: "no-such-ref" });
    expect(badBase.status).toBe(2);
    expect(badBase.lines).toContain(
      "check:modules: --base no-such-ref names no commit; fetch it or name another commit"
    );
    expect(badBase.calls).toEqual([]);
    const staleModule = collectBreaches(await f.capture(), f.rules()).modules.map(owned); // api → a/private.
    const staleFeature = { from: "a", to: "b", owner };
    f.known(staleModule, [staleFeature]);
    f.write(from, placeholder);
    rmSync(join(f.root, publicPath));
    const clean = await f.capture(); // No dependencies; only stored entries and a public path are stale.
    const stale = await f.gate({ base }, clean);
    expect(stale.status).toBe(1);
    expect(stale.text).toContain(`stale ${sharedRule}: ${from} -> ${to}`);
    expect(stale.text).toContain(`stale ${featureRule}: a -> b`);
    expect(stale.text).toContain(`stale public file: ${publicPath}`);
    expect(stale.text).toContain("--prune");
    f.write(`${registry}/new/README.md`, "new");
    f.write(`${registry}/old/extra.md`, "extra");
    await f.git("add", "--", `${registry}/old`);
    expect((await f.gate({ base }, clean)).status).toBe(1);
    await f.git("add", "--", `${registry}/new`);
    const noBase = await f.gate({}, clean);
    expect(noBase.text).toContain("no move exception");
    expect(noBase.status).toBe(1);
    const moved = await f.gate({ base }, clean);
    expect(moved.status).toBe(0);
    expect(moved.text).toContain(`${registry}/new`);
    expect(moved.text).toContain(`stale ${sharedRule}:`);
    expect(moved.text).toContain(`stale ${featureRule}:`);
    expect(moved.text).toContain("stale public file:");
    await f.git("update-ref", "refs/remotes/origin/main", base);
    expect((await f.gate({}, clean)).status).toBe(0);

    for (const badOwner of [undefined, "infra-1"]) {
      f.known(
        staleModule.map((entry) => ({ ...entry, owner: badOwner })),
        [staleFeature]
      );
      const badModule = await f.gate({ base }, clean);
      expect(badModule.status).toBe(1);
      expect(badModule.text).toContain(`${MODULE_VIOLATIONS_FILE} entry 1: invalid owner`);
      f.known(staleModule, [{ ...staleFeature, owner: badOwner }]);
      const badFeature = await f.gate({ base }, clean);
      expect(badFeature.status).toBe(1);
      expect(badFeature.text).toContain(`${FEATURE_CYCLES_FILE} entry 1: invalid owner`);
    }
    f.known([], [staleFeature]);
    f.write(from, f.import(from, to));
    const b = `${features}/b/private.ts`;
    f.write(to, f.import(to, b));
    f.write(b, f.import(b, to));
    const newBreaches = await f.gate({ base }); // api → a plus a ↔ b, with only the a → b feature edge known.
    expect(newBreaches.status).toBe(1);
    expect(newBreaches.text).toContain(`new ${sharedRule}: ${from} -> ${to}`);
    expect(newBreaches.text).toContain(`new ${featureRule}: b -> a`);
  },
  rowLimit(
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short"
  )
);

test(
  "reports counts and owners across both files; prune keeps order and is byte-stable",
  async () => {
    const f = fixtureRepository(scratch);
    const a = `${features}/a/public.ts`;
    const b = `${features}/b/public.ts`;
    const api = `${web}/api/live.ts`;
    const secondOwner = "INFRA-2";
    f.configure([publicFile("a/public\\.ts"), publicFile("b/public\\.ts")]);
    f.useBiomeConfig();
    f.write(a, f.import(a, b));
    f.write(b, f.import(b, a));
    f.write(api, f.import(api, a));
    await f.stage();
    const result = await f.capture(); // a ↔ b at file and feature levels; api → a.
    const breaches = collectBreaches(result, f.rules());
    const sharedBreach = breaches.modules.find(({ rule }) => rule.name === sharedRule);
    const cycleBreach = breaches.modules.find(({ rule }) => rule.name === cycleRule);
    if (!sharedBreach || !cycleBreach)
      throw new Error("fixture must contain a shared import and a cycle");
    const shared = { ...sharedBreach, owner: secondOwner };
    const circular = owned(cycleBreach);
    const stale = { ...shared, from: `${web}/api/removed.ts` };
    const featureEntries = [
      { from: "b", to: "a", owner: secondOwner },
      { from: "a", to: "b", owner },
    ];
    const staleEdge = { from: "old", to: "old2", owner };
    f.known([shared, stale, circular], [featureEntries[0], staleEdge, featureEntries[1]]);
    const report = await f.gate({ report: "owners" }, result);
    expect(report.status).toBe(1);
    expect(report.text).toContain("3 files cruised; dependency-cruiser totalCruised: 3");
    expect(report.text).toContain(`${sharedRule}: 2 entries, 0 new, 1 stale`);
    expect(report.text).toContain(`${cycleRule}: 1 entries, 0 new, 0 stale`);
    expect(report.text).toContain(`${featureRule}: 3 entries, 0 new, 1 stale`);
    expect(report.text).toContain(`${owner} ${cycleRule}: ${b} -> ${a}`);
    expect(report.text).toContain(`${secondOwner} ${sharedRule}: ${api} -> ${a}`);
    expect(report.text).toContain(`${secondOwner} ${sharedRule}: ${stale.from} -> ${a}`);
    expect(report.text).toContain(`${secondOwner} ${featureRule}: b -> a`);
    expect(report.text).toContain(`${owner} ${featureRule}: a -> b`);
    expect(report.text).toContain(`${owner} ${featureRule}: old -> old2`);
    expect(report.text).toContain(`${owner}: 3 entries`);
    expect(report.text).toContain(`${secondOwner}: 3 entries`);
    const firstPrune = await f.gate({ prune: true }, result);
    expect(firstPrune.status, firstPrune.text).toBe(0);
    const pruned = [f.read(MODULE_VIOLATIONS_FILE), f.read(FEATURE_CYCLES_FILE)];
    expect(pruned.map((value) => JSON.parse(value))).toEqual([[shared, circular], featureEntries]);
    const format = await f.run([
      process.execPath,
      BIOME,
      "format",
      MODULE_VIOLATIONS_FILE,
      FEATURE_CYCLES_FILE,
    ]);
    expect(format.code, format.stderr).toBe(0);
    const secondPrune = await f.gate({ prune: true }, result);
    expect(secondPrune.status, secondPrune.text).toBe(0);
    expect([f.read(MODULE_VIOLATIONS_FILE), f.read(FEATURE_CYCLES_FILE)]).toEqual(pruned);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test(
  "tool failure, unreadable output and a graph without TypeScript exit 2; outside breaches do not count",
  async () => {
    const f = fixtureRepository(scratch);
    const js = `${web}/zz.js`;
    f.configure();
    await f.stage();
    const empty = await f.gate();
    expect(empty.status).toBe(2);
    expect(empty.text).toContain("UNKNOWN");
    expect(empty.calls).toEqual([]);
    f.write(js, "export {};\n");
    await f.git("add", "--", js);
    const unknown = await f.gate(); // Only one JavaScript root, no TypeScript module.
    expect(unknown.status).toBe(2);
    expect(unknown.text).toContain("UNKNOWN");
    const lines: string[] = [];
    for (const result of [
      { code: 7, stdout: "", stderr: "cruise failed" },
      { code: 0, stdout: "{", stderr: "" },
      { code: 0, stdout: "{}", stderr: "" },
    ]) {
      expect(
        await checkModules(
          f.root,
          {},
          { print: (line) => lines.push(line), cruise: async () => result }
        )
      ).toBe(2);
    }
    expect(lines.join("\n")).toContain("cruise failed");
    expect(lines.join("\n")).toContain("dependency-cruiser output");

    const outside = "packages/zz-outside/a.ts";
    const back = "packages/zz-outside/b.ts";
    f.write(anchor, f.import(anchor, outside));
    f.write(outside, f.import(outside, back));
    f.write(back, f.import(back, outside));
    await f.git("add", "--", anchor);
    const result = await f.capture(); // Staged anchor reaches a file cycle outside both checked packages.
    expect(
      result.summary.violations?.some(({ from }) => from.startsWith("packages/zz-outside/"))
    ).toBe(true);
    const breaches = collectBreaches(result, f.rules()).modules;
    expect(breaches.map(({ rule }) => rule.name)).toEqual(["no-relative-package-exit"]);
    f.known(breaches.map(owned));
    expect((await f.gate({}, result)).status).toBe(0);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);
