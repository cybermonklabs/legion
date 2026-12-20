import { afterAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  rmSync,
  statSync,
  symlinkSync,
  watch,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, relative, resolve } from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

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
const blockSchemaTypes = [
  resolve(import.meta.dir, "../generated/block-schema/types.ts"),
  resolve(import.meta.dir, "../generated/block-schema/index.ts"),
];
const dashboardPagesCopy = resolve(
  import.meta.dir,
  "../../envoy/internal/dispatch/text/dashboard-pages.json"
);
const dispatchFrameOutputs = [
  resolve(import.meta.dir, "../../envoy/internal/contracts/dispatch_frame_generated.go"),
  resolve(import.meta.dir, "../generated/dispatch-frame/schema.json"),
  resolve(import.meta.dir, "../fixtures/dispatch-frame-verdicts.json"),
];
const daemonKeyedOutput = resolve(
  import.meta.dir,
  "../../daemon/internal/dispatch/keyed_generated.go"
);
const historicalTreeShapesOutput = resolve(
  import.meta.dir,
  "../../envoy/internal/dispatch/api/issue_tree_history_fields_generated_test.go"
);
// Every file the generator writes.
const generated = [
  output,
  envelopeOutput,
  ...dispatchToolsOutput,
  blockSchemaOutput,
  ...blockSchemaTypes,
  dashboardPagesCopy,
  ...dispatchFrameOutputs,
  daemonKeyedOutput,
  historicalTreeShapesOutput,
];
const questionSchema = resolve(import.meta.dir, "../schemas/dispatch-question.schema.json");
const generator = resolve(import.meta.dir, "gen-go.ts");
const repoRoot = resolve(import.meta.dir, "../../..");

// `--out-root` renders each Go file through the gofmt selected by the root workspace and
// packages/envoy/go.mod, and refuses when that module and a `go` are both there and the toolchain
// cannot be selected. The gofmt on PATH formats only in a tree without that go.mod or on a host
// with no `go`, so a host with no gofmt on PATH is one where these cases say nothing, and the
// refusal needs a `go` to refuse.
const skip = skipWithout("gofmt");
const noGo = skipWithout("go");
const scratch: string[] = [];

afterAll(() => {
  for (const root of scratch) rmSync(root, { force: true, recursive: true });
});

function generate(...args: string[]) {
  const done = Bun.spawnSync({
    cmd: ["bun", generator, ...args],
    cwd: repoRoot,
    stderr: "pipe",
    stdout: "pipe",
  });
  return {
    exitCode: done.exitCode,
    stdout: done.stdout.toString(),
    stderr: done.stderr.toString(),
  };
}

function filesUnder(root: string, dir = ""): string[] {
  return readdirSync(join(root, dir), { withFileTypes: true }).flatMap((entry) => {
    const path = dir === "" ? entry.name : `${dir}/${entry.name}`;
    return entry.isDirectory() ? filesUnder(root, path) : [path];
  });
}

// Listing the outputs formats nothing, so it runs no `go`: neither the PATH's nor a toolchain's.
// Each row runs the generator with a PATH of a directory of its own that holds a link to this Bun,
// and in the second row a `go` that records each call and fails it.
describe("gen-go --list-outputs", () => {
  const bins = temporaryDirectories("gen-go-path-");

  function listWithPath(bin: string) {
    symlinkSync(process.execPath, join(bin, "bun"));
    const done = Bun.spawnSync({
      cmd: [join(bin, "bun"), generator, "--list-outputs"],
      cwd: repoRoot,
      env: { ...process.env, PATH: bin },
      stdout: "pipe",
      stderr: "pipe",
    });
    return {
      exitCode: done.exitCode,
      stdout: done.stdout.toString(),
      stderr: done.stderr.toString(),
    };
  }

  test("lists every output with no go on PATH", () => {
    const listed = listWithPath(bins());
    expect(listed.stderr).toBe("");
    expect(listed.exitCode).toBe(0);
    expect(listed.stdout.split("\n").filter(Boolean).sort()).toEqual(
      generated.map((file) => relative(repoRoot, file)).sort()
    );
  });

  test("starts no go, so a go that fails every call leaves the listing whole", () => {
    const bin = bins();
    const calls = join(bin, "go-calls");
    writeFileSync(join(bin, "go"), `#!/bin/sh\necho "$*" >> ${JSON.stringify(calls)}\nexit 1\n`);
    chmodSync(join(bin, "go"), 0o755);
    const listed = listWithPath(bin);
    expect(listed.stderr).toBe("");
    expect(listed.exitCode).toBe(0);
    expect(listed.stdout.split("\n").filter(Boolean).sort()).toEqual(
      generated.map((file) => relative(repoRoot, file)).sort()
    );
    expect(existsSync(calls)).toBe(false);
  });
});

