/**
 *
 *
 *  No socket receives what a room ran ahead with: Dispatch sends a document's edits to its
 *  sockets only once Postgres stores them (INFRA-9179's R4, `docs/send_hold.go`). So no raw
 *  observer shows that a room took an edit while the gate holds its store. The room's append
 *  does: it waits on the gate's lock (`roomAppendsWaiting`). The hold fails the room instance,
 *  closing its sockets with 4412, once a store waits past its 10 s limit (`failDelivery`), so a
 *  row holds the gate across a room's edit for less than that.
 *
 */

import type { ChildProcessWithoutNullStreams } from "node:child_process";
import { randomUUID } from "node:crypto";
import { setTimeout as sleep } from "node:timers/promises";

import { spawnPsql, sql } from "../psql";
import { expect } from "../test";
import { artifactLiteral } from "./shadow";

/** How long a row watches a socket for an edit the store does not hold yet. A room relays an edit
 *  within milliseconds of applying it where nothing holds the relay, so two seconds would show
 *  one; it is well inside the hold's 10 s limit. */
export const UNSTORED_WATCH_MS = 2_000;

/** How many appends of `artifactId`'s rooms wait on the document's advisory lock now: backends of
 *  Dispatch's room-appends pool, which name themselves `dispatch-room-appends` in every process
 *  (`store/pool.go`), whose lock of the key `lockDocumentRoom` takes is not granted. A room
 *  appends only what it applied, and each room appends one batch at a time, so with the store
 *  held this counts the rooms that took an edit the store does not hold. The key is the
 *  `bigint` of `hashtext`, which `pg_locks` splits into its high and low 32 bits. */
export async function roomAppendsWaiting(artifactId: string): Promise<number> {
  const waiting = await sql(
    `select count(distinct l.pid) from pg_locks l
       join pg_stat_activity a on a.pid = l.pid
       cross join (select hashtext(${artifactLiteral(artifactId)})::bigint as key) k
     where l.locktype = 'advisory' and not l.granted and l.objsubid = 1
       and l.database = (select oid from pg_database where datname = current_database())
       and l.classid::bigint = (k.key >> 32) & 4294967295
       and l.objid::bigint = k.key & 4294967295
       and a.application_name = 'dispatch-room-appends'`
  );
  return Number(waiting);
}

/** How a row waits for the held rooms' appends (`receivedWhileHeld`): the poll's message, its
 *  timeout and, where the row sets them, its intervals. */
export interface HeldRoomsWait {
  readonly intervals?: number[];
  readonly message: string;
  readonly timeout: number;
}

/** The watch of a row that holds `artifactId`'s store: it waits until at least `rooms` appends of
 *  the document's rooms wait on its lock (`roomAppendsWaiting`), so each of those rooms took an
 *  edit it cannot store, watches the sockets for `UNSTORED_WATCH_MS`, and answers what `received`
 *  then reads: what an observer received meanwhile, which a row expects to be nothing, since no
 *  socket receives an edit the store lacks (INFRA-9179's R4). The row records and judges it. */
export async function receivedWhileHeld<T>(
  artifactId: string,
  rooms: number,
  wait: HeldRoomsWait,
  received: () => T
): Promise<T> {
  await expect.poll(() => roomAppendsWaiting(artifactId), wait).toBeGreaterThanOrEqual(rooms);
  // No room may relay an edit while the lock keeps its append from storage; a relay nothing holds
  // arrives in milliseconds, so UNSTORED_WATCH_MS would show one.
  await sleep(UNSTORED_WATCH_MS);
  return received();
}

export interface GateEvent {
  readonly at: number;
  readonly what: "started" | "acquired" | "committed" | "rolled back" | "ended" | "failed";
  readonly detail?: string;
}

export interface StoreGate {
  readonly events: readonly GateEvent[];
  commit(): Promise<void>;
  close(): Promise<void>;
}

