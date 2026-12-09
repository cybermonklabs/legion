/** Real consumer proofs, run explicitly where PostgreSQL with pgvector exists.
 *  The ordinary harness unit lane starts no PostgreSQL and does not run this driver. */
import assert from "node:assert/strict";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { createServer, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  pgBinVariable,
  pgImageVariable,
  type StackDatabase,
  stackPostgres,
} from "../harness-postgres";
import { cloneShapeTemplate, handOffTemplate, makeShapeTemplate } from "../harness-shape";
import { shapeVariable } from "../shape-names";

/** The wrapper gates the real stop before it can touch the running template cluster. */
async function privateProvider(dir: string, signal: AbortSignal): Promise<void> {
  const bin = process.env[pgBinVariable];
  assert(bin !== undefined, "the private-provider smoke requires DISPATCH_E2E_PG_BIN");
  const wrapped = join(dir, "bin");
  mkdirSync(wrapped);
  symlinkSync(join(bin, "initdb"), join(wrapped, "initdb"));
  const gatePath = join(dir, "stop.sock");
  const templateData = join(dir, "template", "pgdata");
  writeFileSync(
    join(wrapped, "pg_ctl"),
    `#!/usr/bin/env python3
import os, socket, sys
args = sys.argv[1:]
if "stop" in args and args[args.index("-D") + 1] == ${JSON.stringify(templateData)}:
    gate = socket.socket(socket.AF_UNIX)
    gate.connect(${JSON.stringify(gatePath)})
    gate.sendall(b"before-stop\\n")
    assert gate.recv(32) == b"continue\\n"
    gate.close()
os.execv(${JSON.stringify(join(bin, "pg_ctl"))}, ["pg_ctl"] + args)
`,
    { mode: 0o700 }
  );
  const boundary = Promise.withResolvers<Socket>();
  const gate = createServer((socket) => {
    socket.once("data", () => boundary.resolve(socket));
    socket.once("error", boundary.reject);
  });
  const listening = Promise.withResolvers<void>();
  gate.once("error", listening.reject);
  gate.listen(gatePath, listening.resolve);
  await listening.promise;
  let database: StackDatabase | undefined;
  let pending: Promise<StackDatabase> | undefined;
  let stopped: Socket | undefined;
  try {
    const env = {
      ...process.env,
      [pgBinVariable]: wrapped,
      [pgImageVariable]: undefined,
      [shapeVariable]: "empty",
    };
    const provider = stackPostgres({ dir, env, run: "held-smoke", stacks: 1 });
    assert(provider !== undefined, "no private binaries provider");
    pending = provider.start(0, signal);
    stopped = await Promise.race([
      boundary.promise,
      pending.then(() => {
        throw new Error("the provider restarted without the pre-stop barrier");
      }),
    ]);
    const handoff = handOffTemplate(join(dir, "shape-empty.template.json"));
    const originalPid = Number(
      readFileSync(join(templateData, "postmaster.pid"), "utf8").split("\n")[0]
    );
    assert(Number.isSafeInteger(originalPid) && originalPid > 0, "no running template postmaster");
    process.kill(originalPid, 0);
    assert(
      existsSync(join(templateData, "PG_VERSION")),
      "the template moved before the stop barrier"
    );
    assert(!existsSync(join(dir, "worker-0", "pgdata")), "the stack moved before the stop barrier");
    try {
      assert.throws(
        () => process.kill(handoff.holderPid, 0),
        { code: "ESRCH" },
        "the holder must exit while the original postmaster is still running, before the real stop"
      );
      console.log(
        `check-template-lease: pre-stop barrier: holder ${handoff.holderPid} exited; original postmaster ${originalPid} live; template not moved`
      );
    } finally {
      stopped.end("continue\n");
    }
    database = await pending;
    const restartedPid = Number(
      readFileSync(join(dir, "worker-0", "pgdata", "postmaster.pid"), "utf8").split("\n")[0]
    );
    assert.notEqual(restartedPid, originalPid, "the run-local cluster did not restart");
    const shaped = database.shape;
    assert(shaped !== undefined, "the private template has no shape");
    await cloneShapeTemplate(shaped, database.url, env, signal);
    console.log(
      `check-template-lease: restarted postmaster ${restartedPid}; real private-provider clone passed`
    );
  } finally {
    if (stopped !== undefined && !stopped.writableEnded) stopped.end("continue\n");
    gate.close();
    // Await startup too: a failed boundary assertion must not leave the restarted server behind.
    database ??= await pending?.catch(() => undefined);
    if (database !== undefined) await database.stop(true);
  }
}

