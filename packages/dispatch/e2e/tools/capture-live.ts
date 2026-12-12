/**
 * `bun e2e/tools/capture-live.ts --out <dir>`, in `packages/dispatch`: captures what the tab-work
 * measure reads from the real server, as the fixtures of its harness tests
 * (`e2e/__tests__/fixtures/tab-work/`, `e2e/tab-work/`).
 *
 * It starts a Postgres of its own under `$TMPDIR` with the harness's binaries provider
 * (`DISPATCH_E2E_PG_BIN`, `e2e/harness-postgres.ts`), never the pod's shared server, seeds it at
 * the `ci` shape with `go run ./cmd/dispatch-seed --counts <file> --database-url <url> --subjects
 * <file>` in `packages/envoy`, and starts one stack on that database (`startStacks(1)`, which starts
 * no second Postgres when `DATABASE_URL` names one). It writes the shape's roster into the fake
 * listener, signs in as `alice` and as `bob`, and opens a `/ws/live` socket of `alice` with her
 * session cookie and `Origin` at the tab-work observer's address (`observerSocketAddress`,
 * `e2e/tab-work/observer.ts`), which names in `web_build` the entry chunk the server's `/` loads:
 * Dispatch refuses a signed-in socket that names no build. On it, it subscribes to the
 * events view and to the agent view of one listed session, feeds that session's stream through
 * `publishAgentStreamFrame`, subscribes a view the server refuses, drops the agent's viewers, takes
 * one heartbeat, makes one comment, one ask and one hook publish, rotates the socket, and opens a
 * second socket that resumes the events view. It records every frame each socket sent and
 * received, and reads through `readAsTheTab` (`e2e/api.ts`) shown reads of the measure's pages:
 * issue A, its comments, its events and its spec, the Inbox, the roster, the credential list and
 * `/auth/whoami`, each twice with no write between, the Inbox, A, its comments and `/auth/whoami`
 * across a write, and `/auth/whoami` as two logins.
 *
 * What it writes into `<dir>`: `frames.json` (every frame, in order, with its socket and its
 * direction, and each socket's close), `answers/<name>.<equal|unequal>.json` (two answers of one
 * read, and what came between them: the file name says how the measure's compare must judge them),
 * `subjects.json` (the subjects file the seed wrote) and `README.md` (the command, its date, the head
 * it ran at with whether its working copy held uncommitted changes, `unknown` where git cannot read
 * either, and each frame shape it captured and did not). It stops the stack and its Postgres and
 * removes every path it made, whatever the run's outcome, a SIGTERM or SIGINT included, and a
 * SIGHUP it was not started ignoring (`e2e/signal-ignores.ts`). A command line it cannot read
 * prints the usage and exits 2; a run that fails exits 1.
 */

import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { DISPATCH_ASKS_HEADER } from "@legion/contracts";
import type { Subprocess } from "bun";
import { startStacks, stopStacks } from "../harness-pool";
import { pgBinVariable, stackPostgres } from "../harness-postgres";
import { shapeNamed } from "../shapes";
import { armsStopListener } from "../signal-ignores";
import { inboxAskOpened } from "../tab-work/classes";
import { AUTH_PREFIX, pathOf, plainObject } from "../tab-work/reads";
import { readGitRun, type TabWorkRun } from "../tab-work/report";

const usage = "usage: bun e2e/tools/capture-live.ts --out <dir>";
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const envoyPackage = fileURLToPath(new URL("../../../envoy", import.meta.url));

/** How long a frame the capture asked for may take: the server answers a subscribe at once and
 *  relays an event within a second, and a heartbeat comes every 15 s (`StreamHeartbeat`), so
 *  40 s fails only a server that does not send it. */
const FRAME_BOUND_MS = 40_000;

function readArguments(): string {
  try {
    const { values } = parseArgs({ options: { out: { type: "string" } }, strict: true });
    if (values.out === undefined || values.out === "") throw new Error(usage);
    return resolve(values.out);
  } catch {
    console.error(usage);
    process.exit(2);
  }
}

