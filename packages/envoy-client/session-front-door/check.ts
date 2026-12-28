import { randomUUID } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { hostname } from "node:os";
import { dirname, join } from "node:path";
import { createInterface } from "node:readline";
import { Readable } from "node:stream";
import { parseArgs } from "node:util";
import { newDpopKey } from "@legion/cipher-client/dpop";
import { keyIn, tokenIn } from "../src/file-token-credential";
import { isBlobHash, sha256 } from "./blobs";
import {
  ANSWER_MS,
  CHUNK_BYTES,
  consumeTranscript,
  FrontDoorClient,
  FrontDoorConfigError,
  filesFrom,
  type Headers,
  isFixtureOrigin,
  originFrom,
  type Reply,
  uploadHeaders,
} from "./client";
import { commandFailure } from "./command-config";
import { holderFile, LEASE_TIMINGS, newHolder, publishHolder } from "./leases";
import { appendID } from "./provider";

const usage =
  "Usage: omp-session-store-check --session <id> --checks <name> [--peer-session <id> --peer-stem <stem>] [--path <path>]... [--unassigned <path or image hash>]... [--clock-offset-ms <n>]";
const cases: Readonly<Record<string, true>> = {
  credentials: true,
  management: true,
  "cipher-down": true,
  own: true,
  renew: true,
  generation: true,
  marker: true,
  "credentials-replica": true,
  boundary: true,
  lease: true,
  alternate: true,
  "launcher-token": true,
  reserve: true,
};
const TOKEN_WAIT_MS = 960_000;
const RATE_BYTES = 16 * 1024;
const MAX_STREAM_MS = 275_000;

type Detail = Record<string, unknown>;
type Options = { credential?: Headers; headers?: Headers; signal?: AbortSignal };
type Result = Reply<Record<string, unknown>>;
type Want = number | string | ((reply: Result) => boolean);
type Send = (op: string, body: object, options?: Options) => Promise<Result>;
const noReply: Result = {
  status: 0,
  code: "TRANSPORT_ERROR",
  servedBy: null,
  peer: null,
  body: {},
};

function clock(offset: number): number {
  return Date.now() + offset;
}

function stemFor(session: string): string {
  return `/tmp/${new Date().toISOString().replace(/:/g, "-").replace(".", "-")}_${session}`;
}

function textFor(): string {
  return `${JSON.stringify({ type: "session", id: randomUUID() })}\n`;
}

function cleanupExpectation(check: string): Want {
  if (check === "credentials" || check === "management")
    return (r) => r.status === 200 || r.status === 401;
  if (check === "cipher-down") return (r) => r.status === 200 || r.code === "CIPHER_UNAVAILABLE";
  return 200;
}

function sendTo(client: FrontDoorClient): Send {
  return async (op, body, options) => {
    try {
      return await client.reply(op, JSON.stringify(body), {
        signal: AbortSignal.timeout(ANSWER_MS),
        ...options,
      });
    } catch {
      return noReply;
    }
  };
}

class Check {
  #ok = true;
  readonly holder = newHolder();
  readonly wire: { sessionId: string; holder: string };
  readonly send: Send;
  readonly stem: string;
  #heartbeat?: ReturnType<typeof setInterval>;
  #heartbeatPending: Promise<void> = Promise.resolve();

  constructor(
    readonly name: string,
    readonly client: FrontDoorClient,
    session: string,
    readonly offset: number
  ) {
    this.wire = { sessionId: session, holder: this.holder };
    this.send = sendTo(client);
    this.stem = stemFor(session);
  }

  get exit(): number {
    return this.#ok ? 0 : 1;
  }

  record(step: string, sentAt: number, reply: Result, want: Want, detail: Detail = {}): Result {
    const matched =
      typeof want === "number"
        ? reply.status === want
        : typeof want === "string"
          ? reply.code === want
          : want(reply);
    if (!matched) this.#ok = false;
    console.log(
      JSON.stringify({
        check: this.name,
        step,
        sentAt,
        status: reply.status,
        code: reply.code,
        servedBy: reply.servedBy,
        detail,
      })
    );
    return reply;
  }

