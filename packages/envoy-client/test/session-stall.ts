import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { DELIVERY_CAPABILITIES, EnvelopeSchema, legacyAgentSubject } from "@legion/contracts";
import { settled, span, until } from "@legion/test-fixtures/wait";
import { connect, Events, type KV, type NatsConnection, StringCodec } from "nats";
import { z } from "zod";
import { createConsumerDelivery } from "../src/consumer-delivery";
import { createDeliveryLedger } from "../src/delivery-ledger";
import { createEnvoyClient, type EnvoyClient, type SessionState } from "../src/transport";
import { delivered } from "./delivered";
import {
  type EnvoyStack,
  envoyStackEnabled,
  readInRow,
  startStoppableEnvoyStack,
  throwIfExited,
  throwIfRowEnded,
  useEnvoyStackDirectory,
} from "./envoy-stack";

const { ENVOY_SESSION_STALL_CHILD } = process.env;

const HEARTBEAT_MS = 2_000;
const LIVE_WINDOW_MS = 10_000;
const GONE_HORIZON_MS = 60_000;
const REAP_INTERVAL_MS = 2_000;
const SESSION_MAX_AGE_MS = 30 * 60_000;

const ROLE_CLAIM_BUCKET = "envoy_roles";
const OBSERVER_SESSION = "ses_session_stall_observer";
const PLUGIN = { name: "@legion/envoy-client", version: "session-stall-rig" };

const goDuration = (ms: number): string => `${ms}ms`;

const StateSchema = z.enum(["live", "unresponsive", "gone"]);

const SessionRowSchema = z.object({
  session_id: z.string(),
  state: StateSchema,
  last_seen: z.number().int(),
});

const NoLiveSessionSchema = z.object({
  error: z.string(),
  state: StateSchema,
  last_seen: z.number().int().optional(),
});

const RoleHolderSchema = z.object({
  role: z.string(),
  holder: z.string(),
  last_seen: z.number().int(),
  holder_state: StateSchema.optional(),
});

const RoleRefusalSchema = z.object({
  error: z.string(),
  reason: z.string(),
  holder: z.string().optional(),
  holder_state: StateSchema.optional(),
  last_seen: z.number().int().optional(),
  claim_released: z.boolean().optional(),
});

const RoleClaimSchema = z.object({
  holder_session_id: z.string(),
  claimed_at: z.number().int(),
  previous_session_id: z.string().optional(),
});

const ChildConfigSchema = z.object({
  envoyUrl: z.string(),
  natsUrl: z.string(),
  sessionID: z.string(),
  role: z.string(),
  directory: z.string(),
  title: z.string(),
  heartbeatMs: z.number().int().positive(),
});

const ChildEventSchema = z.discriminatedUnion("event", [
  z.object({ event: z.literal("registered") }),
  z.object({ event: z.literal("role"), claimed: z.boolean() }),
  z.object({ event: z.literal("message"), text: z.string(), seq: z.number().int() }),
  z.object({ event: z.literal("gap"), message: z.string() }),
  z.object({ event: z.literal("failed"), what: z.string(), error: z.string() }),
]);

type ChildConfig = z.infer<typeof ChildConfigSchema>;
type ChildEvent = z.infer<typeof ChildEventSchema>;
type RoleClaim = z.infer<typeof RoleClaimSchema>;

