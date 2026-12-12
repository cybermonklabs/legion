import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

// `bun run typecheck` has to check every file on every run. `tsc -b` holds a program up to date
// from its own root files, its project files and its references, and a file the program reaches
// through a linked workspace package (`@legion/contracts` serves its `src/*.ts`) or through
// `paths` is none of those, so a build over the `.tsbuild/` an earlier run left would pass a
// change there unchecked. The row runs the package's real script, read from its manifest, in a
// scratch tree laid out so that the script runs unchanged: a stand-in of the root `contracts`
// command that does nothing, a solution of one composite program that imports a linked package
// serving its `.ts` source, and the compiler this package resolves, linked where `bunx tsc` finds
// it first, so nothing is installed and nothing is fetched.

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectories("typecheck-script");

/** The `typecheck` script of `packages/dispatch/package.json`. */
function typecheckScript(): string {
  const manifest: { scripts?: Record<string, string> } = JSON.parse(
    readFileSync(join(dispatchPackage, "package.json"), "utf8")
  );
  const script = manifest.scripts?.typecheck;
  if (script === undefined) {
    throw new Error("packages/dispatch/package.json has no typecheck script");
  }
  return script;
}

/** The directory of the `typescript` package this package resolves. */
const typescript = dirname(Bun.resolveSync("typescript/package.json", dispatchPackage));

/** Writes `text` at `path`, with the directories above it. */
function write(path: string, text: string): void {
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, text);
}

/** Links `path` to `target`, with the directories above it. */
function link(target: string, path: string): void {
  mkdirSync(dirname(path), { recursive: true });
  symlinkSync(target, path);
}

/** Lays out the scratch tree under `root` with `script` as the package's `typecheck`, and answers
 *  its `packages/dispatch` and the linked package's `index.ts`. */
function layOut(root: string, script: string): { dispatch: string; library: string } {
  const dispatch = join(root, "packages/dispatch");
  const lib = join(root, "packages/lib");
  write(
    join(root, "package.json"),
    JSON.stringify({
      name: "scratch",
      private: true,
      scripts: { contracts: "bun scripts/contracts.ts" },
    })
  );
  write(join(root, "scripts/contracts.ts"), "export {};\n");
  write(join(lib, "index.ts"), "export const x: number = 1;\n");
  write(
    join(lib, "package.json"),
    JSON.stringify({
      name: "@scratch/lib",
      exports: { ".": { types: "./index.ts", default: "./index.ts" } },
    })
  );
  write(
    join(dispatch, "package.json"),
    JSON.stringify({ name: "scratch-dispatch", private: true, scripts: { typecheck: script } })
  );
  write(
    join(dispatch, "tsconfig.json"),
    JSON.stringify({ files: [], references: [{ path: "web/tsconfig.app.json" }] })
  );
  write(
    join(dispatch, "web/tsconfig.app.json"),
    JSON.stringify({
      compilerOptions: {
        composite: true,
        emitDeclarationOnly: true,
        rootDir: ".",
        outDir: "../.tsbuild/app",
        strict: true,
        target: "ES2022",
        module: "ESNext",
        moduleResolution: "Bundler",
        types: [],
      },
      include: ["src/**/*.ts"],
    })
  );
  write(
    join(dispatch, "web/src/a.ts"),
    'import { x } from "@scratch/lib";\n\nexport const y: number = x;\n'
  );
  link(lib, join(dispatch, "node_modules/@scratch/lib"));
  link(typescript, join(dispatch, "node_modules/typescript"));
  link(join(typescript, "bin/tsc"), join(dispatch, "node_modules/.bin/tsc"));
  return { dispatch, library: join(lib, "index.ts") };
}

/** `bun run typecheck` in `dispatch`: one stand-in and two small tsc runs. */
async function typecheck(dispatch: string): Promise<{ code: number; stdout: string }> {
  const { code, stdout } = await runBounded({
    argv: [process.execPath, "run", "typecheck"],
    bound: "short",
    cwd: dispatch,
    from: import.meta.url,
  });
  return { code, stdout };
}

test(
  "a change in a linked workspace package after a first typecheck fails the second one",
  async () => {
    const { dispatch, library } = layOut(scratch(), typecheckScript());
    expect(await typecheck(dispatch)).toEqual({ code: 0, stdout: "" });
    expect(
      readdirSync(join(dispatch, ".tsbuild/app")).filter((name) => name.endsWith(".tsbuildinfo"))
    ).toEqual(["tsconfig.app.tsbuildinfo"]);

    writeFileSync(library, 'export const x: string = "1";\n');
    const second = await typecheck(dispatch);
    const ts2322 = second.stdout
      .split("\n")
      .filter((line) => /^web\/src\/a\.ts\(\d+,\d+\): error TS2322: /.test(line));
    expect({ exit: second.code === 0 ? "0" : "non-zero", ts2322: ts2322.length }).toEqual({
      exit: "non-zero",
      ts2322: 1,
    });
  },
  rowLimit("short", "short")
);