  event(step: string, detail: Detail = {}, ok = true): void {
    this.record(
      step,
      Date.now(),
      { ...noReply, code: ok ? "EVENT" : "EXPECTATION_FAILED" },
      () => ok,
      detail
    );
  }

  async step(
    step: string,
    op: string,
    body: object,
    want: Want,
    detail: Detail | ((reply: Result) => Detail) = {},
    options?: Options
  ): Promise<Result> {
    const sentAt = Date.now();
    const reply = await this.send(op, body, options);
    return this.record(
      step,
      sentAt,
      reply,
      want,
      typeof detail === "function" ? detail(reply) : detail
    );
  }

  async claim(step = "claim", want: Want = 200): Promise<Result> {
    return this.step(
      step,
      "claim",
      { ...this.wire, host: hostname(), pid: process.pid, clientTimeMs: clock(this.offset) },
      want,
      (reply) => serverTimes(reply, "acquiredAt", "heartbeatAt")
    );
  }

  startHeartbeat(): void {
    let pending = false;
    this.#heartbeat = setInterval(() => {
      if (pending) return;
      pending = true;
      this.#heartbeatPending = this.step(
        "heartbeat",
        "heartbeat",
        { ...this.wire, clientTimeMs: clock(this.offset) },
        cleanupExpectation(this.name),
        (reply) => serverTimes(reply, "heartbeatAt")
      ).then(() => {
        pending = false;
      });
    }, LEASE_TIMINGS.heartbeatMs);
    this.#heartbeat.unref();
  }

  async release(step = "release", want: Want = 200): Promise<void> {
    clearInterval(this.#heartbeat);
    await this.#heartbeatPending;
    await this.step(step, "release", this.wire, want);
  }

  path(tag: string): string {
    return `${this.stem}/e2e-${tag}-${randomUUID()}.jsonl`;
  }

  async image(prefix: string, path: string, data: Buffer): Promise<void> {
    const sentAt = Date.now();
    const hash = sha256(data);
    const uploadId = randomUUID();
    const reply = await this.client
      .reply<Record<string, unknown>>("upload", data, {
        headers: uploadHeaders(uploadId, 0),
        contentType: "application/octet-stream",
        signal: AbortSignal.timeout(ANSWER_MS),
      })
      .catch(() => noReply);
    this.record(
      `${prefix}-upload`,
      sentAt,
      reply,
      (r) => r.status === 200 && r.body.size === data.length,
      { path }
    );
    await this.step(
      `${prefix}-publish`,
      "blob-store",
      {
        ...this.wire,
        path,
        uploadId,
        hash,
        size: data.length,
        mimeType: "application/octet-stream",
      },
      200,
      { path, hash }
    );
  }

  async own(paths: string[]): Promise<string> {
    const path = this.path("own");
    const content = textFor();
    const mtimeMs = Date.now();
    await this.step("own-reserve", "reserve", { ...this.wire, path }, 200, { path });
    await this.step("own-write", "write", { ...this.wire, path, content, mtimeMs }, 200, { path });
    await this.step(
      "own-read",
      "read",
      { path },
      (r) => r.status === 200 && r.body.content === content,
      (r) => readDetail(path, r)
    );
    await this.step("own-list", "index", {}, (r) => r.status === 200 && hasPath(r, path), { path });
    for (const path of paths) await this.readPath(path);
    return path;
  }

  async readPath(path: string): Promise<void> {
    const sentAt = Date.now();
    const first = await this.send("read", { path });
    const digest = new Bun.SHA256();
    const { complete, bytes, reply } = await consumeTranscript(
      path,
      first,
      (params) => this.send("from", params),
      (chunk) => {
        digest.update(chunk);
      }
    );
    this.record(
      "own-read-path",
      sentAt,
      reply,
      () => complete,
      complete ? { path, bytes, sha256: digest.digest("hex") } : { path, bytes }
    );
  }
}

