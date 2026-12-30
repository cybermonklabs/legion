import assert from "node:assert/strict";
import { appendFileSync, existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { freeze, inspect, signal } from "./host-records-codex-process";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piRow, piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, present, record, rowText, until } from "./host-records-runtime";

const LEASE_EXPIRY_MS = 30_000;
const QUIET_MS = 15_000;
const GATE = "old-host-gate.ts";
/** The negative control: the old host gets its lease back before it goes on, so that the lease refuses nothing. */
const RECLAIMS = process.env.HOST_RECORDS_OLD_HOST_RECLAIMS === "1";

type Append = [path: string, line: string, ...rest: unknown[]];
interface GatedManager {
  ensureOnDisk(): Promise<void>;
  flushSyncThenConfirm(): Promise<void> | undefined;
  getStorage(): { _queueAppend(...append: Append): Promise<void> };
}
interface ExtensionApi {
  on(
    event: "session_start",
    handler: (event: unknown, context: { readonly sessionManager: GatedManager }) => Promise<void>
  ): void;
}
interface Lease {
  readonly holder: string;
  readonly pid: number;
  readonly acquiredAt: number;
  readonly ageMs: number;
}
interface Holder {
  readonly pid: number;
  readonly lease: Lease;
}
interface Sent {
  readonly words: string;
  readonly delivery: Json;
}

const GATE_IMPORT = 'import { appendFileSync, existsSync } from "node:fs";';

/** Holds the old host's save of the message's line, and each later save of that journal behind it. Runs in Oh My Pi from its own source text, so of this module's names it can use only those that `GATE_IMPORT` gives it. */
function holdLine(pi: ExtensionApi): void {
  pi.on("session_start", async (_event, { sessionManager }) => {
    const proof = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
    const words = process.env.HOST_RECORDS_HELD_WORDS;
    if (!proof || !words) throw new Error("The gate has no proof directory or no words");
    const note = (row: object): void =>
      appendFileSync(
        `${proof}/held-line.jsonl`,
        `${JSON.stringify({ at: Date.now(), pid: process.pid, ...row })}\n`
      );
    const untilThere = async (name: string): Promise<void> => {
      while (!existsSync(`${proof}/${name}`)) await Bun.sleep(20);
    };
    const hold = async (): Promise<void> => {
      await untilThere("hold-line");
      await sessionManager.ensureOnDisk();
      await sessionManager.flushSyncThenConfirm();
      const storage = sessionManager.getStorage();
      const queue = storage._queueAppend.bind(storage);
      let held: { readonly path: string; readonly opened: Promise<void> } | undefined;
      let count = 0;
      storage._queueAppend = (...append) => {
        const [path, line] = append;
        if (held === undefined) {
          if (!line.includes(words)) return queue(...append);
          held = { path, opened: untilThere("open-line") };
        } else if (held.path !== path) return queue(...append);
        const { opened } = held;
        const number = count++;
        note({ event: "held", number, path, line });
        const saved = (async () => {
          await opened;
          try {
            await queue(...append);
          } catch (error) {
            const name = error instanceof Error ? error.name : "";
            note({ event: "refused", number, name, message: String(error) });
            throw error;
          }
          note({ event: "saved", number });
        })();
        void saved.catch(() => undefined);
        return saved;
      };
      note({ event: "armed" });
    };
    void hold().catch((error: unknown) => note({ event: "failed", message: String(error) }));
  });
}

function gateRows(host: PiHost): Json[] {
  const rows = jsonl(present(join(host.root, "proof", "held-line.jsonl")));
  assert.deepEqual(
    rows.filter(({ event }) => event === "failed"),
    [],
    "The gate in the old host failed"
  );
  return rows;
}

function heldEntries(host: PiHost): Json[] {
  return gateRows(host).flatMap(({ event, line }) => (event === "held" ? piEntries(line) : []));
}

async function leaseOf(host: PiHost): Promise<Lease> {
  const rows = await host.sql(
    `select row_to_json(t) from (select holder, pid, acquired_at as "acquiredAt", (extract(epoch from clock_timestamp()) * 1000)::bigint - heartbeat_at as "ageMs" from public.omp_session_leases where session_id='${host.id}') t`
  );
  assert.equal(rows.length, 1, `The session database holds ${rows.length} leases of ${host.id}`);
  return rows[0] as Lease;
}

