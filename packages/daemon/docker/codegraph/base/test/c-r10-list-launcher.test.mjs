// c-r10-list, the launcher's arms: a real codegraph init through the image's launcher and build lock helper, with
// codegraph-base and the fake engine, in a worktree of a repository that only revision 5 of the list names. Its refresh
// gets revision 4 from the bucket and finds the worktree unlisted; it stops at its final admission read; revision 5
// then appears, as the held list (a second refresh) or in the bucket alone; resumed, it must build nothing, make no
// index and say base-missing. The negative controls run the arms against a copy of the tool (test/mutant.mjs) without
// the final admission read, or whose final admission read takes the local lists alone, and each arm must fail there.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { describe, test } from "node:test";
import { createFileBackend } from "../lib/file-backend.mjs";
import { refreshSources } from "../lib/prepare.mjs";
import { bucketsOf, HISTORY, REPO } from "./flow-helpers.mjs";
import { env, git, HERE, LISTED, repo, tmpdir, writeConfig } from "./helpers.mjs";
import { mutant, REAL } from "./mutant.mjs";
import { pauseAt, reached, release } from "./pause.mjs";
import { initOrIndex, STUB, withStub } from "./stub-argv/rows.mjs";

const [LEGION, AGENT_INFRA] = LISTED.sources;
const CODEGRAPH_DIR = path.join(HERE, "..", "..");

// The image's codegraph as worker.Dockerfile lays it out: the launcher as bin/codegraph (a copy, since it finds
// libexec beside its own real path), the lock helper and CodeGraph's CLI (the argv stub) in libexec, and tool's
// codegraph-base with its intercept in libexec/codegraph-base.
function image(tool) {
  const root = tmpdir("cgb-image.");
  const bin = path.join(root, "bin");
  const libexec = path.join(root, "libexec");
  fs.mkdirSync(bin);
  fs.mkdirSync(path.join(libexec, "codegraph-base"), { recursive: true });
  fs.copyFileSync(path.join(CODEGRAPH_DIR, "codegraph-launcher.sh"), path.join(bin, "codegraph"));
  fs.chmodSync(path.join(bin, "codegraph"), 0o755);
  fs.copyFileSync(
    path.join(CODEGRAPH_DIR, "codegraph-build-lock.py"),
    path.join(libexec, "codegraph-build-lock.py")
  );
  fs.symlinkSync(STUB, path.join(libexec, "codegraph"));
  for (const name of ["codegraph-base", "intercept"])
    fs.symlinkSync(path.join(tool.root, name), path.join(libexec, "codegraph-base", name));
  return {
    codegraph: path.join(bin, "codegraph"),
    lock: path.join(root, "codegraph-full-build.lock"),
  };
}

async function publishList(e, sources) {
  const backend = createFileBackend(bucketsOf(e));
  for (const bucket of ["west", "central"])
    await backend.upload(bucket, "v1/sources.json", { data: Buffer.from(JSON.stringify(sources)) });
}

function heldRevision(e) {
  try {
    return JSON.parse(fs.readFileSync(path.join(e.CODEGRAPH_BASES_STORE, "sources.json"), "utf8"))
      .revision;
  } catch {
    return null;
  }
}

// Starts codegraph init through an image of tool in a worktree of legion, with a bucket pair that holds revision 4
// (agent-infra alone) and an image list of revision 3, and waits until it stops at its final admission read. Returns
// what the arms need: the row's environment, the argv stub's calls, the worktree, the pause, and finished(), which
// resolves with { code, stderr } once the init exits.
async function initAtFinalAdmission(t, tool) {
  const { codegraph, lock } = image(tool);
  const pause = pauseAt("final-admission");
  const stub = withStub(env());
  const e = {
    ...stub.env,
    ...pause.env,
    // The image's list is older than both and names agent-infra alone.
    CODEGRAPH_BASE_CONFIG: writeConfig(tmpdir(), { revision: 3, sources: [AGENT_INFRA] }),
    CODEGRAPH_BASE_NODE: process.execPath,
    CODEGRAPH_BUILD_LOCK: lock,
  };
  // Revision 4 names agent-infra alone; revision 5 adds legion. The bucket holds revision 4 and no base of legion.
  await publishList(e, { revision: 4, sources: [AGENT_INFRA] });
  const { dir, commits } = repo(HISTORY);
  const worktree = path.join(tmpdir(), "worktree");
  git(dir, "worktree", "add", "--quiet", "--detach", worktree, commits[1]);

  const child = spawn(codegraph, ["init", worktree], {
    env: e,
    stdio: ["ignore", "ignore", "pipe"],
  });
  let stderr = "";
  child.stderr.on("data", (chunk) => {
    stderr += chunk;
  });
  const exited = new Promise((resolve) => child.on("exit", (code) => resolve(code)));
  t.after(() => {
    release(pause.dir, "final-admission");
    child.kill("SIGKILL");
  });

  const first = await Promise.race([
    reached(pause.dir, "final-admission", 45_000).then(
      () => "paused",
      () => "no pause"
    ),
    exited.then(() => "exited"),
  ]);
  assert.equal(
    first,
    "paused",
    `codegraph init ended with no final admission read (exit ${await Promise.race([exited, "none"])}); ` +
      `CodeGraph ran ${JSON.stringify(initOrIndex(stub.calls()).map(({ args }) => args[0]))}`
  );
  assert.deepEqual(stub.calls(), [], "CONTROL: nothing ran before the final admission read");
  assert.equal(heldRevision(e), 4, "CONTROL: the init's own refresh installed revision 4");
  return {
    e,
    stub,
    worktree,
    pause,
    finished: async () => ({ code: await exited, stderr }),
  };
}