function serverTimes(reply: Result, ...fields: string[]): Detail {
  return Object.fromEntries(
    fields.flatMap((key) => (typeof reply.body[key] === "number" ? [[key, reply.body[key]]] : []))
  );
}

function readDetail(path: string, reply: Result): Detail {
  const { content } = reply.body;
  return typeof content === "string"
    ? { path, bytes: Buffer.byteLength(content), sha256: sha256(content) }
    : { path };
}

function hasPath(reply: Result, path: string): boolean {
  return (
    Array.isArray(reply.body.entries) && reply.body.entries.some((entry) => entry?.path === path)
  );
}

function leaseDetail(reply: Result): Detail {
  return { held: reply.body.held === true, mine: reply.body.mine === true };
}

function leaseIs(held: boolean, mine: boolean) {
  return (reply: Result) =>
    reply.status === 200 && reply.body.held === held && reply.body.mine === mine;
}

async function credentials(check: Check): Promise<void> {
  const path = check.path("image");
  const bytes = Buffer.from(`disposable image ${randomUUID()}`);
  const hash = sha256(bytes);
  await check.step("image-reserve", "reserve", { ...check.wire, path }, 200, { path });
  await check.step(
    "image-write",
    "write",
    { ...check.wire, path, content: `blob:sha256:${hash}\n`, mtimeMs: Date.now() },
    200,
    { path }
  );
  await check.image("image", path, bytes);
  const files = filesFrom(process.env);
  const token = tokenIn(files.tokenFile);
  const key = await keyIn(files.keyFile);
  const authorization = { Authorization: `DPoP ${token}` };
  const url = check.client.url("index");
  const proofRequest = { method: "POST", url, accessToken: token };
  await check.step("proof-valid", "index", {}, 200);
  await check.step(
    "proof-missing",
    "index",
    {},
    "PROOF_REQUIRED",
    {},
    { credential: authorization }
  );
  const expired = await keyIn(files.keyFile, () => Date.now() - 120_000);
  const other = await newDpopKey();
  for (const [name, proof] of [
    ["expired", await expired.proof(proofRequest)],
    ["wrong-key", await other.proof(proofRequest)],
    ["wrong-method", await key.proof({ ...proofRequest, method: "GET" })],
    ["wrong-origin", await key.proof({ ...proofRequest, url: "https://invalid.example/v1/index" })],
    ["wrong-path", await key.proof({ ...proofRequest, url: check.client.url("read") })],
    ["wrong-token", await key.proof({ ...proofRequest, accessToken: randomUUID() })],
  ] as const) {
    await check.step(
      `proof-${name}`,
      "index",
      {},
      "PROOF_INVALID",
      {},
      { credential: { ...authorization, DPoP: proof } }
    );
  }
  const held = check.path("held");
  await check.step("held-write-reserve", "reserve", { ...check.wire, path: held }, 200, {
    path: held,
  });
  await revocation(check, held);
}