/** Starts a host whose journal is stored and settled, sends it the message, and waits until the message's line and the agent's answer wait at the gate. */
async function heldBeforeTheLine(
  scenarios: PiScenarios,
  dir: string
): Promise<{ readonly host: PiHost; readonly state: Json; readonly sent: Sent }> {
  const { relay, door } = scenarios;
  const words = piTag("held-in-the-old-host");
  const host = scenarios.pi(dir, {
    storage: "sql",
    environment: { HOST_RECORDS_HELD_WORDS: words },
  });
  host.files[GATE] = `${GATE_IMPORT}\nexport default ${holdLine.toString()};\n`;
  host.extensionsBefore = [join(host.root, GATE)];
  await host.start();
  const warm = piTag("saved-before-the-gate");
  await relay.done(await scenarios.send(host, warm));
  await scenarios.shown(host, warm);
  const state = await host.state();
  writeFileSync(join(host.root, "proof", "hold-line"), "");
  await until("the gate to stand", () => gateRows(host).find(({ event }) => event === "armed"));

  const delivery = await scenarios.send(host, words);
  await until(
    "the agent's answer to wait behind the message's line",
    () =>
      heldEntries(host).find(
        ({ type, message }) => type === "message" && message?.role === "assistant"
      ),
    120_000,
    () => gateRows(host)
  );
  const first = gateRows(host).find(({ event }) => event === "held")!;
  assert.equal(first.path, state.transcript, "The gate holds a save of another journal");
  assert(
    piEntries(first.line).some((entry) => {
      const row = piRow(entry, host.id);
      return row?.card === true && rowText(row).includes(words);
    }),
    "The first save at the gate does not hold the message's card"
  );
  assert(door.requests(words).length > 0, "The agent did not read the message");
  const { event_id } = JSON.parse(delivery.data) as Json;
  const notes = (await scenarios.records(host, "hand-over")).filter(
    ({ payload }) => payload.identity.eventId === event_id
  );
  assert.equal(notes.length, 1, "The old host has no saved note that it hands the message over");
  await assertUnsaved(scenarios, host, { words, delivery });
  return { host, state, sent: { words, delivery } };
}

async function assertUnsaved(
  scenarios: PiScenarios,
  host: PiHost,
  { words, delivery }: Sent
): Promise<void> {
  assert.deepEqual(
    await scenarios.rows(host, words),
    [],
    "The message's line was saved past the gate"
  );
  scenarios.relay.assertHeld(delivery);
}

/** Starts the replacement once the frozen host's lease has run out, and returns what the replacement holds. */
async function replaced(
  host: PiHost,
  old: { readonly state: Json; readonly lease: Lease; readonly path: string }
): Promise<Holder> {
  const expired = await until(
    "the frozen host's lease to run out",
    async () => {
      const lease = await leaseOf(host);
      assert.equal(lease.holder, old.lease.holder, "The lease changed hands before it ran out");
      if (lease.ageMs > LEASE_EXPIRY_MS) return lease;
      await Bun.sleep(1_000);
      return undefined;
    },
    90_000
  );
  host.extensionsBefore = [];
  await host.start(true);
  const { pid, session, transcript } = await host.state();
  assert.notEqual(pid, old.state.pid);
  assert.deepEqual(
    { session, transcript, path: await host.sqlTranscriptPath() },
    { session: host.id, transcript: old.state.transcript, path: old.path },
    "The replacement did not take over the same session and journal"
  );
  const lease = await leaseOf(host);
  assert.equal(lease.pid, pid, "The replacement does not hold the lease");
  assert.notEqual(lease.holder, old.lease.holder);
  assert(lease.acquiredAt > old.lease.acquiredAt);
  record(join(host.dir, "old-host-fence.jsonl"), {
    at: Date.now(),
    old: { pid: old.state.pid, lease: old.lease, expired },
    replacement: { pid, lease },
    path: old.path,
  });
  return { pid, lease };
}

/** Fails unless the conversation has the message once, from the replacement, with the line that it may be a repeat. */
async function shownOnce(
  scenarios: PiScenarios,
  host: PiHost,
  { words, delivery }: Sent,
  when: string
): Promise<void> {
  const rows = await scenarios.rows(host, words);
  assert.deepEqual(
    rows.map((row) => saysItMayBeARepeat(rowText(row))),
    [true],
    `The conversation does not have the message once, with the line that it may be a repeat, ${when}`
  );
  const held = new Set(heldEntries(host).map(({ id }) => id));
  assert.deepEqual(
    piEntries(await host.journal()).filter(({ id }) => held.has(id)),
    [],
    `The journal has a line that the old host had not saved, ${when}`
  );
  const { outcome } = (await scenarios.committed(host, delivery)).payload;
  assert.equal(
    (outcome.effect?.row ?? outcome.row)?.location.entryId,
    rows[0]!.uuid,
    `The record does not name the replacement's line ${when}`
  );
}

/** Puts the old host's lease back in place of the replacement's, with a heartbeat of now. */
async function giveBack(host: PiHost, old: Lease, replacement: Lease): Promise<void> {
  await host.sql(
    `update public.omp_session_leases set holder='${old.holder}', pid=${old.pid}, acquired_at=${old.acquiredAt}, heartbeat_at=(extract(epoch from clock_timestamp()) * 1000)::bigint where session_id='${host.id}' and holder='${replacement.holder}'`
  );
  const lease = await leaseOf(host);
  assert.equal(lease.holder, old.holder, "The old host did not get its lease back");
  assert(lease.ageMs < LEASE_EXPIRY_MS, "The lease that the old host got back has run out");
  record(join(host.dir, "old-host-fence.jsonl"), { at: Date.now(), givenBack: lease });
}