function stringAt(object: Readonly<Record<string, unknown>> | undefined, field: string): string {
  const value = object?.[field];
  if (typeof value !== "string" || value === "") {
    throw new Error(`the subjects file holds no ${field}`);
  }
  return value;
}

/** One frame a capture socket sent or received, or its close, in the order the capture saw it. */
interface CapturedFrame {
  readonly order: number;
  readonly socket: number;
  readonly direction: "sent" | "received" | "closed";
  readonly frame?: unknown;
  readonly closeCode?: number;
}

/** A `/ws/live` socket the capture holds: what it sent and received, and a wait for a frame. */
class CaptureSocket {
  readonly socket: WebSocket;
  readonly opened: Promise<void>;
  readonly closed: Promise<number>;
  private readonly waiters: {
    holds: (frame: unknown) => boolean;
    settle: (frame: unknown) => void;
  }[] = [];

  constructor(
    url: string,
    headers: Record<string, string>,
    readonly number: number,
    private readonly log: CapturedFrame[]
  ) {
    // Bun's WebSocket takes the headers of the upgrade in its second argument, which the DOM's
    // type of the constructor does not declare.
    this.socket = Reflect.construct(WebSocket, [url, { headers }]);
    const opened = Promise.withResolvers<void>();
    this.opened = opened.promise;
    this.socket.addEventListener("open", () => opened.resolve());
    this.socket.addEventListener("error", () =>
      opened.reject(new Error(`socket ${number} failed`))
    );
    const closed = Promise.withResolvers<number>();
    this.closed = closed.promise;
    this.socket.addEventListener("close", (event) => {
      this.log.push({
        closeCode: event.code,
        direction: "closed",
        order: this.log.length,
        socket: number,
      });
      closed.resolve(event.code);
    });
    this.socket.addEventListener("message", (message) => {
      const frame: unknown = JSON.parse(String(message.data));
      this.log.push({ direction: "received", frame, order: this.log.length, socket: number });
      for (const waiter of [...this.waiters]) {
        if (!waiter.holds(frame)) continue;
        this.waiters.splice(this.waiters.indexOf(waiter), 1);
        waiter.settle(frame);
      }
    });
  }

  send(frame: Readonly<Record<string, unknown>>): void {
    this.log.push({ direction: "sent", frame, order: this.log.length, socket: this.number });
    this.socket.send(JSON.stringify(frame));
  }

  /** The first frame from now on that `holds`, or a failure naming `what` after the bound. */
  frame(
    what: string,
    holds: (frame: Readonly<Record<string, unknown>>) => boolean
  ): Promise<unknown> {
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const bound = setTimeout(
      () => reject(new Error(`socket ${this.number} received no ${what} in ${FRAME_BOUND_MS} ms`)),
      FRAME_BOUND_MS
    );
    this.waiters.push({
      holds: (frame) => {
        const object = plainObject(frame);
        return object !== undefined && holds(object);
      },
      settle: (frame) => {
        clearTimeout(bound);
        resolve(frame);
      },
    });
    return promise;
  }
}

/** A frame's `event` member, the event an `event` frame carries. */
function eventOf(
  frame: Readonly<Record<string, unknown>>
): Readonly<Record<string, unknown>> | undefined {
  return frame.type === "event" ? plainObject(frame.event) : undefined;
}

