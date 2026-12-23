import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { buildApi } from "./gen-api";

const contractsDir = resolve(import.meta.dir, "..");

const MODULES = [
  {
    document: "generated/dispatch-api-v1/openapi.json",
    output: "src/dispatch-api.generated.ts",
  },
  {
    document: "generated/dispatch-api-v2/openapi.json",
    output: "src/dispatch-api-v2.generated.ts",
  },
];

test("prebuilt mode refuses a missing v2 document instead of invoking Go or reusing old types", async () => {
  const scratch = mkdtempSync(join(tmpdir(), "gen-api-missing-"));
  try {
    const v1 = join(scratch, MODULES[0].document);
    mkdirSync(join(scratch, "generated/dispatch-api-v1"), { recursive: true });
    copyFileSync(join(contractsDir, MODULES[0].document), v1);
    await expect(buildApi(scratch, scratch, true)).rejects.toThrow(MODULES[1].document);
    expect(await Bun.file(join(scratch, MODULES[0].output)).exists()).toBe(false);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

test("the generator copies both supplied documents byte for byte and renders both modules", async () => {
  const output = mkdtempSync(join(tmpdir(), "gen-api-output-"));
  try {
    const spawned = Bun.spawn(["bun", join(import.meta.dir, "gen-api.ts"), output], {
      cwd: resolve(contractsDir, "../.."),
      env: { ...process.env, DISPATCH_OPENAPI_PREBUILT: "1" },
      stdout: "inherit",
      stderr: "pipe",
    });
    expect(await new Response(spawned.stderr).text()).toBe("");
    expect(await spawned.exited).toBe(0);
    for (const module of MODULES) {
      const generated = join(output, "packages/contracts", module.document);
      expect(
        Buffer.compare(
          Buffer.from(await Bun.file(generated).arrayBuffer()),
          Buffer.from(await Bun.file(join(contractsDir, module.document)).arrayBuffer())
        )
      ).toBe(0);
      const source = await Bun.file(join(output, "packages/contracts", module.output)).text();
      expect(source).toContain(`from ${module.document}`);
      expect(source).toContain("export interface paths");
    }
  } finally {
    rmSync(output, { recursive: true, force: true });
  }
}, 120_000);