/** Lets the old host go on, and returns how its save of the message's line ended. */
async function goesOn(
  scenarios: PiScenarios,
  host: PiHost,
  old: Holder,
  replacement: Holder,
  { words }: Sent
): Promise<{ readonly saves: readonly Json[]; readonly confirmed: number }> {
  const { relay } = scenarios;
  const copies = relay.deliveries.filter(
    ({ session, data }) => session === host.id && data.includes(words)
  );
  const done = (): number =>
    copies.flatMap((copy) => relay.answers(copy)).filter(({ data }) => data === "done").length;
  const before = done();
  try {
    if (RECLAIMS) {
      // A running replacement would find its lease gone at its next heartbeat, and stop during the old host's save.
      await freeze(replacement.pid);
      await giveBack(host, old.lease, replacement.lease);
    }
    // The gate finds its file before the overdue heartbeat gets an answer, so the save starts first.
    writeFileSync(join(host.root, "proof", "open-line"), "");
    signal(old.pid, "SIGCONT");
    const ended = (): Json[] =>
      gateRows(host).filter(({ event }) => event === "refused" || event === "saved");
    await until("the old host's save to end", () => ended().find(({ number }) => number === 0));
    await Bun.sleep(QUIET_MS);
    assert(
      !(await host.file("stderr")).includes("[Unhandled Rejection]"),
      "An unhandled rejection shut a host down, so its exit and its answers prove nothing"
    );
    const saves = ended();
    const confirmed = done() - before;
    record(join(host.dir, "old-host-fence.jsonl"), {
      at: Date.now(),
      reclaims: RECLAIMS,
      saves,
      confirmed,
      copies: copies.map((copy) => ({ ...copy, answers: relay.answers(copy) })),
      shown: await scenarios.rows(host, words),
    });
    return { saves, confirmed };
  } finally {
    if (RECLAIMS) signal(replacement.pid, "SIGCONT");
  }
}

/** A host that froze before it saved a message's line goes on after a replacement took its session. */
export async function piOldHostFence(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const { host, state, sent } = await heldBeforeTheLine(scenarios, dir);
  const program = host.process!;
  const pid = state.pid as number;
  const started = inspect(pid)?.started;
  const lease = await leaseOf(host);
  assert.equal(lease.pid, pid, "The old host does not hold the lease");
  const path = await host.sqlTranscriptPath();
  try {
    await freeze(pid);
    await assertUnsaved(scenarios, host, sent);
    const floor = relay.deliveries.length;
    const replacement = await replaced(host, { state, lease, path });
    await relay.settled(host.id, sent.words, floor, 180_000);
    await Bun.sleep(QUIET_MS);
    await shownOnce(scenarios, host, sent, "before the old host goes on");
    assert.equal(inspect(pid)?.state, "T", "The old host did not stay frozen");

    const { saves, confirmed } = await goesOn(scenarios, host, { pid, lease }, replacement, sent);
    await shownOnce(scenarios, host, sent, "after the old host went on");
    assert.equal(confirmed, 0, "The old host confirmed a message whose line it had not saved");
    assert.deepEqual(
      saves.filter(({ event }) => event === "saved"),
      [],
      "The old host saved a line after its replacement took the session"
    );
    const refusal = saves.find(({ number }) => number === 0)!;
    assert.equal(refusal.name, "SessionLeaseLostError", "The lease did not refuse the old host's save");
    assert(refusal.message.includes(host.id) && refusal.message.includes(path), "The refused save names another session or journal");
    const exit = await until("the old host to end", () =>
      program.rows.find((row) => row.exited !== undefined)
    );
    assert.deepEqual(exit, { exited: 1, signal: null });
    const stops = (await host.file("stderr"))
      .split("\n")
      .filter((line) => line.includes(`${host.id} stops (open-elsewhere): another omp process`));
    assert.equal(stops.length, 1, `The programs said ${stops.length} times that they stop`);
    const after = await host.state();
    assert.deepEqual(
      { pid: after.pid, exited: after.exited },
      { pid: replacement.pid, exited: null },
      "The replacement did not keep running"
    );
    const kept = await leaseOf(host);
    assert.equal(kept.holder, replacement.lease.holder, "The replacement lost its lease");
    assert(kept.ageMs < LEASE_EXPIRY_MS, "The replacement let its lease run out");
  } finally {
    if (started !== undefined && inspect(pid)?.started === started) signal(pid, "SIGKILL");
  }

  await scenarios.again(host, sent.delivery, sent.words);
  await host.capture("old-host-ended");
  await scenarios.restart(host);
  await scenarios.again(host, sent.delivery, sent.words);
  await shownOnce(scenarios, host, sent, "after a restart");
  await host.capture("restarted");
}