async function revocation(check: Check, held?: string): Promise<void> {
  const sentAt = Date.now();
  const signal = AbortSignal.timeout(MAX_STREAM_MS);
  const chunk = Buffer.alloc(RATE_BYTES, 0x53);
  const started = Promise.withResolvers<void>();
  async function* paced() {
    started.resolve();
    for (let sent = 0; sent < CHUNK_BYTES && !signal.aborted; sent += chunk.length) {
      yield chunk;
      await Bun.sleep(1000);
    }
  }
  check.event("upload-start", { startedAt: sentAt });
  const upload = check.client
    .reply<Record<string, unknown>>("upload", paced(), {
      headers: uploadHeaders(randomUUID(), 0),
      contentType: "application/octet-stream",
      signal,
    })
    .catch(() => noReply)
    .then((reply) => {
      started.resolve();
      check.record(
        "upload-end",
        sentAt,
        reply,
        (r) => !signal.aborted && [0, 401, 502, 503, 504].includes(r.status),
        { endedAt: Date.now() }
      );
    });
  await started.promise;
  check.event("fresh-start");
  const fresh = (async () => {
    const cancel = new AbortController();
    const observed = Promise.withResolvers<{ when: number; reply: Result }>();
    const probe = () => {
      const when = Date.now();
      const signal = AbortSignal.any([cancel.signal, AbortSignal.timeout(ANSWER_MS)]);
      void check.send("index", {}, { signal }).then((reply) => {
        if (reply.status !== 0 && reply.status !== 200) observed.resolve({ when, reply });
      });
    };
    const interval = setInterval(probe, 250);
    const timeout = setTimeout(
      () => observed.resolve({ when: Date.now(), reply: noReply }),
      MAX_STREAM_MS
    );
    try {
      probe();
      const { when, reply } = await observed.promise;
      check.record(
        "fresh-refused",
        when,
        reply,
        check.name === "cipher-down" ? "CIPHER_UNAVAILABLE" : 401,
        { endedAt: Date.now() }
      );
    } finally {
      clearInterval(interval);
      clearTimeout(timeout);
      cancel.abort();
    }
  })();
  if (held) {
    check.event("held-write-start", { path: held });
    await check.step(
      "held-write",
      "write",
      { ...check.wire, path: held, mtimeMs: Date.now(), content: textFor() },
      401,
      { path: held },
      {
        headers: { "Omp-Probe": "pause_before_final_auth;release_after_ms=5000" },
      }
    );
  }
  await Promise.all([fresh, upload]);
}

async function replica(check: Check): Promise<void> {
  const credential = await check.client.credential("index");
  const answers = await Promise.all(
    Array.from({ length: 20 }, async (_, copy) => {
      const sentAt = Date.now();
      const result = await check.send("index", {}, { credential });
      return { copy, sentAt, result };
    })
  );
  const winners = answers.filter(({ result }) => result.status === 200);
  for (const { copy, sentAt, result } of answers) {
    check.record(
      "replay-copy",
      sentAt,
      result,
      (reply) => reply.status === 200 || reply.code === "PROOF_REPLAYED",
      { copy }
    );
  }
  const winner = winners[0]?.result.servedBy;
  const pods = new Set(answers.map(({ result }) => result.servedBy).filter(Boolean));
  check.event(
    "replay-distribution",
    { accepted: winners.length, pods: pods.size },
    winners.length === 1 && pods.size > 1
  );
  await Bun.sleep(45_000);
  await check.step(
    "replay-after-restart",
    "index",
    {},
    (r) => r.code === "PROOF_REPLAYED" && !!winner && !!r.servedBy && r.servedBy !== winner,
    {},
    { credential }
  );
}

async function renewal(check: Check, generation: boolean): Promise<void> {
  const files = filesFrom(process.env);
  const original = tokenIn(files.tokenFile);
  const prefix = generation ? "generation" : "renew";
  check.event(`${prefix}-wait`);
  const deadline = performance.now() + TOKEN_WAIT_MS;
  while (tokenIn(files.tokenFile) === original) {
    if (performance.now() >= deadline) {
      check.event(`${prefix}-timeout`, {}, false);
      break;
    }
    await Bun.sleep(250);
  }
  if (generation) {
    const key = await keyIn(files.keyFile);
    const url = check.client.url("index");
    const credential = {
      Authorization: `DPoP ${original}`,
      DPoP: await key.proof({ method: "POST", url, accessToken: original }),
    };
    await check.step("generation-old", "index", {}, "TOKEN_NOT_ACTIVE", {}, { credential });
  }
  await check.step(`${prefix}-new`, "index", {}, 200);
}

type BoundaryPeer = { session: string; stem: string; owner: string; database: string };