/** Exercise the actual JS hand-off consumer against the existing one-slot budget. */
async function slotOwners(dir: string, signal: AbortSignal): Promise<void> {
  const server = process.env.DISPATCH_TEST_DATABASE_URL;
  assert(server !== undefined, "the slot-owner smoke requires DISPATCH_TEST_DATABASE_URL");
  const budget = join(dir, "budget");
  mkdirSync(budget);
  const base = { ...process.env, TMPDIR: budget, DISPATCH_TEST_SLOTS: "1" };
  const target = new URL(server);
  target.pathname = `/held_owner_${process.pid}`;
  for (const [name, inherited] of [
    ["stale", "2147483647"],
    ["invalid", "not-a-pid"],
    ["live-nonholder", String(process.pid)],
  ] as const) {
    const caseDir = join(dir, name);
    mkdirSync(caseDir);
    const env = { ...base, DISPATCH_TEST_SLOT_HOLDER: inherited };
    const holder = await makeShapeTemplate("empty", server, caseDir, env, signal);
    try {
      // Clone first: the old consumer must fail on the occupied budget, not just a field assertion.
      await cloneShapeTemplate(
        holder,
        target.href,
        { ...env, DISPATCH_SEED_BOUND_SCALE: "0.1" },
        signal,
        holder
      );
      assert.equal(
        holder.slotHolder,
        String(holder.holderPid),
        `${name}: the actual seed owns the slot`
      );
      console.log(
        `check-template-lease: ${name} inherited owner ${inherited}; resolved seed ${holder.slotHolder}; one-slot consumer clone passed`
      );
      const nestedDir = join(caseDir, "nested");
      mkdirSync(nestedDir);
      // A real outer owner's current lock must survive another seed's hand-off.
      const nested = await makeShapeTemplate(
        "empty",
        server,
        nestedDir,
        { ...env, DISPATCH_TEST_SLOT_HOLDER: holder.slotHolder },
        signal
      );
      try {
        await cloneShapeTemplate(
          nested,
          target.href,
          { ...env, DISPATCH_SEED_BOUND_SCALE: "0.1" },
          signal,
          nested
        );
        assert.equal(
          nested.slotHolder,
          holder.slotHolder,
          "the valid actual outer owner must survive the hand-off"
        );
        assert.notEqual(nested.holderPid, holder.holderPid);
        console.log(
          `check-template-lease: valid outer ${holder.slotHolder} retained by seed ${nested.holderPid}; one-slot consumer clone passed`
        );
      } finally {
        await nested.release();
      }
    } finally {
      await holder.release();
    }
  }
}

async function main(): Promise<void> {
  const dir = mkdtempSync(join(tmpdir(), "template-lease-"));
  const stopping = new AbortController();
  const stop = (): void => stopping.abort();
  process.once("SIGINT", stop);
  process.once("SIGTERM", stop);
  try {
    if (process.argv.includes("--slot-owners")) await slotOwners(dir, stopping.signal);
    else await privateProvider(dir, stopping.signal);
  } finally {
    process.removeListener("SIGINT", stop);
    process.removeListener("SIGTERM", stop);
    rmSync(dir, { recursive: true, force: true });
  }
}

try {
  await main();
} catch (error) {
  console.error(`check-template-lease: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
}