async function main(out: string): Promise<void> {
  if ((process.env.DISPATCH_E2E_PROCESSES ?? "1") !== "1") {
    console.error(`${usage}\nthe capture runs one Dispatch process: unset DISPATCH_E2E_PROCESSES`);
    process.exit(2);
  }
  if (process.env.PLAYWRIGHT_BASE_URL) {
    console.error(`${usage}\nthe capture starts its own server: unset PLAYWRIGHT_BASE_URL`);
    process.exit(2);
  }
  // Read before the run writes into `out`, which can be in this checkout.
  const head = readGitRun(dispatchPackage, "head build");
  // Short, so the Postgres socket's path stays inside a unix socket's 107 bytes.
  const scratch = mkdtempSync(join(tmpdir(), "twc-"));
  const provider = stackPostgres({ dir: scratch, env: process.env, run: `capture-${process.pid}` });
  let stopDatabase: (() => Promise<void>) | undefined;
  let stacksUp = false;
  let seed: Subprocess | undefined;
  // A signal's default action ends this process short of the `finally` below, so each of these
  // stops what the run started, as `e2e/tools/tab-work.ts` does, and then sends the signal again.
  // While the stack is up, the harness pool answers SIGTERM and SIGHUP itself
  // (`e2e/harness-pool.ts`): it stops the stack and sends the signal again, which then finds this
  // listener alone. A signal this process was started with ignored gets no listener
  // (`e2e/signal-ignores.ts`), and a repeat while the stop runs changes nothing.
  const endSignals = ["SIGTERM", "SIGINT", "SIGHUP"] as const;
  let ending = false;
  const onEndSignal = (signal: (typeof endSignals)[number]): void => {
    seed?.kill("SIGKILL");
    if (ending || process.listenerCount(signal) > 1) return;
    ending = true;
    void (async () => {
      if (stacksUp) await stopStacks(false);
      await stopDatabase?.().catch(() => {});
      // A server mid-start has no `stopDatabase` yet: it is stopped by its data directory.
      const pgBin = process.env[pgBinVariable] ?? "";
      const dataDir = join(scratch, "worker-0", "pgdata");
      if (pgBin !== "" && existsSync(dataDir)) {
        Bun.spawnSync([join(pgBin, "pg_ctl"), "stop", "-m", "immediate", "-D", dataDir]);
      }
      rmSync(scratch, { force: true, recursive: true });
      for (const each of endSignals) process.off(each, onEndSignal);
      process.kill(process.pid, signal);
    })();
  };
  for (const signal of endSignals) {
    if (armsStopListener(signal)) process.on(signal, onEndSignal);
  }
  try {
    if (provider === undefined) {
      throw new Error(`set ${pgBinVariable} to a directory holding initdb and pg_ctl`);
    }
    const database = await provider.start(0);
    stopDatabase = () => database.stop(false);

    const countsFile = join(scratch, "counts.json");
    const subjectsFile = join(scratch, "subjects.json");
    writeFileSync(countsFile, `${JSON.stringify(shapeNamed("ci"), null, 2)}\n`);
    seed = Bun.spawn(
      [
        "go",
        "run",
        "./cmd/dispatch-seed",
        "--counts",
        countsFile,
        "--database-url",
        database.url,
        "--subjects",
        subjectsFile,
      ],
      { cwd: envoyPackage, stderr: "inherit", stdout: "inherit" }
    );
    if ((await seed.exited) !== 0) throw new Error(`dispatch-seed exited ${seed.exitCode}`);

    const [stack] = await startStacks(1, { env: { ...process.env, DATABASE_URL: database.url } });
    stacksUp = true;
    if (stack === undefined) throw new Error("the harness started no stack");
    // The e2e modules read the stack's ports when they are first imported, so only now; the
    // observer's module imports `e2e/api.ts` as well.
    Object.assign(process.env, stack.env);
    const api = await import("../api");
    const { listedSession, setLiveSessions } = await import("../agents");
    const { observerSocketAddress } = await import("../tab-work/observer");

    const subjectsText = readFileSync(subjectsFile, "utf8");
    const subjects = plainObject(JSON.parse(subjectsText));
    const roster = Array.isArray(subjects?.roster_sessions) ? subjects.roster_sessions : [];
    const session = roster[0];
    if (typeof session !== "string") throw new Error("the subjects file lists no roster session");
    const a = stringAt(subjects, "subject_issue");
    const b = stringAt(subjects, "second_issue");
    const spec = stringAt(subjects, "spec_artifact_id");
    await setLiveSessions(
      roster
        .filter((id): id is string => typeof id === "string")
        .map((id, index) => listedSession(id, `Roster ${index + 1}`))
    );
    await api.publishAgentStreamFrame(
      session,
      {
        frames: [0, 1].map((index) => ({
          kind: "message",
          message: {
            at: 1_000 + index * 1_000,
            id: `m${index}`,
            parts: [{ text: `Turn ${index}: the relay carries this turn.`, type: "text" }],
            role: index === 0 ? "user" : "assistant",
            streaming: false,
          },
          seq: index + 1,
          v: 1,
        })),
        session_id: session,
        v: 1,
      },
      "replay"
    );

    const answersDir = join(out, "answers");
    mkdirSync(answersDir, { recursive: true });
    const trees = { "Dispatch-Trees": "1" };
    const reads = {
      agents: pathOf("getApiV1Agents"),
      comments: pathOf("getApiV1IssuesByKeyComments", { key: a }),
      credentials: pathOf("getApiV1CredentialRequests", {}, { approver: "me" }),
      events: pathOf("getApiV1IssuesByKeyEvents", { key: a }),
      inbox: pathOf("getApiV1Inbox"),
      issue: pathOf("getApiV1IssuesByKey", { key: a }),
      spec: pathOf("getApiV1ArtifactsByIdText", { id: spec }),
      whoami: `${AUTH_PREFIX}whoami`,
    };
    const headersOf = (path: string) =>
      path === reads.spec ? { ...trees, [DISPATCH_ASKS_HEADER]: "1" } : trees;
    const answer = (path: string, login = "alice") =>
      api.readAsTheTab(path, login, headersOf(path));
    const keep = (
      name: string,
      verdict: "equal" | "unequal",
      path: string,
      between: string,
      first: unknown,
      second: unknown,
      logins: readonly string[] = ["alice", "alice"]
    ) =>
      writeFileSync(
        join(answersDir, `${name}.${verdict}.json`),
        `${JSON.stringify({ between, first, logins, read: `GET ${path}`, second }, null, 2)}\n`
      );

    // Each read twice with no write between: what the double read after the load sees.
    for (const [name, path] of Object.entries(reads)) {
      keep(`${name}-twice`, "equal", path, "nothing", await answer(path), await answer(path));
    }
    keep(
      "whoami-two-logins",
      "unequal",
      reads.whoami,
      "nothing: the second is bob's",
      await answer(reads.whoami),
      await answer(reads.whoami, "bob"),
      ["alice", "bob"]
    );

    const log: CapturedFrame[] = [];
    // The build `/` serves, which a signed-in socket must name.
    const served = new URL("/", api.baseUrl);
    const index = await fetch(served);
    if (!index.ok) throw new Error(`the read of ${served.href} answered ${index.status}`);
    const socketAddress = observerSocketAddress(api.baseUrl, await index.text());
    const first = new CaptureSocket(socketAddress, await api.userHeaders("alice"), 1, log);
    await first.opened;
    const started = first.frame("events_start", (frame) => frame.type === "events_start");
    first.send({ sub: "events", type: "subscribe", view: { kind: "events" } });
    await started;

    const replay = first.frame(
      "the agent view's replay",
      (frame) => frame.type === "agent" && frame.event === "replay"
    );
    first.send({ sub: "agent", type: "subscribe", view: { kind: "agent", session_id: session } });
    await replay;
    const streamed = first.frame(
      "the agent view's frame",
      (frame) => frame.type === "agent" && frame.event === "frame"
    );
    await api.publishAgentStreamFrame(session, {
      kind: "message",
      message: {
        at: 3_000,
        id: "m2",
        parts: [{ text: "Turn 2: one frame more.", type: "text" }],
        role: "assistant",
        streaming: false,
      },
      seq: 3,
      v: 1,
    });
    await streamed;
    const refused = first.frame("an error", (frame) => frame.type === "error");
    first.send({
      sub: "refused",
      type: "subscribe",
      view: { kind: "agent", session_id: "not-a-uuid" },
    });
    await refused;
    const ended = first.frame("ended", (frame) => frame.type === "ended");
    await api.dropAgentStreamViewers(session);
    await ended;
    first.send({ sub: "agent", type: "unsubscribe" });
    await first.frame("a heartbeat", (frame) => frame.type === "heartbeat");

    // The writes, each with the reads it moves before and after it.
    const whoamiBefore = await answer(reads.whoami);
    const commentsBefore = await answer(reads.comments);
    const issueBefore = await answer(reads.issue);
    const commented = first.frame(
      "the comment's event",
      (frame) => eventOf(frame)?.type === "comment.created"
    );
    await api.createComment(a, { body: `A capture note that cites ${b}.` }, { login: "bob" });
    await commented;
    keep(
      "whoami-across-a-comment",
      "equal",
      reads.whoami,
      "a comment on A",
      whoamiBefore,
      await answer(reads.whoami)
    );
    keep(
      "comments-across-a-comment",
      "unequal",
      reads.comments,
      "a comment on A",
      commentsBefore,
      await answer(reads.comments)
    );
    keep(
      "issue-across-a-comment",
      "unequal",
      reads.issue,
      "a comment on A",
      issueBefore,
      await answer(reads.issue)
    );

    const inboxBeforeAsk = await answer(reads.inbox);
    const asked = first.frame("the ask's event", (frame) => eventOf(frame)?.type === "ask.opened");
    await api.createAsk(b, { question: "A capture question on B?" }, { login: "bob" });
    await asked;
    keep(
      "inbox-across-an-ask",
      "unequal",
      reads.inbox,
      "an ask on B by bob",
      inboxBeforeAsk,
      await answer(reads.inbox)
    );

    const inboxBeforeHook = await answer(reads.inbox);
    const askId = crypto.randomUUID();
    const published = first.frame(
      "the hook's event",
      (frame) => plainObject(eventOf(frame)?.payload)?.id === askId
    );
    await api.publishTestEvent(
      "ask.opened",
      { issue: b },
      inboxAskOpened(
        { otherLogin: "bob", readerLogin: "alice", rosterSession: session, secondIssue: b },
        askId
      )
    );
    const hookEvent = eventOf(plainObject(await published) ?? {});
    keep(
      "inbox-across-the-hook-ask",
      "equal",
      reads.inbox,
      "a published ask.opened on B that no ask row holds",
      inboxBeforeHook,
      await answer(reads.inbox)
    );

    // The rotation closes the socket with 4001, and a second socket resumes the events view from
    // the last event the first received.
    await api.rotateLiveSockets();
    await first.closed;
    const second = new CaptureSocket(socketAddress, await api.userHeaders("alice"), 2, log);
    await second.opened;
    const resumed = second.frame("events_start", (frame) => frame.type === "events_start");
    second.send({
      resume: { since: String(hookEvent?.id ?? "0") },
      sub: "events",
      type: "subscribe",
      view: { kind: "events" },
    });
    await resumed;
    second.socket.close(1000);
    await second.closed;

    // Written first, since it refuses a capture that misses a frame shape for no named reason.
    const readmeText = readme(log, head);
    writeFileSync(join(out, "frames.json"), `${JSON.stringify(log, null, 2)}\n`);
    writeFileSync(join(out, "subjects.json"), subjectsText);
    writeFileSync(join(out, "README.md"), readmeText);
    // The repository's formatter lays the JSON out as the lint of `e2e/` reads it.
    const format = Bun.spawnSync(
      ["bunx", "biome", "format", "--write", "--no-errors-on-unmatched", out],
      { cwd: dispatchPackage, stderr: "inherit", stdout: "ignore" }
    );
    if (format.exitCode !== 0) throw new Error(`biome format exited ${format.exitCode}`);
  } finally {
    if (stacksUp) await stopStacks(false);
    await stopDatabase?.();
    rmSync(scratch, { force: true, recursive: true });
    for (const signal of endSignals) process.off(signal, onEndSignal);
  }
}