async function boundary(
  check: Check,
  peerScope: BoundaryPeer | undefined,
  unassigned: string[],
  ownPaths: string[]
): Promise<void> {
  const ownPath = await check.own(ownPaths);
  if (peerScope) {
    const { session: peerSession, stem: peerStem, owner, database } = peerScope;
    const peer = `${peerStem}.jsonl`;
    const absent = `${peerStem}/absent-${randomUUID()}.jsonl`;
    const compare = async (
      step: string,
      op: string,
      existing: object,
      missing: object,
      want: Want
    ) => {
      const actual = await check.step(step, op, existing, want);
      await check.step(
        `${step}-missing`,
        op,
        missing,
        (r) =>
          r.status === actual.status &&
          r.code === actual.code &&
          JSON.stringify(r.body) === JSON.stringify(actual.body)
      );
    };
    await check.step("foreign-reserve", "reserve", { ...check.wire, path: absent }, 403, {
      path: absent,
    });
    await compare("foreign-id", "find-by-id", { id: peerSession }, { id: randomUUID() }, 403);
    await compare("foreign-path", "read", { path: peer }, { path: absent }, 403);
    await compare(
      "foreign-directory",
      "index",
      { scope: { dirs: [`${peerStem}/`] } },
      { scope: { dirs: [`${peerStem}/nonexistent/`] } },
      403
    );
    await compare("foreign-owner", "index", { owner }, { owner: randomUUID() }, 403);
    await compare("foreign-database", "index", { database }, { database: randomUUID() }, 403);
    if (!unassigned.some(isBlobHash)) check.event("foreign-image-input-missing", {}, false);
    await compare(
      "foreign-holder",
      "lease",
      { sessionId: peerSession, holder: check.holder, clientTimeMs: clock(check.offset) },
      { sessionId: randomUUID(), holder: check.holder, clientTimeMs: clock(check.offset) },
      403
    );
    await check.step(
      "foreign-holder-fence",
      "truncate",
      { ...check.wire, holder: newHolder(), path: ownPath, mtimeMs: Date.now() },
      "LEASE_LOST",
      { path: ownPath }
    );
    const dst = check.path("move");
    await compare(
      "foreign-move",
      "move",
      { ...check.wire, src: peer, dst },
      { ...check.wire, src: absent, dst },
      403
    );
    await compare(
      "foreign-truncate",
      "truncate",
      { ...check.wire, path: peer },
      { ...check.wire, path: absent },
      403
    );
    await compare(
      "foreign-remove",
      "remove",
      { ...check.wire, dir: `${peerStem}/` },
      { ...check.wire, dir: `${peerStem}/nonexistent/` },
      403
    );
  }
  for (const target of unassigned) {
    const blob = isBlobHash(target);
    const op = blob ? "blob-read" : "read";
    const request = (value: string) =>
      blob ? { hash: value, offset: 0, length: 1 } : { path: value };
    const foreignImage = blob && peerScope !== undefined;
    const step = foreignImage ? "foreign-image" : blob ? "unassigned-image" : "unassigned-path";
    const reply = await check.step(step, op, request(target), 404, { target });
    const absent = blob ? sha256(randomUUID()) : check.path("absent");
    await check.step(
      foreignImage ? "foreign-image-missing" : "unassigned-missing",
      op,
      request(absent),
      (r) =>
        r.status === reply.status &&
        r.code === reply.code &&
        JSON.stringify(r.body) === JSON.stringify(reply.body)
    );
  }
}

type Child = { pid: number; send: Send; close(): Promise<void> };

async function startLeaseChild(session: string, file: string, offset: number): Promise<Child> {
  const subprocess = Bun.spawn(
    [
      process.execPath,
      process.argv[1],
      "--lease-child",
      "--session",
      session,
      `--clock-offset-ms=${offset}`,
    ],
    {
      env: { ...process.env, OMP_SESSION_HOLDER_FILE: file },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "inherit",
    }
  );
  const replies = createInterface({
    input: Readable.from(subprocess.stdout, { objectMode: false }),
  })[Symbol.asyncIterator]();
  return {
    pid: subprocess.pid,
    async send(op, body) {
      subprocess.stdin.write(`${JSON.stringify({ op, body })}\n`);
      await subprocess.stdin.flush();
      const reply = await replies.next();
      return reply.done ? noReply : (JSON.parse(reply.value) as Result);
    },
    async close() {
      subprocess.stdin.end();
      await subprocess.exited;
    },
  };
}

