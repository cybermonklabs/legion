import { afterEach, expect, test } from "bun:test";
import { existsSync, readFileSync, readlinkSync, writeFileSync } from "node:fs";
import { createConnection } from "node:net";
import { join } from "node:path";
import { processEnded, processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  cloneShapeTemplate,
  type HeldShapeTemplate,
  handOffTemplate,
  makeShapeTemplate,
  seedBinVariable,
} from "../harness-shape";
import { Supervisor, watchOutput } from "../local-instance-support";

const directory = temporaryDirectories("shape-lease-");
const held: HeldShapeTemplate[] = [];
const starters: AbortController[] = [];
const starting: Promise<HeldShapeTemplate>[] = [];
afterEach(async () => {
  for (const controller of starters.splice(0)) controller.abort();
  await Promise.allSettled(starting.splice(0));
  await Promise.allSettled(held.splice(0).map((handle) => handle.release()));
});

function start(dir: string, env: NodeJS.ProcessEnv): Promise<HeldShapeTemplate> {
  const controller = new AbortController();
  starters.push(controller);
  const pending = makeShapeTemplate(
    "empty",
    "postgres://127.0.0.1/postgres",
    dir,
    env,
    controller.signal
  ).then((value) => {
    held.push(value);
    return value;
  });
  starting.push(pending);
  void pending.catch(() => {});
  return pending;
}

// A real executable whose hand-off and ready line can be gated independently. It does not
// stand in for Postgres: the real CLI proofs use packages/envoy/cmd/dispatch-seed/template_test.go
// and e2e/tools/check-template-lease.ts.
function seedStandIn(dir: string, fault = ""): NodeJS.ProcessEnv {
  const seed = join(dir, "dispatch-seed");
  writeFileSync(
    seed,
    `#!/usr/bin/env python3
import json, os, socket, sys
args = sys.argv[1:]
def arg(name): return args[args.index(name) + 1]
name = "dispatch_shape_empty_0123456789abcdef"
if "--clone-from" in args:
    assert os.environ["DISPATCH_TEST_SLOT_HOLDER"] == os.environ["EXPECTED_SLOT_HOLDER"]
    os.fstat(3)
    print("clone: inherited lease descriptor and slot association", flush=True)
    if os.environ.get("CLONE_GATE"):
        gate = socket.socket(socket.AF_UNIX)
        gate.bind(os.environ["CLONE_GATE"]); gate.listen(1)
        json.dump(dict(pid=os.getpid(), lease=os.readlink("/proc/self/fd/3")), open(os.environ["CLONE_META"], "w"))
        open(os.environ["CLONE_GATE"] + ".listening", "w").write("ready")
        connection, _ = gate.accept()
        assert connection.recv(16) == b"ready"
        connection.close(); gate.close()
    sys.exit(0)
assert "--hold" in args
if os.environ.get("SEED_PID_FILE"):
    open(os.environ["SEED_PID_FILE"], "w").write(str(os.getpid()))
if os.environ.get("FAULT") == "before-ready": sys.exit(7)
out = arg("--template-out")
json.dump(dict(template=name, holder_pid=os.getpid(), slot_holder_pid=int(os.environ.get("DISPATCH_TEST_SLOT_HOLDER") or os.getpid()), found=False, migrated_template="migrated", server="127.0.0.1:5432"), open(out, "w"))
sock = socket.socket(socket.AF_UNIX)
sock.bind(os.environ["READY_SOCKET"])
sock.listen(1)
open(os.environ["READY_SOCKET"] + ".listening", "w").write("ready")
connection, _ = sock.accept()
assert connection.recv(16) == b"ready"
connection.close(); sock.close()
if os.environ.get("FAULT") == "bad-pid":
    json.dump(dict(template=name, holder_pid=1, slot_holder_pid=os.getpid()), open(out, "w"))
print("dispatch-seed: holding shape template " + name + " until stdin closes", flush=True)
sys.stdin.read()
print("holder: stdin EOF", flush=True)
sys.exit(9 if os.environ.get("FAULT") == "bad-release" else 0)
`,
    { mode: 0o700 }
  );
  return {
    ...process.env,
    [seedBinVariable]: seed,
    READY_SOCKET: join(dir, "ready.sock"),
    FAULT: fault,
  };
}