/** The frame shapes the measure reads, received and sent: each a type, and an agent frame by its
 *  event. */
const FRAME_SHAPES = [
  "received events_start",
  "received event",
  "received heartbeat",
  "received ended",
  "received error",
  "received agent responder",
  "received agent replay",
  "received agent frame",
  "received snapshot",
  "received delta",
  "received freshness",
  "sent subscribe",
  "sent unsubscribe",
] as const;

type FrameShape = (typeof FRAME_SHAPES)[number];

const DELIVERY_VIEW_ONLY =
  "the run subscribes no delivery view, and only a delivery view is sent it";

/** Why the run captures no frame of a shape it leaves out, which no row reads; a shape the run
 *  misses for no reason named here fails the capture. */
const UNCAPTURED_SHAPES: Readonly<Partial<Record<FrameShape, string>>> = {
  "received delta": DELIVERY_VIEW_ONLY,
  "received freshness": DELIVERY_VIEW_ONLY,
  "received snapshot": DELIVERY_VIEW_ONLY,
};

function shapeOf(frame: CapturedFrame): string {
  const object = plainObject(frame.frame);
  const type = typeof object?.type === "string" ? object.type : "?";
  const event = type === "agent" && typeof object?.event === "string" ? ` ${object.event}` : "";
  return `${frame.direction} ${type}${event}`;
}