async function leaseChild(
  client: FrontDoorClient,
  session: string,
  file: string,
  offset: number
): Promise<number> {
  const holder = newHolder();
  await publishHolder(file, holder);
  const send = sendTo(client);
  for await (const line of createInterface({ input: process.stdin })) {
    const { op, body } = JSON.parse(line) as { op: string; body: object };
    const reply = await send(op, {
      ...body,
      sessionId: session,
      holder,
      clientTimeMs: clock(offset),
      ...(op === "claim" ? { host: hostname(), pid: process.pid } : {}),
    });
    console.log(JSON.stringify(reply));
  }
  return 0;
}

async function lease(check: Check, holderPath: string): Promise<void> {
  const scratch = await mkdtemp(join(dirname(holderPath), "lease-check-"));
  const children: Child[] = [];
  try {
    const a = await startLeaseChild(check.wire.sessionId, join(scratch, "a"), 20_000);
    children.push(a);
    const b = await startLeaseChild(check.wire.sessionId, join(scratch, "b"), -20_000);
    children.push(b);
    const step = async (child: Child, name: string, op: string, want: Want, body: object = {}) => {
      const sentAt = Date.now();
      const reply = await child.send(op, body);
      return check.record(name, sentAt, reply, want, {
        pid: child.pid,
        ...("path" in body ? { path: body.path } : {}),
        ...(op === "lease" ? leaseDetail(reply) : serverTimes(reply, "heartbeatAt", "acquiredAt")),
      });
    };
    const path = check.path("lease");
    const write = { path, content: textFor(), mtimeMs: Date.now() };
    try {
      await step(a, "a-claim", "claim", 200);
      await step(a, "a-reserve", "reserve", 200, { path });
      await step(a, "a-write", "write", 200, write);
      await step(a, "a-heartbeat", "heartbeat", 200);
      await step(a, "a-lease", "lease", leaseIs(true, true));
      await step(b, "b-lease", "lease", leaseIs(true, false));
      await step(b, "b-claim-while-live", "claim", "LEASE_HELD");
      check.event("a-stop-heartbeat");
      await Bun.sleep(LEASE_TIMINGS.expiryMs + 1000);
      await step(b, "b-lease-after-expiry", "lease", leaseIs(false, false));
      await step(a, "a-heartbeat-expired", "heartbeat", "LEASE_LOST");
      await step(a, "a-write-expired", "write", "LEASE_LOST", write);
      await step(b, "b-claim", "claim", 200);
      await step(a, "a-heartbeat-stale", "heartbeat", "LEASE_LOST");
      await step(a, "a-release-stale", "release", 200);
      await step(b, "b-lease-after-stale-release", "lease", leaseIs(true, true));
      await step(a, "a-write-stale", "write", "LEASE_LOST", write);
      await step(b, "b-release", "release", 200);
      await step(a, "a-reclaim", "claim", 200);
    } finally {
      await step(a, "a-release", "release", 200);
      await b.send("release", {});
    }
  } finally {
    await Promise.all(children.map((child) => child.close()));
    await rm(scratch, { recursive: true, force: true });
  }
}

// A blank JSONL line changes the stored bytes without adding a turn or
// replacing the original header, entry tree, or image references.
async function alternateAppend(check: Check, path: string, phase: string) {
  const content = "\n";
  const sentAt = Date.now();
  const row = await check.send("read", { path });
  const size = row.body.size;
  const matches =
    row.status === 200 &&
    row.body.found === true &&
    typeof size === "number" &&
    Number.isSafeInteger(size) &&
    size > 0;
  check.record(`alternate-${phase}-read`, sentAt, row, () => matches, {
    path,
    ...(matches ? { bytes: size } : {}),
  });
  if (!matches) return undefined;
  return {
    ...check.wire,
    path,
    content,
    expectedSize: size,
    mtimeMs: Date.now(),
    opId: appendID(path, size, content),
  };
}