async function ready(env: NodeJS.ProcessEnv): Promise<void> {
  const path = env.READY_SOCKET;
  if (path === undefined) throw new Error("the fixture has no readiness socket");
  await until("the seed's readiness gate", () => existsSync(`${path}.listening`));
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  const socket = createConnection(path);
  socket.once("error", reject);
  socket.once("connect", () => socket.end("ready", resolve));
  await promise;
}

async function handle(fault = ""): Promise<HeldShapeTemplate> {
  const dir = directory();
  const env = seedStandIn(dir, fault);
  const pending = start(dir, env);
  await ready(env);
  const made = await settled("the held template ready line", pending);
  return made;
}

test("a hand-off alone is not readiness; the live handle releases only after successful exit", async () => {
  const dir = directory();
  const env = seedStandIn(dir);
  let resolved = false;
  const pending = start(dir, env).then((value) => {
    resolved = true;
    return value;
  });
  void pending.catch(() => {});
  await until("the valid hand-off before the ready line", () =>
    existsSync(join(dir, "shape-empty.template.json"))
  );
  expect(resolved).toBe(false);
  await ready(env);
  const made = await settled("the live handle", pending);
  expect(made.holderPid).toBeGreaterThan(0);
  expect(processRunning(made.holderPid)).toBe(true);
  await settled("the holder's successful release", made.release());
  expect(processRunning(made.holderPid)).toBe(false);
  await made.release();
});

test("an early holder exit fails startup by name", async () => {
  const dir = directory();
  const env = seedStandIn(dir, "before-ready");
  await expect(start(dir, env)).rejects.toThrow("shape template holder exited 7 before readiness");
});

test("readiness must match the actual holder_pid", async () => {
  const dir = directory();
  const env = seedStandIn(dir, "bad-pid");
  const pending = start(dir, env);
  await ready(env);
  await expect(pending).rejects.toThrow("holder_pid do not match the hand-off");
});

test("release refuses a holder that exited before the caller released it", async () => {
  const made = await handle();
  process.kill(made.holderPid, "SIGTERM");
  await until("the supervisor observing the holder's early exit", () => {
    try {
      made.assertHeld();
      return false;
    } catch {
      return true;
    }
  });
  await expect(made.release()).rejects.toThrow("before release");
});

test("release awaits and reports a failed shared unlock exit", async () => {
  const made = await handle("bad-release");
  await expect(made.release()).rejects.toThrow("shape template holder exited 9 on release");
  expect(processRunning(made.holderPid)).toBe(false);
});

test("a clone inherits only its lease descriptor and preserves a supplied outer slot holder", async () => {
  const dir = directory();
  const env = { ...seedStandIn(dir), DISPATCH_TEST_SLOT_HOLDER: String(process.pid) };
  const pending = start(dir, env);
  await ready(env);
  const made = await pending;
  await cloneShapeTemplate(
    made,
    "postgres://127.0.0.1/clone",
    { ...env, EXPECTED_SLOT_HOLDER: String(process.pid) },
    undefined,
    made
  );
  await made.release();
});

test("Supervisor marks an owned stdin EOF as expected and leaves ordinary stdin ignored", async () => {
  const supervisor = new Supervisor();
  try {
    const running = supervisor.startPiped(
      "owned stdin",
      ["python3", "-c", "import sys; print('ready', flush=True); sys.stdin.read()"],
      process.cwd(),
      process.env,
      { stdin: "pipe" }
    );
    const line = Promise.withResolvers<void>();
    const watched = watchOutput(running, undefined, () => line.resolve());
    await settled("owned stdin readiness", line.promise);
    supervisor.expectExit(running.child);
    running.child.stdin.end();
    expect(await settled("owned stdin EOF", running.exited)).toBe(0);
    await watched.drained;
    const ordinary = supervisor.startPiped(
      "ignored stdin",
      ["python3", "-c", "import sys; assert sys.stdin.read() == ''"],
      process.cwd(),
      process.env
    );
    supervisor.expectExit(ordinary.child);
    const drained = watchOutput(ordinary, undefined, () => {}).drained;
    expect(ordinary.child.stdin).toBeNull();
    expect(await ordinary.exited).toBe(0);
    await drained;
  } finally {
    await supervisor.stop();
  }
});