function readme(log: readonly CapturedFrame[], head: TabWorkRun): string {
  const seen = new Set(log.map(shapeOf));
  const missing = FRAME_SHAPES.filter((shape) => !seen.has(shape));
  const unexplained = missing.filter((shape) => UNCAPTURED_SHAPES[shape] === undefined);
  if (unexplained.length > 0) {
    throw new Error(`the run captured no frame of ${unexplained.join(", ")}`);
  }
  const at =
    head.dirty === "unknown"
      ? `${head.commit}, git unable to say whether its working copy held uncommitted changes`
      : head.dirty
        ? `${head.commit} with uncommitted changes in the working copy`
        : `${head.commit}, its working copy clean`;
  const closes = log
    .filter((frame) => frame.direction === "closed")
    .map((frame) => frame.closeCode);
  return [
    "# Fixtures of the tab-work measure",
    "",
    "Captured from the real server by one run of",
    "",
    "```bash",
    "cd packages/dispatch",
    `${pgBinVariable}=/usr/lib/postgresql/18/bin bun e2e/tools/capture-live.ts --out e2e/__tests__/fixtures/tab-work`,
    "```",
    "",
    `on ${new Date().toISOString()}, at the head ${at}, seeded at the \`ci\` shape.`,
    "`e2e/tools/capture-live.ts` says what the run does; these files are its output, laid out by the repository's formatter (biome) and otherwise unedited.",
    "",
    "- `frames.json`: every frame each `/ws/live` socket of `alice` sent and received, in order, and each socket's close.",
    "- `answers/<name>.<equal|unequal>.json`: two answers of one read and what came between them; the file name says how the measure's compare judges them.",
    "- `subjects.json`: the subjects file `dispatch-seed --subjects` wrote.",
    "",
    "Frame shapes captured:",
    "",
    ...FRAME_SHAPES.filter((shape) => seen.has(shape)).map((shape) => `- ${shape}`),
    "",
    `Socket closes captured: ${closes.join(", ")}.`,
    "",
    "Frame shapes not captured, which no row reads:",
    "",
    ...missing.map((shape) => `- ${shape}: ${UNCAPTURED_SHAPES[shape]}`),
    "",
  ].join("\n");
}

const out = readArguments();
try {
  await main(out);
} catch (error) {
  console.error(`capture-live failed: ${error instanceof Error ? error.message : String(error)}`);
  process.exit(1);
}