async function alternate(check: Check, path: string): Promise<void> {
  const wire = check.wire;
  const first = await check.claim("alternate-first-claim");
  if (first.status !== 200) return;
  try {
    const old = await alternateAppend(check, path, "old");
    if (!old) return;
    const expires =
      (typeof first.body.heartbeatAt === "number" ? first.body.heartbeatAt : Date.now()) +
      LEASE_TIMINGS.expiryMs;
    check.event("alternate-pause-scheduled", { path, expiresAt: expires });
    await Bun.sleep(Math.max(0, expires - Date.now() - 1500));
    check.event("alternate-fence-start", { path });
    await check.step(
      "alternate-fenced-write",
      "append",
      old,
      200,
      { path },
      { headers: { "Omp-Probe": "pause_after_fence;release_after_ms=4000" } }
    );
    const deadline = performance.now() + 45_000;
    const query = () => ({ ...wire, clientTimeMs: clock(check.offset) });
    check.event("alternate-await-direct", { path });
    let direct: Result;
    let directSentAt: number;
    do {
      directSentAt = Date.now();
      direct = await check.send("lease", query());
      if (leaseIs(true, false)(direct)) break;
      await Bun.sleep(250);
    } while (performance.now() < deadline);
    check.record(
      "alternate-direct-holder",
      directSentAt,
      direct,
      leaseIs(true, false),
      leaseDetail(direct)
    );
    if (!leaseIs(true, false)(direct)) return;
    const stale = await alternateAppend(check, path, "stale");
    if (!stale) return;
    await check.step("alternate-stale-write", "append", stale, "LEASE_LOST", { path });
    check.event("alternate-await-takeover", { path });
    const claimDeadline = performance.now() + 45_000;
    let claim: Result;
    let claimSentAt: number;
    do {
      claimSentAt = Date.now();
      claim = await check.send("claim", { ...query(), host: hostname(), pid: process.pid });
      check.record(
        "alternate-claim-attempt",
        claimSentAt,
        claim,
        (r) => r.status === 200 || r.code === "LEASE_HELD",
        serverTimes(claim, "heartbeatAt", "acquiredAt")
      );
      if (claim.status === 200) break;
      await Bun.sleep(250);
    } while (performance.now() < claimDeadline);
    check.record(
      "alternate-new-claim",
      claimSentAt,
      claim,
      200,
      serverTimes(claim, "heartbeatAt", "acquiredAt")
    );
    if (claim.status !== 200) return;
    check.startHeartbeat();
    const next = await alternateAppend(check, path, "new");
    if (next) await check.step("alternate-new-write", "append", next, 200, { path });
    // Keep the new holder live while the driver attempts the old direct writer's write.
    await Bun.sleep(LEASE_TIMINGS.heartbeatMs);
  } finally {
    await check.release("alternate-release");
  }
}

async function marker(check: Check, holderPath: string): Promise<void> {
  await publishHolder(holderPath, check.holder);
  if ((await check.claim("marker-claim")).status !== 200) return;
  const stop = Promise.withResolvers<void>();
  process.once("SIGTERM", stop.resolve);
  process.once("SIGINT", stop.resolve);
  check.startHeartbeat();
  const startedAtMs = Date.now();
  let seq = 0;
  const mark = () =>
    console.log(JSON.stringify({ check: "marker", pid: process.pid, startedAtMs, seq: seq++ }));
  mark();
  const timer = setInterval(mark, 1000);
  try {
    await stop.promise;
  } finally {
    clearInterval(timer);
    await check.release("marker-release");
  }
}

function validSessionStem(id: string | undefined): id is string {
  if (!id) return false;
  for (const character of id) {
    const code = character.charCodeAt(0);
    if (
      code <= 0x20 ||
      code === 0x7f ||
      character === "." ||
      character === "/" ||
      character === "\\"
    )
      return false;
  }
  return true;
}