// What the resumed init must do in a checkout that revision 5 names, with no base: no full build, no index,
// base-missing (exit 3, prepare's code for it).
function assertBaseMissing({ stub, worktree }, { code, stderr }, what) {
  assert.deepEqual(
    initOrIndex(stub.calls()),
    [],
    `the resumed init ran CodeGraph's full build of a checkout that ${what} names`
  );
  assert.ok(
    !fs.existsSync(path.join(worktree, ".codegraph", "codegraph.db")),
    "an index appeared in the worktree"
  );
  assert.match(stderr, new RegExp(`CodeGraph base: base-missing for ${REPO} `), stderr);
  assert.equal(code, 3, stderr);
}

// Revision 5 becomes the held list (a second refresh) while the init waits; then the bucket goes away.
async function heldArm(t, tool) {
  const paused = await initAtFinalAdmission(t, tool);
  const { e, pause } = paused;
  await publishList(e, { revision: 5, sources: [LEGION, AGENT_INFRA] });
  assert.equal((await refreshSources(e, { timeoutMs: 2000 })).sources.revision, 5);
  assert.equal(heldRevision(e), 5);
  fs.renameSync(bucketsOf(e), `${bucketsOf(e)}.gone`);
  release(pause.dir, "final-admission");

  assertBaseMissing(paused, await paused.finished(), "the held list");
}

// Revision 5 reaches the bucket alone while the init waits: no second refresh, so the pod store still holds revision 4.
async function bucketArm(t, tool) {
  const paused = await initAtFinalAdmission(t, tool);
  const { e, pause } = paused;
  await publishList(e, { revision: 5, sources: [LEGION, AGENT_INFRA] });
  assert.equal(heldRevision(e), 4, "CONTROL: nothing but the bucket holds revision 5");
  release(pause.dir, "final-admission");

  assertBaseMissing(paused, await paused.finished(), "the bucket's list");
}

const FINAL_READ = "where = classify(root, await finalSources(env), env);";
const DEFECTS = {
  noFinalRead: () => mutant({ file: "lib/intercept.mjs", from: FINAL_READ, to: "" }),
  localFinalRead: () =>
    mutant({
      file: "lib/intercept.mjs",
      from: FINAL_READ,
      to: "where = classify(root, localSources(env, loadConfig(env)), env);",
    }),
};

// Each arm runs in an image, a pod store, a bucket pair and a build lock of its own, so the four run at once.
describe("c-r10-list launcher arms", { concurrency: 4 }, () => {
  test("codegraph init builds nothing when revision 5 becomes the held list before its final admission read", (t) =>
    heldArm(t, REAL));

  test("codegraph init builds nothing when revision 5 reaches only the bucket before its final admission read", (t) =>
    bucketArm(t, REAL));

  test("NEGATIVE CONTROL: without the final admission read, the held list's arm fails", (t) =>
    assert.rejects(heldArm(t, DEFECTS.noFinalRead()), {
      message: /the resumed init ran CodeGraph's full build of a checkout that the held list names/,
    }));

  test("NEGATIVE CONTROL: with a final admission read of the local lists alone, the bucket's arm fails", (t) =>
    assert.rejects(bucketArm(t, DEFECTS.localFinalRead()), {
      message:
        /the resumed init ran CodeGraph's full build of a checkout that the bucket's list names/,
    }));
});
