import { expect, test } from "bun:test";
import { readdirSync, realpathSync } from "node:fs";
import { basename } from "node:path";
import { settled } from "@legion/test-fixtures/wait";

// What another package can import of this one, read through Bun's resolver as an import reads it.
// The `./*` export makes each module directly in `src/` the subpath of its own name. `null`
// exports keep out the modules there that no other package may import, every file below
// `src/__tests__/` and `src/dispatch-commands/`, and every file of `test/` but the helpers exported
// by a name of their own, whose exact keys outrank `./test/*`. Each name below also resolves by
// relative path, so a refusal is the export map's, never a module that is missing.

/** The real path of the file `specifier` names, resolved from this directory; throws where the
 *  resolver refuses it. */
function resolved(specifier: string): string {
  return realpathSync(Bun.resolveSync(specifier, import.meta.dir));
}

/** The file `@legion/envoy-client/<name>` loads, or "refused". */
function throughPackage(name: string): string {
  try {
    return resolved(`@legion/envoy-client/${name}`);
  } catch {
    return "refused";
  }
}

// Catches: a `./*` export dropped or pointed anywhere but the module's own source, and a `null`
// export that takes a public module, either of which fails every package that imports it.
// `nats-connection` and `session-answers` each sit beside a private module whose name starts the
// same way (`nats-auth`, `session-answer-relations`).
test("every public flat module resolves and loads as its source", async () => {
  // These known-public names prevent discovery from passing when the map refuses every module.
  for (const name of ["nats-connection", "session-answers", "transport"]) {
    expect(throughPackage(name)).toBe(resolved(`../${name}`));
  }
  for (const file of readdirSync(new URL("../", import.meta.url), { withFileTypes: true })) {
    if (!file.isFile() || !file.name.endsWith(".ts")) continue;
    const name = basename(file.name, ".ts");
    const publicFile = throughPackage(name);
    if (publicFile === "refused") continue;
    expect(publicFile).toBe(resolved(`../${file.name}`));
    // Runtime-selected imports exercise package loading, not just resolution. Compare each with
    // its source import so a successful load of the wrong module cannot pass.
    const [loaded, source] = await settled(
      `the package and source imports of ${name}`,
      Promise.all([import(`@legion/envoy-client/${name}`), import(`../${file.name}`)])
    );
    expect(loaded).toBe(source);
  }
});

// Catches: a dropped `"./nats-auth": null`, `"./__tests__/*": null` or
// `"./dispatch-commands/*": null`, after which `./*` hands that file to any package that names it,
// and a `./test/*` export that hands out every file of `test/`.
test("each kind of private file resolves by path and never through the package", () => {
  const privateFiles: [name: string, path: string][] = [
    ["nats-auth", "../nats-auth.ts"],
    [`__tests__/${basename(import.meta.file, ".ts")}`, `./${import.meta.file}`],
    ["dispatch-commands/read", "../dispatch-commands/read.ts"],
    ["test/stub-proxy", "../../test/stub-proxy.ts"],
  ];
  for (const [name, path] of privateFiles) {
    expect(basename(resolved(path))).toBe(basename(path));
    expect(throughPackage(name)).toBe("refused");
  }
});

// Catches: an exact `./test/<name>` export dropped, or outranked by the `./test/*` null, which
// leaves the tests of claude-envoy, pi-envoy, pi-legion and pi-shared that import these three with
// nothing to import.
test("an exact ./test/<name> export resolves through the package despite the ./test/* null", () => {
  for (const name of ["dispatch-stack", "envoy-stack", "subscribe-answer"]) {
    expect(throughPackage(`test/${name}`)).toBe(resolved(`../../test/${name}`));
  }
});
