/** Job: bun install takes two ranges of one package from two workspaces and resolves both without
 *  a word, so these rows hold React and the editor stack to one range and one resolved version
 *  for the whole repository.
 *
 *  React and the editor stack (ProseMirror, Yjs, y-prosemirror, y-protocols, Milkdown) take one
 *  range for the whole repository: the root package.json's Bun catalog. Each manifest that
 *  declares one of them, the root's and every workspace's, takes it with `catalog:`, so two
 *  workspaces cannot ask for two ranges and bun.lock resolves one version of each. Every row reads
 *  the files as Bun reads them: the manifests as JSON, the lockfile as JSONC, and the dashboard's
 *  Vite config as the object its module exports. */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import viteConfig from "../../web/vite.config";

const repo = fileURLToPath(new URL("../../../../", import.meta.url));
const dispatch = fileURLToPath(new URL("../../", import.meta.url));

/** The fields of a manifest that declare a dependency. */
const FIELDS = [
  "dependencies",
  "devDependencies",
  "peerDependencies",
  "optionalDependencies",
] as const;

/** A package the root catalog holds the one range of: React or one of the editor stack. */
const CATALOGUED =
  /^(?:react|react-dom|prosemirror-[^/]+|yjs|y-prosemirror|y-protocols|@milkdown\/[^/]+)$/;

type Manifest = Partial<Record<(typeof FIELDS)[number], Record<string, string>>> & {
  workspaces?: unknown;
  catalog?: Record<string, string>;
};

/** A dependency as one manifest declares it. */
interface Declaration {
  manifest: string;
  field: (typeof FIELDS)[number];
  name: string;
  range: string;
}

const root = JSON.parse(readFileSync(join(repo, "package.json"), "utf8")) as Manifest;

/**
 * The manifests read, the root's and each one the root's `workspaces` lists, as paths from the
 * repository root, and every dependency they declare in every field.
 */
function inventory(): { manifests: string[]; declarations: Declaration[] } {
  // The CI checks of the workspace set read `workspaces` as an array of paths, not as Bun's
  // object form that holds the catalogs too.
  expect(Array.isArray(root.workspaces)).toBe(true);
  const manifests = [
    "package.json",
    ...(root.workspaces as string[]).map((workspace) => `${workspace}/package.json`),
  ];
  const declarations = manifests.flatMap((manifest) => {
    const fields = JSON.parse(readFileSync(join(repo, manifest), "utf8")) as Manifest;
    return FIELDS.flatMap((field) =>
      Object.entries(fields[field] ?? {}).map(([name, range]) => ({ manifest, field, name, range }))
    );
  });
  return { manifests, declarations };
}

/** The root's catalog, which Bun reads at the top level of the root manifest. */
function catalog(): Record<string, string> {
  expect(root.catalog).toBeObject();
  return root.catalog ?? {};
}

test("root catalog covers react, react-dom, and every declared editor package across root and all workspaces", () => {
  const { manifests, declarations } = inventory();
  console.log(
    `catalog inventory: read ${manifests.length} manifests, the root's and ` +
      `${manifests.length - 1} workspaces'`
  );
  // The root and at least one workspace: a walk that read nothing proves nothing.
  expect(manifests.length).toBeGreaterThan(1);
  const declared = new Set(["react", "react-dom"]);
  for (const { name } of declarations) if (CATALOGUED.test(name)) declared.add(name);
  const ranges = catalog();
  const uncovered = [...declared].filter((name) => typeof ranges[name] !== "string").sort();
  expect(uncovered).toEqual([]);
});

test("every manifest declaration of a catalogued package uses catalog:", () => {
  const ranges = root.catalog ?? {};
  const catalogued = inventory().declarations.filter(
    ({ name }) => CATALOGUED.test(name) || Object.hasOwn(ranges, name)
  );
  // packages/dispatch declares React at least: a walk that found no declaration proves nothing.
  expect(catalogued.length).toBeGreaterThan(0);
  const ownRange = catalogued
    .filter(({ range }) => range !== "catalog:")
    .map(({ manifest, field, name, range }) => `${manifest}: ${field}.${name} is "${range}"`);
  expect(ownRange).toEqual([]);
});

test("bun.lock resolves exactly one version of every catalogued package (including nested entries)", () => {
  const lock = Bun.JSONC.parse(readFileSync(join(repo, "bun.lock"), "utf8")) as {
    packages: Record<string, [string, ...unknown[]]>;
  };
  // Each entry's first element is `name@version`, a nested entry (`parent/name`) included, so
  // the versions are read from it rather than from the key.
  const resolved = new Map<string, Set<string>>();
  for (const [ident] of Object.values(lock.packages)) {
    const at = ident.lastIndexOf("@");
    const name = ident.slice(0, at);
    resolved.set(name, (resolved.get(name) ?? new Set()).add(ident.slice(at + 1)));
  }
  const ranges = catalog();
  expect(Object.keys(ranges).length).toBeGreaterThan(0);
  const problems: string[] = [];
  for (const [name, range] of Object.entries(ranges)) {
    const versions = [...(resolved.get(name) ?? [])].sort();
    if (versions.length !== 1) {
      problems.push(`${name} resolves ${versions.length} versions: ${versions.join(", ")}`);
    } else if (!Bun.semver.satisfies(versions[0], range)) {
      problems.push(`${name} resolves ${versions[0]}, outside the catalog's ${range}`);
    }
  }
  expect(problems).toEqual([]);
});

test("vite.config.ts retains prosemirror-model in resolve.dedupe", () => {
  expect(viteConfig.resolve?.dedupe).toContain("prosemirror-model");
  // Vite resolves a deduped package from its root, packages/dispatch/web, which reaches the copy
  // the root manifest declares: packages/dispatch declares none of the editor stack.
  expect(root.devDependencies?.["prosemirror-model"]).toBe("catalog:");
  const viteRoot = resolve(dispatch, viteConfig.root ?? ".");
  expect(Bun.resolveSync("prosemirror-model", viteRoot)).toBe(
    Bun.resolveSync("prosemirror-model", repo)
  );
});