async function runSessionChild(config: ChildConfig): Promise<never> {
  const say = (event: ChildEvent): void => {
    process.stdout.write(`${JSON.stringify(event)}\n`);
  };
  const client = createEnvoyClient({ baseUrl: config.envoyUrl, fetch });
  const subject = legacyAgentSubject(config.sessionID);
  const nats = await connect({ servers: [config.natsUrl], name: config.sessionID });
  const codec = StringCodec();
  const ledger = createDeliveryLedger({
    host: {
      sessionID: () => config.sessionID,
      followedSubjects: () => [subject],
      showFailureNotice: async () => undefined,
      failureNoticeFailed: (_notice, error) =>
        say({ event: "failed", what: "a failure notice", error: String(error) }),
      log: (message, error) => say({ event: "failed", what: message, error: String(error) }),
      write: () => undefined,
    },
  });
  const delivery = createConsumerDelivery({
    sessionID: config.sessionID,
    ledger,
    host: {
      deliver: (frame) => {
        say({
          event: "message",
          text: EnvelopeSchema.parse(JSON.parse(frame.data)).payload_summary,
          seq: frame.streamSeq,
        });
        frame.done();
      },
      gap: (notice) => say({ event: "gap", message: notice.message }),
      log: (message, error) => say({ event: "failed", what: message, error: String(error) }),
    },
    publish: (reply, body) => nats.publish(reply, codec.encode(body)),
    persist: () => true,
  });
  const relay = nats.subscribe(delivery.subject);
  void (async () => {
    for await (const message of relay) delivery.receive(message);
  })();
  void (async () => {
    for await (const status of nats.status()) {
      if (status.type === Events.Reconnect) delivery.beginEpoch();
    }
  })();
  const register = async (): Promise<void> => {
    const answer = await client.subscribe({
      sessionID: config.sessionID,
      directory: config.directory,
      topics: [subject],
      port: 0,
      title: config.title,
      capabilities: DELIVERY_CAPABILITIES,
      driving: false,
      selfSubscribed: true,
      plugin: PLUGIN,
      delivery: delivery.registration(),
    });
    delivery.answered(answer.delivery);
    say({ event: "registered" });
  };

  await register();
  const claim = await client.setRole({ sessionID: config.sessionID, role: config.role });
  say({ event: "role", claimed: claim.claimed });
  setInterval(() => {
    void (async () => {
      try {
        await register();
      } catch (error) {
        say({ event: "failed", what: "a heartbeat pass", error: String(error) });
      }
    })();
  }, config.heartbeatMs);
  return new Promise<never>(() => undefined);
}

if (ENVOY_SESSION_STALL_CHILD !== undefined) {
  await runSessionChild(ChildConfigSchema.parse(JSON.parse(ENVOY_SESSION_STALL_CHILD)));
}

const stackDirectory = useEnvoyStackDirectory();

interface StalledSession {
  readonly sessionID: string;
  readonly role: string;
  messages(): readonly string[];
  freeze(): void;
  thaw(): void;
  kill(): Promise<void>;
  stderr(): string;
}

function startStalledSession(
  config: ChildConfig,
  stack: EnvoyStack
): { readonly session: StalledSession; readonly started: Promise<void> } {
  const child = Bun.spawn(["bun", "run", import.meta.path], {
    env: { ...process.env, ENVOY_SESSION_STALL_CHILD: JSON.stringify(config) },
    stdout: "pipe",
    stderr: "pipe",
  });
  let registered = false;
  let claimed: boolean | undefined;
  const messages: string[] = [];
  let errors = "";
  const read = async (
    stream: ReadableStream<Uint8Array>,
    onLine: (line: string) => void
  ): Promise<void> => {
    const decoder = new TextDecoder();
    let rest = "";
    for await (const chunk of stream) {
      const lines = (rest + decoder.decode(chunk, { stream: true })).split("\n");
      rest = lines.pop() ?? "";
      for (const line of lines) onLine(line);
    }
  };
  void read(child.stdout, (line) => {
    if (line.trim() === "") return;
    const event = ChildEventSchema.parse(JSON.parse(line));
    if (event.event === "registered") registered = true;
    if (event.event === "role") claimed = event.claimed;
    if (event.event === "message") messages.push(event.text);
    if (event.event === "gap") errors += `a gap notice: ${event.message}\n`;
    if (event.event === "failed") errors += `${event.what}: ${event.error}\n`;
  }).catch((error: unknown) => {
    errors += `reading the session's output: ${String(error)}\n`;
  });
  void read(child.stderr, (line) => {
    errors += `${line}\n`;
  }).catch(() => undefined);
  const session: StalledSession = {
    sessionID: config.sessionID,
    role: config.role,
    messages: () => messages,
    freeze: () => child.kill("SIGSTOP"),
    thaw: () => {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGCONT");
    },
    kill: async () => {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
      await child.exited;
    },
    stderr: () => errors,
  };
  const started = until(
    `${config.sessionID}'s registration and its claim of ${config.role}`,
    async () => {
      if (registered && claimed === true) return true;
      if (claimed === false) {
        await session.kill();
        throw new Error(
          `the listener refused the stalled session's claim of ${config.role}: ${errors}`
        );
      }
      const exited = stack.exited();
      if (exited !== undefined) {
        await session.kill();
        throw new Error(`waiting for the stalled session's registration and claim: ${exited}`);
      }
      if (child.exitCode !== null || child.signalCode !== null) {
        await session.kill();
        const code = child.exitCode ?? child.signalCode;
        throw new Error(
          `the stalled session exited (${code}) before it claimed ${config.role}: ${errors}`
        );
      }
      return false;
    }
  ).then(() => undefined);
  return { session, started };
}

