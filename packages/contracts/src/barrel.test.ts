import { expect, test } from "bun:test";
import { join, resolve } from "node:path";

/**
 * The barrel re-exports no module of native delivery, so a bundle that imports it, such as
 * Dispatch's web app, carries none of native delivery's codecs: it reaches native delivery only
 * through the subject constants and `legionTokenProject` that `subject-project.ts` reads, and the
 * JSON depth check that the envelope decoder reads (ARCHITECTURE.md, "Import rules"). A function
 * that a module of native delivery exports is found in the bundle by its definition, under its own
 * name or under that name and the number the bundler appends when two modules define one name.
 */

const packageDir = resolve(import.meta.dir, "..");

type ExportEntry = { readonly bun: string; readonly browser: string };
const manifest = (await Bun.file(join(packageDir, "package.json")).json()) as {
  readonly exports: Readonly<Record<string, ExportEntry>>;
};

/** The functions of native delivery the barrel reaches. */
const REACHED = ["legionTokenProject"];

/** Each function exported by `package.json`'s `./envoy-native` entry, or by an `envoy-native-*`
 *  module it exports, by name: read from the manifest, so a module of native delivery exported
 *  later is held too. */
async function nativeFunctions(): Promise<string[]> {
  const names = new Set<string>();
  for (const [subpath, entry] of Object.entries(manifest.exports)) {
    if (subpath !== "./envoy-native" && !subpath.startsWith("./envoy-native-")) continue;
    const module: Record<string, unknown> = await import(join(packageDir, entry.bun));
    for (const [name, value] of Object.entries(module)) {
      if (typeof value === "function") names.add(name);
    }
  }
  return [...names].sort();
}

/** The text of a browser bundle of the barrel, the `.` entry. */
async function barrelBundle(): Promise<string> {
  const result = await Bun.build({
    entrypoints: [join(packageDir, manifest.exports["."].browser)],
    target: "browser",
    minify: false,
  });
  const [output] = result.outputs;
  if (!result.success || output === undefined) {
    throw new Error(`Bun.build of the barrel failed: ${result.logs.join("\n")}`);
  }
  return output.text();
}

/** Whether `bundle` defines `name`, or `name` and a number, as a function, a class or a binding. */
function defines(bundle: string, name: string): boolean {
  const id = `${name.replace(/[$]/g, "\\$")}\\d*`;
  return new RegExp(
    `(?:\\bfunction\\*?\\s+|\\bclass\\s+|\\b(?:var|let|const)\\s+)${id}\\b(?!\\$)`
  ).test(bundle);
}

test("a bundle of the barrel defines no function a module of native delivery exports, but legionTokenProject", async () => {
  const [native, bundle] = await Promise.all([nativeFunctions(), barrelBundle()]);
  expect(native.length, "the envoy-native modules package.json exports").toBeGreaterThan(0);
  expect(
    REACHED.filter((name) => !defines(bundle, name)),
    "the functions the barrel reaches, which show the definitions are found"
  ).toEqual([]);
  expect(
    native.filter((name) => !REACHED.includes(name) && defines(bundle, name)),
    "functions of native delivery the barrel's bundle defines"
  ).toEqual([]);
});
