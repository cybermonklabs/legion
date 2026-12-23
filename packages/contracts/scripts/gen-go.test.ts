import { expect, test } from "bun:test";
import { cpSync, existsSync, mkdirSync, mkdtempSync, rmSync, symlinkSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, relative, resolve } from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { renderArchitectEvents } from "./gen-go-engine";

const output = resolve(import.meta.dir, "../../envoy/internal/contracts/generated.go");
const envelopeOutput = resolve(import.meta.dir, "../../envoy/listenerwire/envelope_generated.go");
const dispatchToolsOutput = [
  ...new Bun.Glob("dispatch_tool_*_generated.go").scanSync(
    resolve(import.meta.dir, "../../envoy/internal/dispatch/toolspec")
  ),
  "dispatch_tools_head_generated.go",
].map((name) => resolve(import.meta.dir, "../../envoy/internal/dispatch/toolspec", name));
const blockSchemaOutput = resolve(
  import.meta.dir,
  "../../envoy/internal/dispatch/pmdoc/schema_generated.go"
);
const blockSchemaTypes = resolve(import.meta.dir, "../src/block-schema.generated.ts");
const dashboardPagesCopy = resolve(
  import.meta.dir,
  "../../envoy/internal/dispatch/text/dashboard-pages.json"
);
const dispatchFrameOutputs = [
  resolve(import.meta.dir, "../../envoy/internal/contracts/dispatch_frame_generated.go"),
  resolve(import.meta.dir, "../schemas/dispatch-frame.schema.json"),
  resolve(import.meta.dir, "../fixtures/dispatch-frame-verdicts.json"),
];
const historicalTreeShapesOutput = resolve(
  import.meta.dir,
  "../../envoy/internal/dispatch/api/issue_tree_history_fields_generated_test.go"
);
const engineOutputDir = resolve(import.meta.dir, "../../envoy/engineevent");
const engineOutputs = [...new Bun.Glob("engine_*_generated.go").scanSync(engineOutputDir)]
  .sort()
  .map((name) => resolve(engineOutputDir, name));
// Every file the generator writes, so a copy of the whole set is checked and only the hand-edit
// below is stale.
const generated = [
  output,
  envelopeOutput,
  resolve(import.meta.dir, "../src/envelope.generated.ts"),
  resolve(import.meta.dir, "../src/dispatch-engine-events.generated.ts"),
  resolve(import.meta.dir, "../../envoy/listenerwire/native/envelope_generated.go"),
  ...dispatchToolsOutput,
  blockSchemaOutput,
  blockSchemaTypes,
  dashboardPagesCopy,
  ...dispatchFrameOutputs,
  historicalTreeShapesOutput,
  ...engineOutputs,
  resolve(import.meta.dir, "../../daemon/internal/dispatch/keyed_generated.go"),
  resolve(import.meta.dir, "../../envoy/listenerwire/legion_project_token_generated.go"),
  resolve(import.meta.dir, "../../envoy/listenerwire/native/subjects_generated.go"),
  resolve(import.meta.dir, "../../envoy/listenerwire/native/records_generated.go"),
  resolve(import.meta.dir, "../../envoy/listenerwire/native/frames_generated.go"),
];
const generator = resolve(import.meta.dir, "gen-go.ts");
const repoRoot = resolve(import.meta.dir, "../../..");

// Every case here runs `gen-go --check`, which renders each Go file through gofmt and refuses to
// compare without it, so a host with no gofmt is one where these cases say nothing.
const skip = skipWithout("gofmt");