function boundaryInput(name: string, maxBytes: number): string {
  const value = process.env[name];
  if (value && value === value.trim() && Buffer.byteLength(value) <= maxBytes) {
    let valid = true;
    for (let i = 0; i < value.length && valid; i++) {
      const code = value.charCodeAt(i);
      valid = code >= 0x20 && code !== 0x7f;
    }
    if (valid) return value;
  }
  throw new FrontDoorConfigError(
    `Set ${name} to a nonempty value of at most ${maxBytes} bytes, without surrounding whitespace or control characters.`
  );
}

async function main(): Promise<number> {
  const { values } = parseArgs({
    options: {
      session: { type: "string" },
      checks: { type: "string" },
      help: { type: "boolean" },
      "peer-session": { type: "string" },
      "peer-stem": { type: "string" },
      path: { type: "string", multiple: true },
      unassigned: { type: "string", multiple: true },
      "clock-offset-ms": { type: "string" },
      "lease-child": { type: "boolean" },
    },
  });
  if (values.help) {
    console.log(usage);
    return 0;
  }
  const name = values.checks;
  const session = values.session;
  const clockOffset = Number(values["clock-offset-ms"] ?? 0);
  if (
    !validSessionStem(session) ||
    !Number.isSafeInteger(clockOffset) ||
    (!values["lease-child"] && (!name || !Object.hasOwn(cases, name)))
  )
    throw new FrontDoorConfigError(usage);
  const origin = originFrom(process.env);
  if (!isFixtureOrigin(origin)) {
    throw new FrontDoorConfigError("Use the staging store or a local HTTPS fixture.");
  }
  const client = new FrontDoorClient(origin, filesFrom(process.env));
  const file = holderFile(process.env);
  if (values["lease-child"]) return leaseChild(client, session, file, clockOffset);
  if (!name) throw new FrontDoorConfigError(usage);
  const check = new Check(name, client, session, clockOffset);
  const paths = values.path ?? [];
  const peerSession = values["peer-session"];
  const peerStem = values["peer-stem"];
  if (
    (["reserve", "alternate"].includes(name) && paths.length !== 1) ||
    Boolean(peerSession) !== Boolean(peerStem)
  )
    throw new FrontDoorConfigError(usage);
  let peerScope: BoundaryPeer | undefined;
  if (name === "boundary" && peerSession && peerStem) {
    const owner = boundaryInput("OMP_SESSION_STORE_EXPECTED_OWNER", 128);
    const database = boundaryInput("OMP_SESSION_STORE_EXPECTED_DATABASE", 63);
    peerScope = { session: peerSession, stem: peerStem, owner, database };
  }
  const writes = [
    "credentials",
    "management",
    "cipher-down",
    "own",
    "boundary",
    "reserve",
  ].includes(name);
  const held = writes && (await check.claim()).status === 200;
  if (held) check.startHeartbeat();
  try {
    switch (name) {
      case "credentials":
        await credentials(check);
        break;
      case "management":
      case "cipher-down":
        await revocation(check);
        break;
      case "credentials-replica":
        await replica(check);
        break;
      case "own":
        await check.own(paths);
        break;
      case "boundary":
        await boundary(check, peerScope, values.unassigned ?? [], paths);
        break;
      case "renew":
      case "generation":
        await renewal(check, name === "generation");
        break;
      case "lease":
        await lease(check, file);
        break;
      case "alternate":
        await alternate(check, paths[0]);
        break;
      case "marker":
        await marker(check, file);
        break;
      case "launcher-token":
        await check.step("launcher-token", "read", { path: `${check.stem}.jsonl` }, 401);
        break;
      case "reserve":
        await check.step("reserve", "reserve", { ...check.wire, path: paths[0] }, 200, {
          path: paths[0],
        });
        break;
    }
  } finally {
    if (held) await check.release("release", cleanupExpectation(name));
  }
  return check.exit;
}

if (import.meta.main)
  process.exitCode = await main().catch((error: unknown) =>
    error instanceof TypeError
      ? commandFailure(new FrontDoorConfigError(usage))
      : commandFailure(error)
  );