class Lines {
  private text = "";
  private readonly waits: { readonly line: string; readonly found: () => void }[] = [];
  private ended: Error | undefined;
  private readonly failures: ((error: Error) => void)[] = [];

  constructor(child: ChildProcessWithoutNullStreams) {
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => {
      this.text += chunk;
      this.check();
    });
  }

  end(error: Error): void {
    this.ended ??= error;
    for (const fail of this.failures.splice(0)) fail(this.ended);
  }

  until(line: string, deadline: number, what: string): Promise<void> {
    const { promise, reject, resolve } = Promise.withResolvers<void>();
    if (this.ended !== undefined) {
      reject(this.ended);
      return promise;
    }
    const timer = setTimeout(
      () => reject(new Error(`${what}: psql answered nothing past the row's deadline`)),
      Math.max(0, deadline - Date.now())
    );
    const settle = () => clearTimeout(timer);
    this.waits.push({
      found: () => {
        settle();
        resolve();
      },
      line,
    });
    this.failures.push((error) => {
      settle();
      reject(error);
    });
    this.check();
    return promise;
  }

  private check(): void {
    const lines = this.text.split("\n");
    for (const wait of [...this.waits]) {
      if (!lines.includes(wait.line)) continue;
      this.waits.splice(this.waits.indexOf(wait), 1);
      wait.found();
    }
  }
}

export async function holdDocumentLock(artifactId: string, deadline: number): Promise<StoreGate> {
  const key = artifactLiteral(artifactId);
  const events: GateEvent[] = [];
  const note = (what: GateEvent["what"], detail?: string) =>
    events.push({ at: Date.now(), what, ...(detail === undefined ? {} : { detail }) });
  const child = spawnPsql();
  const lines = new Lines(child);
  let errors = "";
  child.stderr.setEncoding("utf8");
  child.stderr.on("data", (chunk: string) => {
    errors += chunk;
  });
  const exited = Promise.withResolvers<true>();
  child.once("exit", (code, signal) => {
    const how = `code ${code}, signal ${signal}`;
    note("ended", how);
    lines.end(new Error(`the lock's psql ended (${how}): ${errors.trim()}`));
    exited.resolve(true);
  });
  child.once("error", (error) => {
    note("failed", error.message);
    lines.end(error);
    exited.resolve(true);
  });
  child.stdin.on("error", () => {});
  let open = true;
  let committed = false;

  const close = async (): Promise<void> => {
    if (!open) return;
    open = false;
    if (!committed && child.exitCode === null && child.stdin.writable) {
      child.stdin.write("rollback;\n");
      note("rolled back");
    }
    child.stdin.end();
    const late = Promise.withResolvers<false>();
    const timer = setTimeout(() => late.resolve(false), Math.max(0, deadline - Date.now()));
    const ended = await Promise.race([exited.promise, late.promise]);
    clearTimeout(timer);
    if (!ended) child.kill("SIGKILL");
  };

  const acquired = `witness-lock-acquired-${randomUUID()}`;
  note("started");
  child.stdin.write(
    "\\set ON_ERROR_STOP on\nbegin;\n" +
      `select pg_advisory_xact_lock(hashtext(${key}));\n\\echo ${acquired}\n`
  );
  try {
    await lines.until(acquired, deadline, "the document's advisory lock");
  } catch (error) {
    note("failed", error instanceof Error ? error.message : String(error));
    await close();
    throw error;
  }
  note("acquired");
  return {
    close,
    async commit() {
      if (!open || committed) throw new Error("the document's lock is not held");
      const done = `witness-lock-committed-${randomUUID()}`;
      child.stdin.write(`commit;\n\\echo ${done}\n`);
      try {
        await lines.until(done, deadline, "the commit of the document's lock");
      } catch (error) {
        note("failed", error instanceof Error ? error.message : String(error));
        await close();
        throw error;
      }
      committed = true;
      note("committed");
      await close();
    },
    events,
  };
}