// The image's web stage copies contracts and the document schema, not Go outputs.
// Its Bun dependencies are already installed, and its Bun-only base has no gofmt.
test("gen-go creates missing outputs from the web stage's copied inputs", async () => {
  const root = mkdtempSync(join(tmpdir(), "gen-go-web-stage-"));
  const packageDir = join(root, "packages/contracts");
  const omitted: Record<string, true> = {
    node_modules: true,
    dist: true,
    build: true,
    coverage: true,
    testdata: true,
    ".changes": true,
  };
  try {
    mkdirSync(dirname(packageDir), { recursive: true });
    cpSync(resolve(import.meta.dir, ".."), packageDir, {
      recursive: true,
      filter: (source) => omitted[basename(source)] !== true,
    });
    await Bun.write(
      join(packageDir, "schemas/engine-probe.schema.json"),
      JSON.stringify({
        $defs: {
          EngineProbe: {
            type: "object",
            additionalProperties: false,
            required: ["revision"],
            properties: { revision: { type: "integer" } },
          },
        },
      })
    );
    const blocks = "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json";
    mkdirSync(dirname(join(root, blocks)), { recursive: true });
    cpSync(join(repoRoot, blocks), join(root, blocks));
    // The web stage's install: the root's node_modules and contracts' own (zod and the rest of its
    // dependencies, which Bun's isolated install links into packages/contracts/node_modules alone).
    symlinkSync(join(repoRoot, "node_modules"), join(root, "node_modules"), "dir");
    symlinkSync(
      join(repoRoot, "packages/contracts/node_modules"),
      join(packageDir, "node_modules"),
      "dir"
    );
    const bin = join(root, "bin");
    mkdirSync(bin);
    symlinkSync(process.execPath, join(bin, "bun"));
    expect(existsSync(join(root, "packages/envoy/internal/dispatch/toolspec"))).toBe(false);
    const env = { ...process.env, PATH: bin, GEN_GO_CHECK_ROOT: "" };
    const check = Bun.spawnSync(
      [process.execPath, "run", join(packageDir, "scripts/gen-go.ts"), "--check"],
      { cwd: packageDir, env, stdout: "pipe", stderr: "pipe" }
    );
    expect(check.exitCode).not.toBe(0);
    expect(existsSync(join(root, "packages/envoy/internal/dispatch/toolspec"))).toBe(false);

    const spawned = Bun.spawn([process.execPath, "run", "gen:go"], {
      cwd: packageDir,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    const stderr = await new Response(spawned.stderr).text();
    const exitCode = await spawned.exited;
    expect(stderr).not.toContain("ENOENT");
    expect(exitCode).toBe(0);
    for (const source of generated) {
      const fresh = Bun.file(join(root, relative(repoRoot, source)));
      expect(await fresh.exists()).toBe(true);
      expect(fresh.size).toBeGreaterThan(0);
    }
    expect(
      await Bun.file(join(root, "packages/envoy/engineevent/engine_events_generated.go")).exists()
    ).toBe(true);
    const probe = await Bun.file(
      join(root, "packages/envoy/engineevent/engine_probe_generated.go")
    ).text();
    expect(probe).toContain("type EngineProbe struct");
    expect(probe).toContain('Revision int64 `json:"revision"`');
    for (const dir of ["envoy/internal/contracts", "daemon/internal/engineevent"]) {
      expect(
        await Bun.file(join(root, "packages", dir, "engine_events_generated.go")).exists()
      ).toBe(false);
    }
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}, 120_000);

test.each(["definition", "payload"] as const)(
  "architect rendering rejects unsupported %s keywords",
  (location) => {
    const unsupported = { contains: { type: "string" } };
    const shape = {
      type: "object",
      properties: {
        type: { const: "work.report_recorded" },
        payload: { type: "string", ...(location === "payload" ? unsupported : {}) },
      },
      ...(location === "definition" ? unsupported : {}),
    };
    expect(() => renderArchitectEvents({ "work.report_recorded.architect": shape })).toThrow(
      "work.report_recorded.architect: unsupported keyword contains"
    );
  }
);

test.skipIf(skip)(
  "--check names every stale output and accepts the restored copies",
  async () => {
    const root = mkdtempSync(join(tmpdir(), "gen-go-check-"));
    const copies = new Map<string, string>();
    const check = async () => {
      const spawned = Bun.spawn([process.execPath, generator, "--check"], {
        cwd: repoRoot,
        env: { ...process.env, GEN_GO_CHECK_ROOT: root },
        stderr: "pipe",
        stdout: "ignore",
      });
      const stderr = await new Response(spawned.stderr).text();
      return { stderr, exitCode: await spawned.exited };
    };
    try {
      for (const source of generated) {
        const copy = resolve(root, relative(repoRoot, source));
        const contents = await Bun.file(source).text();
        copies.set(copy, contents);
        mkdirSync(dirname(copy), { recursive: true });
        await Bun.write(copy, `${contents}\n// hand-edited\n`);
      }
      expect(copies.size).toBeGreaterThan(0);

      const stale = await check();
      expect(stale.exitCode).not.toBe(0);
      for (const copy of copies.keys()) {
        expect(stale.stderr).toContain(`${copy} is stale`);
      }

      for (const [copy, contents] of copies) {
        expect(await Bun.file(copy).text()).toBe(`${contents}\n// hand-edited\n`);
        await Bun.write(copy, contents);
      }
      const restored = await check();
      expect(restored.stderr).toBe("");
      expect(restored.exitCode).toBe(0);
    } finally {
      rmSync(root, { force: true, recursive: true });
    }
  },
  120_000
);