// Generation can bootstrap missing outputs from a source-only copy of the web stage's inputs.
// This fixture exercises the direct generator with installed Bun dependencies and no Go toolchain.
test("gen-go creates missing outputs from the web stage's copied inputs", async () => {
  const root = mkdtempSync(join(tmpdir(), "gen-go-web-stage-"));
  const packageDir = join(root, "packages/contracts");
  const omitted: Record<string, true> = {
    node_modules: true,
    dist: true,
    generated: true,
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
    expect(existsSync(join(root, "packages/envoy/internal/contracts"))).toBe(false);
    expect(existsSync(join(root, "packages/envoy/internal/dispatch/toolspec"))).toBe(false);
    const env = { ...process.env, PATH: bin };
    const listed = Bun.spawnSync(
      [process.execPath, "run", join(packageDir, "scripts/gen-go.ts"), "--list-outputs"],
      { cwd: packageDir, env, stdout: "pipe", stderr: "pipe" }
    );
    expect(listed.exitCode).toBe(0);
    expect(listed.stdout.toString()).toContain("packages/envoy/internal/contracts/generated.go");
    expect(existsSync(join(root, "packages/envoy/internal/contracts"))).toBe(false);
    expect(existsSync(join(root, "packages/envoy/internal/dispatch/toolspec"))).toBe(false);

    const spawned = Bun.spawn([process.execPath, "scripts/gen-go.ts"], {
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
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}, 120_000);

describe.skipIf(skip)("gen-go", () => {
  // The generator shells out to gofmt, so Bun's 5 s default cannot cover a cold CI runner. The
  // render goes to a scratch root, never over the tree's files, so a constant changed in
  // TypeScript without `bun run contracts` fails here instead of being rewritten in place.
  test("the committed Go contract is what the generator emits, without a question schema", async () => {
    const root = mkdtempSync(join(tmpdir(), "gen-go-out-"));
    scratch.push(root);
    const done = generate("--out-root", root);
    expect(done.stderr).toBe("");
    expect(done.exitCode).toBe(0);
    for (const file of generated) {
      const path = relative(repoRoot, file);
      expect({ path, text: await Bun.file(join(root, path)).text() }).toEqual({
        path,
        text: await Bun.file(file).text(),
      });
    }

    // The envelope's Go mirror is the listener's wire package's, where its clients read it
    // without a server package, and internal/contracts names the same types.
    const envelope = await Bun.file(envelopeOutput).text();
    expect(envelope).toContain(`package listenerwire`);
    expect(envelope).toContain(`type EnvelopeSender struct {
\tSessionID string   \`json:"session_id"\`
\tMachine   string   \`json:"machine,omitempty"\`
\tCwd       string   \`json:"cwd,omitempty"\`
\tTitle     string   \`json:"title,omitempty"\`
\tRoles     []string \`json:"roles,omitempty"\`
}`);
    expect(envelope).toContain(`func (e Envelope) Validate() error {`);
    const source = await Bun.file(output).text();
    expect(source).toContain(`type Envelope = listenerwire.Envelope`);
    expect(source).toContain(`type EnvelopeSender = listenerwire.EnvelopeSender`);
    expect(source).not.toContain(`type Envelope struct`);
    expect(await Bun.file(questionSchema).exists()).toBe(false);
  }, 120_000);

  // `bun run contracts:check` finds an output no register entry names through this list, so the
  // list is every file a full render writes, no more and no fewer.
  test("--list-outputs lists every file a full render writes", () => {
    const root = mkdtempSync(join(tmpdir(), "gen-go-list-"));
    scratch.push(root);
    expect(generate("--out-root", root).exitCode).toBe(0);
    const listed = generate("--list-outputs");
    expect(listed.exitCode).toBe(0);
    const paths = listed.stdout.split("\n").filter(Boolean);
    expect([...paths].sort()).toEqual(filesUnder(root).sort());
    expect([...paths].sort()).toEqual(generated.map((file) => relative(repoRoot, file)).sort());
  }, 120_000);

  test("--only writes the named outputs alone, and refuses one it does not write", () => {
    const root = mkdtempSync(join(tmpdir(), "gen-go-only-"));
    scratch.push(root);
    const one = relative(repoRoot, envelopeOutput);
    expect(generate("--only", one, "--out-root", root).exitCode).toBe(0);
    expect(filesUnder(root)).toEqual([one]);
    const refused = generate("--only", "packages/envoy/nothing.go", "--out-root", root);
    expect(refused.exitCode).not.toBe(0);
    expect(refused.stderr).toContain("gen-go writes no packages/envoy/nothing.go");
  }, 120_000);

  // A second render over an unchanged root changes nothing, so a run of `bun run contracts` beside
  // another one rewrites no file and moves no listing the stamp records. A changed output is
  // replaced whole, and its directory, a Go package whose listing the stamp records, sees no entry
  // but the output itself (the watch would see a temporary file written there, as Go would).
  test("an unchanged output is left alone, and a changed one is replaced with no other entry beside it", async () => {
    const root = mkdtempSync(join(tmpdir(), "gen-go-rewrite-"));
    scratch.push(root);
    const one = relative(repoRoot, output);
    expect(generate("--only", one, "--out-root", root).exitCode).toBe(0);
    const target = join(root, one);
    const first = statSync(target, { bigint: true });
    expect(generate("--only", one, "--out-root", root).exitCode).toBe(0);
    const second = statSync(target, { bigint: true });
    expect([second.ino, second.mtimeNs, second.ctimeNs]).toEqual([
      first.ino,
      first.mtimeNs,
      first.ctimeNs,
    ]);

    const rendered = await Bun.file(target).text();
    writeFileSync(target, "package contracts\n");
    const seen: string[] = [];
    const { promise: done, resolve: replaced } = Promise.withResolvers<void>();
    const watcher = watch(dirname(target), (_event, name) => {
      seen.push(String(name));
      if (name === basename(target)) replaced();
    });
    try {
      expect(generate("--only", one, "--out-root", root).exitCode).toBe(0);
      await done;
    } finally {
      watcher.close();
    }
    expect(await Bun.file(target).text()).toBe(rendered);
    expect([...new Set(seen)]).toEqual([basename(target)]);
    expect(filesUnder(root)).toEqual([one]);
  }, 120_000);

  // Run from a scratch directory, so a flag read as another flag's value (`--out-root --only`)
  // could write nowhere but there.
  test("a flag without its value, or an unknown flag, fails before writing anything", () => {
    const cwd = mkdtempSync(join(tmpdir(), "gen-go-flags-"));
    scratch.push(cwd);
    const one = relative(repoRoot, envelopeOutput);
    for (const [args, named] of [
      [["--out-root", "--only", one], "--out-root"],
      [["--only", one, "--out-root", cwd, "--bogus"], "--bogus"],
    ] as const) {
      const done = Bun.spawnSync({
        cmd: ["bun", generator, ...args],
        cwd,
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr.toString()).toContain(named);
    }
    expect(filesUnder(cwd)).toEqual([]);
  }, 120_000);

  // GOTOOLCHAIN=local keeps a `go` older than the workspace names from switching, and `go env
  // GOROOT` then answers with that older toolchain's root; the generator refuses instead of
  // formatting with a gofmt no file pins. A scratch workspace naming a `go` no host runs stands
  // for the older `go`.
  test.skipIf(noGo)(
    "refuses, writing nothing, where the toolchain packages/envoy names cannot run",
    () => {
      const root = mkdtempSync(join(tmpdir(), "gen-go-toolchain-"));
      scratch.push(root);
      const workspace = join(root, "go.work");
      writeFileSync(
        workspace,
        `go 1.99.0\n\nuse ${JSON.stringify(join(repoRoot, "packages/envoy"))}\n`
      );
      const out = join(root, "out");
      const done = Bun.spawnSync({
        cmd: ["bun", generator, "--only", relative(repoRoot, daemonKeyedOutput), "--out-root", out],
        cwd: repoRoot,
        env: { ...process.env, GOWORK: workspace, GOTOOLCHAIN: "local" },
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(done.exitCode).not.toBe(0);
      expect(done.stderr.toString()).toContain("gen-go: `go list -m` in packages/envoy exited");
      expect(existsSync(out)).toBe(false);
    },
    120_000
  );
});
