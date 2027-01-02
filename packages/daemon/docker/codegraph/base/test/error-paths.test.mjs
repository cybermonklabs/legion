// Rows for what the tool prints of an error: pod logs may hold the repository, commit, generation, engine, Job name,
// bucket, counts, HTTP status and exit codes, and never an error's raw message, which can name an absolute path (a
// missing module, an unreadable file). Each row makes one kind of printing site meet an error whose message names an
// absolute path under the row's own directory, checks that the error happened (CONTROL), and requires the output to
// name neither that path nor any other absolute path.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { objectNames } from "../lib/model.mjs";
import { bucketsOf, ENGINE, HISTORY, ID, publish, REPO } from "./flow-helpers.mjs";
import { env, FAKE_ENGINE, repo, run, TOOL, tmpdir } from "./helpers.mjs";
import { mutant } from "./mutant.mjs";

// An absolute path: a / at the start of the text or after a space, quote, bracket, = or comma (a gs:// or https://
// URL's // follows a colon), or a file:// URL.
const ABSOLUTE = /(?:^|[\s'"`(=,[{])\/(?!\/)[^\s'"`)\],}]+|file:\/\/\//m;

function assertNoPath(output, injected, what) {
  assert.ok(!output.includes(injected), `${what} printed the path ${injected}:\n${output}`);
  const found = output.match(ABSOLUTE);
  assert.equal(found, null, `${what} printed an absolute path (${found?.[0]}):\n${output}`);
}

// A configuration path that does not exist, under a directory of the row's own.
function absentConfig() {
  return path.join(tmpdir("cgb-absent."), "nowhere", "config.json");
}

describe("errors print a stable code, never an absolute path", { concurrency: 4 }, () => {
  test("the top-level catch: classify with a configuration file that does not exist", () => {
    const config = absentConfig();
    const result = run(["classify", tmpdir()], env({ CODEGRAPH_BASE_CONFIG: config }));
    assert.equal(
      result.code,
      2,
      `CONTROL: classify fails without its configuration: ${result.stderr}`
    );
    assert.match(result.stderr, /ENOENT/, "CONTROL: the error is the missing file's");
    assertNoPath(result.stdout + result.stderr, config, "classify");
  });

  test("the top-level catch: a command whose module is missing", () => {
    const copy = mutant();
    const missing = path.join(copy.root, "lib", "count.mjs");
    fs.rmSync(missing);
    const result = spawnSync(
      process.execPath,
      [
        "--disable-warning=ExperimentalWarning",
        copy.tool,
        "count-full-builds",
        "--since",
        new Date().toISOString(),
      ],
      { env: env(), encoding: "utf8" }
    );
    assert.equal(
      result.status,
      2,
      `CONTROL: the command fails without its module: ${result.stderr}`
    );
    assert.match(
      result.stderr,
      /^codegraph-base: /,
      "CONTROL: the top-level catch printed the error"
    );
    assertNoPath(result.stdout + result.stderr, missing, "count-full-builds");
    assert.match(result.stderr, /ERR_MODULE_NOT_FOUND/, "the error's stable code is missing");
  });

  test("check's reason: a configuration file that does not exist", () => {
    const config = absentConfig();
    const result = run(["check", tmpdir()], env({ CODEGRAPH_BASE_CONFIG: config }));
    assert.equal(
      result.code,
      2,
      `CONTROL: check fails without its configuration: ${result.stderr}`
    );
    assert.equal(result.json?.state, "error", result.stdout);
    assertNoPath(result.stdout + result.stderr, config, "check");
    assert.equal(result.json.reason, "ENOENT", "the reason is the error's code");
  });

  test("prepare's receipt: a configuration file that does not exist", () => {
    const config = absentConfig();
    const result = run(["prepare", tmpdir()], env({ CODEGRAPH_BASE_CONFIG: config }));
    assert.equal(
      result.code,
      2,
      `CONTROL: prepare fails without its configuration: ${result.stderr}`
    );
    assert.equal(result.json?.state, "error", result.stdout);
    assert.match(result.json.reason, /ENOENT/, "CONTROL: the reason is the missing file's");
    assertNoPath(result.stdout + result.stderr, config, "prepare");
  });

  test("a build storage error: the index of one bucket cannot be read", () => {
    const e = env();
    const { dir, commits } = repo(HISTORY);
    // west's index object is a symbolic link to itself: reading it fails with ELOOP, whose message names the path.
    const index = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
    const looped = path.join(bucketsOf(e), "west", "objects", index);
    fs.mkdirSync(path.dirname(looped), { recursive: true });
    fs.symlinkSync(looped, looped);
    const result = publish(e, dir, commits[0]);
    assert.equal(result.code, 1, `CONTROL: the build fails in one bucket: ${result.stderr}`);
    assert.equal(result.json?.buckets?.["us-west1"]?.result, "failed", result.stdout);
    assert.equal(result.json?.buckets?.["us-central1"]?.result, "published", result.stdout);
    assert.match(
      result.stderr,
      /cannot read the index in west: ELOOP/,
      "CONTROL: the failure is west's read"
    );
    assertNoPath(result.stdout + result.stderr, bucketsOf(e), "build");
  });

  test("a build storage error: an index entry names an object whose name is an absolute path (review 3, pass 4)", async () => {
    const e = env();
    const { dir, commits } = repo(HISTORY);
    // west's index lists an entry whose object names are an absolute path: the file backend refuses such a name, and
    // its error names it.
    const marker = path.join(tmpdir("cgb-absent."), "PRIVATE-PATH-MARKER", "manifest.json");
    const index = objectNames(REPO, ID, ENGINE, "00000000-0000-4000-8000-000000000000").index;
    const entry = {
      repositoryId: ID,
      generation: "00000000-0000-4000-8000-00000000000b",
      commit: "f".repeat(40),
      runSequence: 1,
      manifest: { object: marker, objectGeneration: 1 },
      database: { object: marker, objectGeneration: 1 },
      withdrawn: false,
    };
    await createFileBackend(bucketsOf(e)).upload(
      "west",
      index,
      { data: Buffer.from(JSON.stringify({ entries: [entry], withdrawn: [], retired: [] })) },
      { ifGenerationMatch: 0 }
    );
    const result = publish(e, dir, commits[0]);
    assert.equal(result.code, 1, `CONTROL: the build fails in one bucket: ${result.stderr}`);
    assert.equal(result.json?.buckets?.["us-west1"]?.result, "failed", result.stdout);
    assert.equal(result.json?.buckets?.["us-central1"]?.result, "published", result.stdout);
    assert.match(
      result.stderr,
      /cannot read the index in west: /,
      "CONTROL: the failure is west's read"
    );
    assert.ok(
      !`${result.stdout}${result.stderr}`.includes("PRIVATE-PATH-MARKER"),
      `build printed the marker:\n${result.stderr}`
    );
    assertNoPath(result.stdout + result.stderr, marker, "build");
  });

  test("intercept: CodeGraph's CLI does not exist", () => {
    const cli = path.join(tmpdir("cgb-absent."), "nowhere", "codegraph");
    const result = spawnSync(
      process.execPath,
      ["--disable-warning=ExperimentalWarning", TOOL, "intercept", "status"],
      { env: env({ CODEGRAPH_BASE_CLI: cli }), encoding: "utf8" }
    );
    assert.equal(result.status, 127, `CONTROL: intercept cannot run the CLI: ${result.stderr}`);
    assert.match(result.stderr, /ENOENT/, "CONTROL: the error is the missing CLI's");
    assertNoPath(result.stdout + result.stderr, cli, "intercept");
  });

  test("trigger's argument error: an argument that is a path", () => {
    const argument = path.join(tmpdir("cgb-absent."), "nowhere", "flag");
    const result = run(["trigger", "--once", argument], env());
    assert.equal(result.code, 2, `CONTROL: trigger refuses the argument: ${result.stderr}`);
    assert.match(
      result.stderr,
      /trigger: unknown argument/,
      "CONTROL: the refusal is the argument's"
    );
    assertNoPath(result.stdout + result.stderr, argument, "trigger");
  });

  test("a build refusal that names its argument: an argument that is a path", () => {
    const argument = path.join(tmpdir("cgb-absent."), "nowhere", "flag");
    const result = run(["build", argument], env());
    assert.equal(result.code, 2, `CONTROL: build refuses the argument: ${result.stderr}`);
    assert.match(result.stderr, /unknown build argument/, "CONTROL: the refusal is the argument's");
    assertNoPath(result.stdout + result.stderr, argument, "build");
  });

  // withdraw (which the trigger's Jobs run with --reason), gate, engine, count-engines and marks: an unknown argument
  // is refused by its position, never by its text.
  for (const command of ["withdraw", "gate", "engine", "count-engines", "marks"])
    test(`${command}'s argument error: an unknown argument that is a path`, () => {
      const argument = path.join(tmpdir("cgb-absent."), "nowhere", "flag");
      const result = run([command, argument], env());
      assert.equal(result.code, 2, `CONTROL: ${command} refuses the argument: ${result.stderr}`);
      assert.match(
        result.stderr,
        /unknown argument at position 1/,
        "CONTROL: the refusal is the argument's"
      );
      assertNoPath(result.stdout + result.stderr, argument, command);
    });

  test("classify's reason: a checkout path that is a file", () => {
    const file = path.join(tmpdir("cgb-file."), "checkout");
    fs.writeFileSync(file, "");
    const result = run(["classify", file], env());
    assert.equal(result.code, 2, `CONTROL: classify refuses a file: ${result.stdout}`);
    assert.equal(result.json?.state, "error", result.stdout);
    assertNoPath(result.stdout + result.stderr, file, "classify");
    assert.equal(result.json.reason, "not-a-directory", "the reason is the error's code");
  });

  test("the top-level catch: a configuration file without its lists", () => {
    const config = path.join(tmpdir("cgb-config."), "config.json");
    fs.writeFileSync(config, "{}\n");
    const result = run(["classify", tmpdir()], env({ CODEGRAPH_BASE_CONFIG: config }));
    assert.equal(result.code, 2, `CONTROL: classify fails without lists: ${result.stderr}`);
    assert.match(
      result.stderr,
      /^codegraph-base: /,
      "CONTROL: the top-level catch printed the error"
    );
    assertNoPath(result.stdout + result.stderr, config, "classify");
    assert.match(result.stderr, /^codegraph-base: config-incomplete$/m, "the error's code");
  });

  test("prepare's receipt: a backend that is a path", () => {
    const backend = path.join(tmpdir("cgb-absent."), "nowhere", "buckets");
    const result = run(["prepare", tmpdir()], env({ CODEGRAPH_BASES_BACKEND: backend }));
    assert.equal(result.code, 2, `CONTROL: prepare refuses the backend: ${result.stdout}`);
    assert.equal(result.json?.state, "error", result.stdout);
    assertNoPath(result.stdout + result.stderr, backend, "prepare");
    assert.equal(result.json.reason, "unknown-backend", "the reason is the error's code");
  });

  test("prepare's receipt: an engine whose version cannot be read", () => {
    const engine = path.join(tmpdir("cgb-engine."), "engine");
    fs.cpSync(FAKE_ENGINE, engine, { recursive: true });
    fs.writeFileSync(path.join(engine, "package.json"), "{}\n");
    const { dir } = repo(HISTORY);
    const e = env();
    const whole = run(["prepare", dir], e);
    assert.equal(
      whole.json?.state,
      "base-missing",
      `CONTROL: with its engine whole, prepare runs: ${whole.stdout}`
    );
    const result = run(["prepare", dir], { ...e, CODEGRAPH_BASE_ENGINE_ROOT: engine });
    assert.equal(result.code, 2, `CONTROL: prepare cannot read the engine: ${result.stdout}`);
    assert.equal(result.json?.state, "error", result.stdout);
    assertNoPath(result.stdout + result.stderr, engine, "prepare");
    assert.equal(result.json.reason, "engine-unreadable", "the reason is the error's code");
  });

  test("CONTROL: a path the check must catch", () => {
    for (const output of [
      "open '/work/x/config.json'",
      "at /opt/codegraph/node",
      "file:///tmp/x",
      '"/a/b"',
    ]) {
      assert.throws(
        () => assertNoPath(output, "\0", "control"),
        /printed an absolute path/,
        output
      );
    }
    for (const output of [
      "gs://west/v1/sources.json",
      "https://github.com/cybermonklabs/legion.git",
      "host/owner/name",
    ])
      assertNoPath(output, "\0", "control");
  });
});
