import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectories("typecheck-script");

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

const typescript = dirname(Bun.resolveSync("typescript/package.json", dispatchPackage));

function write(path: string, text: string): void {
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, text);
}

function link(target: string, path: string): void {
  mkdirSync(dirname(path), { recursive: true });
  symlinkSync(target, path);
}

function layOut(root: string, script: string): { dispatch: string; library: string } {
  const dispatch = join(root, "packages/dispatch");
  const lib = join(root, "packages/lib");
  write(join(root, "packages/contracts/scripts/gen-api.ts"), "export {};\n");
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