interface Sighting {
  readonly state: SessionState;
  readonly lastSeen: number;
}

async function sighting(
  envoyUrl: string,
  sessionID: string,
  ended: AbortSignal
): Promise<Sighting> {
  const path = `/v1/registry/${encodeURIComponent(sessionID)}?include=unresponsive`;
  const response = await fetch(`${envoyUrl}${path}`, { signal: ended });
  const body: unknown = await response.json();
  if (response.ok) {
    const row = SessionRowSchema.parse(body);
    return { state: row.state, lastSeen: row.last_seen };
  }
  if (response.status !== 404) {
    throw new Error(`GET ${path} answered ${response.status}: ${JSON.stringify(body)}`);
  }
  const refusal = NoLiveSessionSchema.parse(body);
  return { state: refusal.state, lastSeen: refusal.last_seen ?? 0 };
}

async function rowRead<T>(
  stack: EnvoyStack,
  ended: AbortSignal,
  doing: string,
  read: () => T | Promise<T>
): Promise<T> {
  throwIfRowEnded(ended, doing);
  throwIfExited(stack, doing);
  return await readInRow(ended, doing, () => stack.exited(), read);
}

function untilRow<T>(
  what: string,
  stack: EnvoyStack,
  ended: AbortSignal,
  read: () => T | Promise<T>
) {
  return until(what, () => rowRead(stack, ended, `waiting for ${what}`, read));
}

function waitForState(
  stack: EnvoyStack,
  ended: AbortSignal,
  sessionID: string,
  want: SessionState,
  what = `${sessionID} to read ${want}`
): Promise<Sighting> {
  return untilRow(what, stack, ended, async () => {
    const seen = await sighting(stack.envoyUrl, sessionID, ended);
    return seen.state === want ? seen : undefined;
  });
}

type RoleAnswer =
  | { readonly status: number; readonly holder: z.infer<typeof RoleHolderSchema> }
  | { readonly status: number; readonly refusal: z.infer<typeof RoleRefusalSchema> };

async function roleAnswer(envoyUrl: string, role: string, ended: AbortSignal): Promise<RoleAnswer> {
  const response = await fetch(`${envoyUrl}/v1/roles/${encodeURIComponent(role)}`, {
    signal: ended,
  });
  const body: unknown = await response.json();
  return response.ok
    ? { status: response.status, holder: RoleHolderSchema.parse(body) }
    : { status: response.status, refusal: RoleRefusalSchema.parse(body) };
}

async function roleClaim(claims: KV, role: string): Promise<RoleClaim | undefined> {
  const entry = await claims.get(role);
  if (entry === null || entry.operation !== "PUT") return undefined;
  return RoleClaimSchema.parse(JSON.parse(entry.string()));
}

