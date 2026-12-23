import { expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { assembleOpenAPI, openAPISource } from "./openapi-files";

test("assembly ignores a stale aggregate and preserves the emitter's field order", async () => {
  const root = mkdtempSync(join(tmpdir(), "openapi-assembly-"));
  const path = join(root, "openapi.json");
  try {
    mkdirSync(join(root, "openapi/paths"), { recursive: true });
    writeFileSync(
      join(root, "openapi/metadata.json"),
      JSON.stringify({
        openapi: "3.1.0",
        info: { title: "test" },
        paths: {},
        components: { schemas: {} },
      })
    );
    writeFileSync(
      join(root, "openapi/paths/%2Fitems.json"),
      '{\n  "get": {\n    "responses": {\n      "default": {},\n      "200": {}\n    }\n  }\n}\n'
    );
    writeFileSync(path, '{"stale":true}');
    await assembleOpenAPI(path);
    const source = readFileSync(path, "utf8");
    expect(source.indexOf('"default"')).toBeLessThan(source.indexOf('"200"'));
    expect(JSON.parse(source)).toEqual({
      openapi: "3.1.0",
      info: { title: "test" },
      paths: { "/items": { get: { responses: { default: {}, "200": {} } } } },
      components: { schemas: {} },
    });
    expect(openAPISource(path)).toBe(source);
    writeFileSync(join(root, "openapi/paths/%2Fitems.json"), "{ invalid");
    expect(() => openAPISource(path)).toThrow();
    expect(readFileSync(path, "utf8")).toBe(source);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("assembly reports each entry it actually reads", () => {
  const root = mkdtempSync(join(tmpdir(), "openapi-inputs-"));
  const path = join(root, "openapi.json");
  try {
    mkdirSync(join(root, "openapi/paths"), { recursive: true });
    const metadata = join(root, "openapi/metadata.json");
    const entry = join(root, "openapi/paths/%2Fitems.json");
    writeFileSync(metadata, JSON.stringify({ openapi: "3.1.0", info: {}, components: {} }));
    writeFileSync(entry, "{}");
    const reads: string[] = [];
    openAPISource(path, (file) => reads.push(file));
    expect(reads.sort()).toEqual([metadata, entry].sort());
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test("a failed postinstall removes all three aggregates and their TypeScript modules", () => {
  const root = mkdtempSync(join(tmpdir(), "openapi-install-failure-"));
  const postinstall = JSON.parse(
    readFileSync(resolve(import.meta.dir, "../../../package.json"), "utf8")
  ).scripts.postinstall;
  const outputs = [
    "packages/contracts/schemas/dispatch-openapi.json",
    "packages/contracts/schemas/dispatch-openapi-v2.json",
    "packages/contracts/schemas/dispatch-openapi-test-hooks.json",
    "packages/contracts/src/dispatch-api.generated.ts",
    "packages/contracts/src/dispatch-api-v2.generated.ts",
    "packages/contracts/src/dispatch-api-test-hooks.generated.ts",
  ];
  try {
    mkdirSync(join(root, "packages/contracts/scripts"), { recursive: true });
    writeFileSync(
      join(root, "packages/contracts/scripts/gen-api.ts"),
      'throw new Error("planted emitter failure");'
    );
    writeFileSync(join(root, "package.json"), JSON.stringify({ scripts: { postinstall } }));
    for (const output of outputs) {
      mkdirSync(dirname(join(root, output)), { recursive: true });
      writeFileSync(join(root, output), "stale output");
    }
    const done = Bun.spawnSync(["bun", "run", "postinstall"], {
      cwd: root,
      stdout: "pipe",
      stderr: "pipe",
    });
    expect(done.exitCode).toBe(0);
    expect(done.stderr.toString()).toContain("planted emitter failure");
    expect(outputs.filter((output) => existsSync(join(root, output)))).toEqual([]);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
