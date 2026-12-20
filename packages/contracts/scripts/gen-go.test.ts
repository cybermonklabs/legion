import { describe, expect, test } from "bun:test";
import { cpSync, existsSync, mkdirSync, mkdtempSync, rmSync, symlinkSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, normalize, relative, resolve } from "node:path";
import { skipWithout } from "@legion/test-fixtures/host-tools";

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
const projectKeysOutput = resolve(import.meta.dir, "../../envoy/internal/projectkeys/generated.go");
const envoyDockerfile = resolve(import.meta.dir, "../../envoy/docker/Dockerfile");
// Every file the generator writes, so a copy of the whole set is checked and only the hand-edit
// below is stale.
const generated = [
  output,
  envelopeOutput,
  projectKeysOutput,
  ...dispatchToolsOutput,
  blockSchemaOutput,
  blockSchemaTypes,
  dashboardPagesCopy,
  ...dispatchFrameOutputs,
  historicalTreeShapesOutput,
  resolve(import.meta.dir, "../../daemon/internal/dispatch/keyed_generated.go"),
];
const questionSchema = resolve(import.meta.dir, "../schemas/dispatch-question.schema.json");
const generator = resolve(import.meta.dir, "gen-go.ts");
const repoRoot = resolve(import.meta.dir, "../../..");

// Every case here runs `gen-go --check`, which renders each Go file through gofmt and refuses to
// compare without it, so a host with no gofmt is one where these cases say nothing.
const skip = skipWithout("gofmt");

// The image's web stage copies contracts and the document schema, not Go outputs.
// Its Bun dependencies are already installed, and its Bun-only base has no gofmt.
// webStageCopy lays those inputs out under a fresh root, with an environment whose PATH holds Bun
// alone, as that stage does.
function webStageCopy() {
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
  const env = { ...process.env, PATH: bin, GEN_GO_CHECK_ROOT: "" };
  return { root, packageDir, env };
}

test("gen-go creates missing outputs from the web stage's copied inputs", async () => {
  const { root, packageDir, env } = webStageCopy();
  try {
    expect(existsSync(join(root, "packages/envoy/internal/dispatch/toolspec"))).toBe(false);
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
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}, 120_000);

// The Envoy image's build stage compiles the Go its web stage regenerates, never the committed
// copy in its context, so every file gen:go writes under packages/envoy that the image compiles
// (each one but a test file) has a COPY --from=web line that lands it where the module reads it.
// The files are the ones gen:go writes into a web stage's tree, so a new output joins the
// inventory without an edit here.
test("the Envoy image copies every generated input it compiles from the web stage", async () => {
  const { root, packageDir, env } = webStageCopy();
  try {
    const envoy = join(root, "packages/envoy");
    const everyFile = new Bun.Glob("**/*");
    const inputs = new Set(everyFile.scanSync({ cwd: envoy, onlyFiles: true }));
    const spawned = Bun.spawn([process.execPath, "run", "gen:go"], {
      cwd: packageDir,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    const stderr = await new Response(spawned.stderr).text();
    expect({ exitCode: await spawned.exited, stderr }).toMatchObject({ exitCode: 0 });
    const compiled = [...everyFile.scanSync({ cwd: envoy, onlyFiles: true })].filter(
      (path) => !inputs.has(path) && !path.endsWith("_test.go")
    );
    expect(compiled).not.toEqual([]);

    const copies = [
      ...(await Bun.file(envoyDockerfile).text()).matchAll(
        /^COPY --from=web \/repo\/packages\/envoy\/(\S+) (\S+)$/gm
      ),
    ].map(([, source = "", destination = ""]) => ({ source: new Bun.Glob(source), destination }));
    const uncopied = compiled.filter(
      (path) =>
        !copies.some(
          ({ source, destination }) =>
            source.match(path) &&
            normalize(destination.endsWith("/") ? destination + basename(path) : destination) ===
              path
        )
    );
    expect(uncopied.sort()).toEqual([]);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}, 120_000);

describe.skipIf(skip)("gen-go", () => {
  // The generator shells out to gofmt, so Bun's 5 s default cannot cover a cold CI runner.
  // `--check` compares a fresh render with the committed file and never writes it, so a constant
  // changed in TypeScript without regenerating fails here instead of being rewritten in place.
  test("the committed Go contract is what the generator emits, without a question schema", async () => {
    const process = Bun.spawn(["bun", generator, "--check"], {
      cwd: repoRoot,
      stderr: "pipe",
      stdout: "pipe",
    });
    const stderr = await new Response(process.stderr).text();
    const exitCode = await process.exited;

    expect(stderr).toBe("");
    expect(exitCode).toBe(0);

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

  // Each file the generator writes is checked, so a hand-edit of any of them fails CI naming the
  // file it found stale rather than passing because a sibling file still matches. The hand-edit
  // lands on a copy under GEN_GO_CHECK_ROOT, never on the tracked file this workspace shares.
  for (const stale of generated) {
    test(`a hand-edit of ${relative(repoRoot, stale)} makes --check fail, naming it`, async () => {
      const root = mkdtempSync(join(tmpdir(), "gen-go-check-"));
      const staleCopy = resolve(root, relative(repoRoot, stale));
      try {
        for (const source of generated) {
          const copy = resolve(root, relative(repoRoot, source));
          mkdirSync(dirname(copy), { recursive: true });
          await Bun.write(copy, await Bun.file(source).text());
        }
        await Bun.write(staleCopy, `${await Bun.file(stale).text()}\n// hand-edited\n`);

        const spawned = Bun.spawn(["bun", generator, "--check"], {
          cwd: repoRoot,
          env: { ...process.env, GEN_GO_CHECK_ROOT: root },
          stderr: "pipe",
          stdout: "pipe",
        });
        const stderr = await new Response(spawned.stderr).text();
        const exitCode = await spawned.exited;

        expect(exitCode).not.toBe(0);
        expect(stderr).toContain(`${staleCopy} is stale`);
      } finally {
        rmSync(root, { force: true, recursive: true });
      }
    }, 120_000);
  }
});