describe.skipIf(!envoyStackEnabled)("a session its box stalls", () => {
  let stack: EnvoyStack | undefined;
  let stopStack: (() => Promise<void>) | undefined;
  let nats: NatsConnection | undefined;
  let claims: KV | undefined;
  let child: StalledSession | undefined;
  let client: EnvoyClient | undefined;
  let spawnedAt = 0;

  let rowEnd = new AbortController();

  const rig = () => {
    if (
      stack === undefined ||
      claims === undefined ||
      child === undefined ||
      client === undefined
    ) {
      throw new Error("the session-stall rig did not start");
    }
    return { stack, claims, child, client, ended: rowEnd.signal };
  };
  const liveRig = async () => {
    const started = rig();
    const { sessionID } = started.child;
    await waitForState(started.stack, started.ended, sessionID, "live");
    return started;
  };

  beforeAll(async () => {
    const start = startStoppableEnvoyStack({
      work: stackDirectory,
      listenerEnv: {
        ENVOY_SESSION_LIVE_WINDOW: goDuration(LIVE_WINDOW_MS),
        ENVOY_SESSION_GONE_HORIZON: goDuration(GONE_HORIZON_MS),
        ENVOY_SESSION_REAP_INTERVAL: goDuration(REAP_INTERVAL_MS),
        ENVOY_ROLE_CLAIM_REAP_INTERVAL: goDuration(REAP_INTERVAL_MS),
        ENVOY_SESSION_MAX_AGE: goDuration(SESSION_MAX_AGE_MS),
      },
    });
    stopStack = start.stop;
    const started = await settled("the Envoy stack's start", start.started);
    stack = started;
    client = createEnvoyClient({ baseUrl: started.envoyUrl, fetch });
    spawnedAt = Date.now();
    const childStart = startStalledSession(
      {
        envoyUrl: started.envoyUrl,
        natsUrl: started.natsUrl,
        sessionID: `ses_stalled_${process.pid}`,
        role: "session-stall-reviewer",
        directory: "/test/session-stall",
        title: "Stalled session",
        heartbeatMs: HEARTBEAT_MS,
      },
      started
    );
    child = childStart.session;
    await childStart.started;
    nats = await connect({ servers: [started.natsUrl], name: "session-stall-observer" });
    claims = await nats.jetstream().views.kv(ROLE_CLAIM_BUCKET, { bindOnly: true });
  });

  afterAll(async () => {
    if (child !== undefined) await settled("the stalled session's exit", child.kill());
    if (nats !== undefined) await settled("the observer's NATS close", nats.close());
    if (stopStack !== undefined) await settled("the Envoy stack's stop", stopStack());
  });

  beforeEach(() => {
    rowEnd = new AbortController();
  });
  afterEach(() => {
    rowEnd.abort(new Error("the row ended"));
    child?.thaw();
  });

  test("a stopped session reads unresponsive with its last registration, is listed only when the caller asks for it, and SIGCONT returns it to live", async () => {
    const { stack, child, client, ended } = await liveRig();
    const beforeFreeze = (await sighting(stack.envoyUrl, child.sessionID, ended)).lastSeen;
    throwIfRowEnded(ended, "freezing the session");
    child.freeze();

    const stalled = await waitForState(stack, ended, child.sessionID, "unresponsive");

    expect(beforeFreeze).toBeGreaterThanOrEqual(spawnedAt);
    expect(stalled.lastSeen).toBeGreaterThanOrEqual(beforeFreeze);
    expect(Date.now() - stalled.lastSeen).toBeGreaterThanOrEqual(LIVE_WINDOW_MS);

    const byDefault = await client.listSessions();
    expect(byDefault.map((row) => row.session_id)).not.toContain(child.sessionID);
    const asked = await client.listSessions({ include: "unresponsive" });
    const row = asked.find((listed) => listed.session_id === child.sessionID);
    expect(row?.state).toBe("unresponsive");
    expect(row?.last_seen).toBe(stalled.lastSeen);

    expect((await sighting(stack.envoyUrl, child.sessionID, ended)).lastSeen).toBe(
      stalled.lastSeen
    );

    throwIfRowEnded(ended, "thawing the session");
    child.thaw();
    const resumed = await waitForState(
      stack,
      ended,
      child.sessionID,
      "live",
      `${child.sessionID} to read live again`
    );
    expect(resumed.lastSeen).toBeGreaterThan(stalled.lastSeen);
    expect((await client.listSessions()).map((listed) => listed.session_id)).toContain(
      child.sessionID
    );
  });

  test("a stalled session keeps its role claim through any number of lookups, and a send to it is stored and arrives when it answers again", async () => {
    const { stack, claims, child, client, ended } = await liveRig();
    const live = `stall-live-${crypto.randomUUID()}`;
    const sentLive = delivered(
      await client.send({
        source: "agent",
        sourceSessionID: OBSERVER_SESSION,
        targetSessionID: child.sessionID,
        message: live,
      })
    );
    expect(sentLive.recipientState).toBe("live");
    const reachedLive = `${live} to reach the live session`;
    await untilRow(reachedLive, stack, ended, () => child.messages().includes(live));
    const claimed = await roleClaim(claims, child.role);
    expect(claimed?.holder_session_id).toBe(child.sessionID);

    throwIfRowEnded(ended, "freezing the session");
    child.freeze();
    const stalled = await waitForState(stack, ended, child.sessionID, "unresponsive");

    for (let lookup = 0; lookup < 5; lookup += 1) {
      const answer = await roleAnswer(stack.envoyUrl, child.role, ended);
      expect(answer.status).toBe(404);
      expect("refusal" in answer ? answer.refusal : undefined).toMatchObject({
        reason: "holder_lapsed",
        holder: child.sessionID,
        holder_state: "unresponsive",
        last_seen: stalled.lastSeen,
        claim_released: false,
      });
    }
    expect(await roleClaim(claims, child.role)).toEqual(claimed);

    const missed = `stall-missed-${crypto.randomUUID()}`;
    const sentStalled = delivered(
      await client.send({
        source: "agent",
        sourceSessionID: OBSERVER_SESSION,
        targetSessionID: child.sessionID,
        message: missed,
      })
    );
    expect(sentStalled.recipientState).toBe("unresponsive");
    expect(child.messages()).not.toContain(missed);

    throwIfRowEnded(ended, "thawing the session");
    child.thaw();
    const reachedMissed = `${missed}, sent while the session was stalled, to reach it`;
    await untilRow(reachedMissed, stack, ended, () => child.messages().includes(missed));
    await waitForState(
      stack,
      ended,
      child.sessionID,
      "live",
      `${child.sessionID} to read live again`
    );
    const back = await roleAnswer(stack.envoyUrl, child.role, ended);
    expect("holder" in back ? back.holder.holder : undefined).toBe(child.sessionID);
    expect(await roleClaim(claims, child.role)).toEqual(claimed);
  });

  test("a killed session stays unresponsive until the gone horizon, then reads gone, and only then does the reaper release its role claim", async () => {
    const { stack, claims, child, ended } = await liveRig();
    const claimed = await roleClaim(claims, child.role);
    expect(claimed?.holder_session_id).toBe(child.sessionID);

    await settled("the killed session's exit", child.kill());

    const stalled = await waitForState(stack, ended, child.sessionID, "unresponsive");
    const whileStalled = await roleAnswer(stack.envoyUrl, child.role, ended);
    expect("refusal" in whileStalled ? whileStalled.refusal : undefined).toMatchObject({
      holder: child.sessionID,
      holder_state: "unresponsive",
      claim_released: false,
    });
    expect(await roleClaim(claims, child.role)).toEqual(claimed);

    const reading = "reading the claim to the horizon";
    while (Date.now() < stalled.lastSeen + GONE_HORIZON_MS - REAP_INTERVAL_MS) {
      expect(await rowRead(stack, ended, reading, () => roleClaim(claims, child.role))).toEqual(
        claimed
      );
      await span(
        REAP_INTERVAL_MS,
        "the claim must stand through each reaper pass up to the horizon, and each pass runs on " +
          "the listener's own clock, which no state the row holds and no later action reaches"
      );
    }

    await waitForState(stack, ended, child.sessionID, "gone");
    expect(Date.now() - stalled.lastSeen).toBeGreaterThanOrEqual(GONE_HORIZON_MS);

    const released = "the role claim reaper to release the gone holder's claim";
    await untilRow(released, stack, ended, async () => {
      const answer = await roleAnswer(stack.envoyUrl, child.role, ended);
      const refusal = "refusal" in answer ? answer.refusal : undefined;
      expect(answer.status).toBe(404);
      expect(refusal?.claim_released ?? false).toBe(false);
      if (refusal?.reason === "unclaimed") return true;
      expect(refusal).toMatchObject({
        reason: "holder_lapsed",
        holder: child.sessionID,
        holder_state: "gone",
        claim_released: false,
      });
      expect([claimed, undefined]).toContainEqual(await roleClaim(claims, child.role));
      return false;
    });
    expect(await roleClaim(claims, child.role)).toBeUndefined();
  });
});