function cloneProcess(file: string): { readonly pid: number; readonly lease: string } {
  const value: unknown = JSON.parse(readFileSync(file, "utf8"));
  if (
    typeof value !== "object" ||
    value === null ||
    !("pid" in value) ||
    typeof value.pid !== "number" ||
    !Number.isSafeInteger(value.pid) ||
    value.pid <= 0 ||
    !("lease" in value) ||
    typeof value.lease !== "string"
  ) {
    throw new Error(`the clone's process report ${file} has no pid and lease descriptor`);
  }
  return { pid: value.pid, lease: value.lease };
}

test("the harness's inherited descriptor retains the holder after the harness is killed", async () => {
  const dir = directory();
  const cloneGate = join(dir, "clone.sock");
  const cloneMeta = join(dir, "clone.json");
  const seedPid = join(dir, "seed.pid");
  const env = {
    ...seedStandIn(dir),
    CLONE_GATE: cloneGate,
    CLONE_META: cloneMeta,
    SEED_PID_FILE: seedPid,
  };
  const module = JSON.stringify(import.meta.resolve("../harness-shape.ts"));
  const driver = `
import { makeShapeTemplate, cloneShapeTemplate } from ${module};
const template = await makeShapeTemplate("empty", "postgres://127.0.0.1/postgres", ${JSON.stringify(dir)}, process.env);
await cloneShapeTemplate(template, "postgres://127.0.0.1/clone",
  { ...process.env, EXPECTED_SLOT_HOLDER: template.slotHolder }, undefined, template);
await template.release();
`;
  const supervisor = new Supervisor();
  let holderPid: number | undefined;
  let clonePid: number | undefined;
  try {
    const running = supervisor.startPiped(
      "the harness-side lease owner",
      [process.execPath, "--eval", driver],
      process.cwd(),
      env
    );
    const watched = watchOutput(running, undefined, () => {});
    await ready(env);
    await until("the clone holding its inherited descriptor", () =>
      existsSync(`${cloneGate}.listening`)
    );
    const handoff = handOffTemplate(join(dir, "shape-empty.template.json"));
    const clone = cloneProcess(cloneMeta);
    holderPid = handoff.holderPid;
    clonePid = clone.pid;
    running.child.kill("SIGKILL");
    await settled("the harness's SIGKILL exit", running.exited);
    await watched.drained;
    expect(
      processRunning(holderPid),
      "the clone's descriptor keeps the orphaned holder alive"
    ).toBe(true);
    expect(processRunning(clonePid), "the clone remains at its explicit gate").toBe(true);
    expect(readlinkSync(`/proc/${clonePid}/fd/3`)).toBe(clone.lease);
    await ready({ READY_SOCKET: cloneGate });
    await settled("the clone and its last lease descriptor to exit", processEnded(clone.pid));
    await settled("the orphaned holder to observe EOF", processEnded(handoff.holderPid));
  } finally {
    await supervisor.stop();
    if (holderPid === undefined && existsSync(seedPid)) {
      const pid = Number(readFileSync(seedPid, "utf8"));
      if (Number.isSafeInteger(pid) && pid > 0) holderPid = pid;
    }
    if (clonePid === undefined && existsSync(cloneMeta)) {
      clonePid = cloneProcess(cloneMeta).pid;
    }
    for (const pid of [clonePid, holderPid]) {
      if (pid === undefined) continue;
      try {
        process.kill(pid, "SIGKILL");
      } catch {
        // A process whose descriptor ended has already exited.
      }
    }
  }
});
