import { expect } from "bun:test";
import {
  type CanonicalScope,
  type EnvoyPresence,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { type Truthy, until } from "@legion/test-fixtures/wait";
import { JetStreamApiError, jetstreamManager } from "@nats-io/jetstream";
import { type NatsConnection, TimeoutError } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import grants from "../../../contracts/fixtures/native-session-grant.json";
import type {
  HostWord,
  SessionMailNotice,
  SessionMailOptions,
  SessionNews,
  TopicChange,
} from "../../src/native/host";
import { openSessionMail } from "../../src/native/mail-open";
import type { SessionMail } from "../../src/native/mail-options";
import { SESSION } from "./hub-bench";
import type { NatsCluster, ServerIndex } from "./nats-cluster";
import { userOf } from "./nats-users";
import { rightsTo } from "./rights";
import services from "./service-grants.json";
import { SessionHubService } from "./session-hub-service";
import { MAILBOX_STREAM, SERVICE_GRANTS } from "./session-hub-sources";
import type { Call, Verb } from "./session-mail/types";

export const FIRST = rightsTo("ACME");
export const LATER = rightsTo("ACME", "OPS");
const STREAM = "ENVOY_MAILBOXES";
const STREAM_LEADER = "server-1";
const ANSWER_MS = 1_000;
const NO_PEERS_TO_PLACE_ON = 10_005;
const NO_LEADER = 10_008;
const NO_SUCH_STREAM = 10_059;
const PAGE_LATE_MS = 300;
const EVERYTHING = { publish: [">"], subscribe: [">"] };

export const contextOf = (rights: CanonicalScope) => tokenAnswerContextId(rights, SESSION);

export const AUTHORIZATION = `authorization { users: [
${userOf("operator", EVERYTHING)}
${userOf("reads", SERVICE_GRANTS.reads)}
${userOf("fanout", SERVICE_GRANTS.fanout)}
${userOf("roles", services.role_service)}
${[FIRST, LATER]
  .map(contextOf)
  .map((context) => userOf(context, grants, { session: SESSION, context }))
  .join("\n")}
] }`;

export interface HubOpening {
  readonly process?: string;
  readonly session?: string;
  readonly start?: Partial<SessionMailOptions>;
  readonly stated?: CanonicalScope;
  readonly onConnection?: (connection: NatsConnection) => void;
}

export function expectBegins(first: readonly Verb[], calls: readonly Call[]): void {
  const verbs: Verb[] = calls.map(({ verb }) => verb).filter((verb) => verb !== "heartbeat");
  expect(verbs.slice(0, first.length)).toEqual([...first]);
  const page = calls.find(({ verb }) => verb === "mail");
  const receipts = calls.filter(({ verb }) => verb === "receipt");
  const cameAt = page?.answers[0]?.at ?? Number.POSITIVE_INFINITY;
  expect(cameAt - (page?.at ?? 0)).toBeGreaterThanOrEqual(PAGE_LATE_MS);
  expect(receipts.length).toBeGreaterThan(0);
  expect(receipts.filter(({ at }) => at < cameAt)).toEqual([]);
}

function isNotReady(error: unknown): boolean {
  if (error instanceof TimeoutError) return true;
  const codes = [NO_PEERS_TO_PLACE_ON, NO_LEADER, NO_SUCH_STREAM];
  return error instanceof JetStreamApiError && codes.includes(error.code);
}

const onceReady = <T>(what: string, ask: () => Promise<T>) =>
  until(what, () =>
    ask().catch((error: unknown) => {
      if (isNotReady(error)) return undefined;
      throw error;
    })
  );

export class SessionHub {
  readonly startedAt = Date.now();
  readonly stored: string[] = [];
  readonly given: string[] = [];
  readonly open = new Map<string, () => void>();
  readonly news: SessionNews[] = [];
  readonly notices: SessionMailNotice[] = [];
  readonly logged: string[] = [];
  readonly sessions: NatsConnection[] = [];
  readonly callers: string[] = [];
  isHolding: (text: string) => boolean = () => false;
  service!: SessionHubService;
  operator!: NatsConnection;
  #mail: SessionMail | undefined;
  #changes: readonly TopicChange[] = [];
  #rights = FIRST;
  #changed = () => {};
  readonly #connections: NatsConnection[] = [];
  readonly #refusedBefore: number;
  #isQuiet = false;

  constructor(readonly cluster: NatsCluster) {
    this.#refusedBefore = cluster.refusals().length;
  }

  refusals(): string[] {
    return this.cluster.refusals().slice(this.#refusedBefore);
  }

  expectQuiet(): void {
    this.#isQuiet = true;
    expect(this.refusals()).toEqual([]);
    expect(this.service.faults).toEqual([]);
    expect(this.logged.filter((line) => !line.startsWith("info"))).toEqual([]);
  }

  async start(): Promise<void> {
    this.operator = await this.dial(1, "operator");
    const manager = await onceReady("the servers to have a leader", () =>
      jetstreamManager(this.operator, { timeout: ANSWER_MS })
    );
    await onceReady("the stream of the test before to be gone", async () => {
      const names = await manager.streams.names().next();
      return !names.includes(STREAM) || (await manager.streams.delete(STREAM));
    });
    await onceReady("the leader to have heard from each server that a copy goes to", () =>
      manager.streams.add({ name: STREAM, num_replicas: 3, ...MAILBOX_STREAM })
    );
    const whole = () =>
      until("the stream to have a leader and two copies", async () => {
        const info = await manager.streams.info(STREAM).catch(() => undefined);
        const isWhole = info?.cluster?.replicas?.every(({ current }) => current);
        return isWhole && info?.cluster?.leader;
      });
    if ((await whole()) !== STREAM_LEADER) {
      await onceReady("the stream's leader to step down", () =>
        this.operator.request(
          `$JS.API.STREAM.LEADER.STEPDOWN.${STREAM}`,
          JSON.stringify({ placement: { preferred: STREAM_LEADER } })
        )
      );
      await until("the leader away from the session's server", async () => {
        return (await whole()) === STREAM_LEADER;
      });
    }
    this.service = new SessionHubService(
      SESSION,
      await this.dial(1, "reads"),
      await this.dial(1, "fanout", "_INBOX_envoy._fanout")
    );
  }

  async stop(): Promise<void> {
    await this.#mail?.close(0);
    await Promise.all(this.#connections.map((connection) => connection.close()));
    await this.cluster.emptied();
    if (this.#isQuiet) expect(this.refusals()).toEqual([]);
  }

  async dial(server: ServerIndex, name: string, inboxPrefix?: string): Promise<NatsConnection> {
    const connection = await connect({
      servers: [this.cluster.url(server)],
      user: name,
      pass: name,
      reconnectTimeWait: 50,
      ...(inboxPrefix === undefined ? {} : { inboxPrefix }),
    });
    this.#connections.push(connection);
    return connection;
  }

  session(opening: HubOpening = {}): SessionMail {
    const { process = "process-1", session = SESSION, start, stated, onConnection } = opening;
    this.#changes = start?.changes ?? [];
    this.#mail = openSessionMail({
      session,
      process,
      start: { changes: [], listConfirmedAt: this.startedAt, isNew: true, ...start },
      host: {
        give: (item) => {
          const text =
            item.kind === "message" || item.kind === "copy"
              ? item.envelope.payload_summary
              : item.kind;
          this.given.push(text);
          const answer = () => (item.answer as (word: HostWord) => void)("handled");
          if (this.isHolding(text)) this.open.set(text, answer);
          else setTimeout(answer, 1);
        },
        tell: () => {},
        tellSession: (notice) => this.notices.push(notice),
        save: async (news) => {
          this.news.push(news);
        },
        wholeList: async () => [],
      },
      signIn: async () => {
        const rights = this.#rights;
        const connection = await this.dial(0, contextOf(rights));
        onConnection?.(connection);
        this.sessions.push(connection);
        this.callers.push(this.service.admit(process, rights));
        return {
          connection,
          rights: stated ?? rights,
          current: () => rights === this.#rights,
          follow: (changed) => {
            this.#changed = changed;
            return () => {};
          },
        };
      },
      presence: () => presenceOf(session, process),
      log: (level, text) => this.logged.push(`${level}: ${text}`),
    });
    return this.#mail;
  }

  saved(mail: SessionMail): SessionMailOptions {
    const answered = new Set(this.news.flatMap((news) => news.answered));
    const list = this.news.filter((news) => news.list !== undefined).at(-1)?.list;
    const record = this.news
      .filter((news) => news.projectRecord !== undefined)
      .at(-1)?.projectRecord;
    return {
      changes: this.#changes.filter(({ id }) => !answered.has(id)),
      listConfirmedAt: mail.status().listConfirmedAt ?? this.startedAt,
      projectRecord: record ?? "none",
      ...(list === undefined ? {} : { savedList: { at: list.at, topics: list.topics } }),
      isNew: false,
    };
  }

  store(count: number): void {
    for (let i = 0; i < count; i += 1) {
      this.stored.push(`m${this.stored.length + 1}`);
      this.service.store(this.stored.at(-1) ?? "");
    }
  }

  async onLoss(act: () => void): Promise<void> {
    for await (const { type } of this.sessions.at(-1)?.status() ?? [])
      if (type === "disconnect") return act();
  }

  latePage(): void {
    this.service.service.plan("mail", { answer: { lateBy: PAGE_LATE_MS } });
  }

  answerAll(): void {
    this.isHolding = () => false;
    for (const answer of this.open.values()) answer();
    this.open.clear();
  }

  allConfirmed(): Promise<unknown> {
    return this.until("each receipt", () => {
      this.expectQuiet();
      return this.service.isAllConfirmed();
    });
  }

  /** The `until` of a test that uses this hub: a fault of the service ends it at once, and its error says what the hub saw. */
  until<T>(what: string, probe: () => T | PromiseLike<T>): Promise<Truthy<Awaited<T>>> {
    return until(what, () => {
      expect(this.service.faults).toEqual([]);
      return probe();
    }).catch((error: unknown) => {
      const reason = error instanceof Error ? error.message : String(error);
      throw new Error(`${reason}\n${this.#seen()}`, { cause: error });
    });
  }

  #seen(): string {
    const since = (at: number) => `${Math.round(at - this.startedAt)} ms`;
    const calls = this.service.service.asked.map(({ verb, at, answers }) => {
      const answered = answers.map((answer) => since(answer.at)).join(" and ");
      return `${verb} at ${since(at)}, answered ${answered || "never"}`;
    });
    const { stored, given, open, notices, logged } = this;
    return Bun.inspect(
      {
        now: since(Date.now()),
        stored,
        given,
        open: [...open.keys()],
        calls,
        faults: this.service.faults,
        notices,
        logged,
        mail: this.#mail?.status(),
      },
      { depth: 5 }
    );
  }

  signInWith(rights: CanonicalScope): void {
    this.#rights = rights;
    this.#changed();
  }
}

const presenceOf = (session: string, process: string): EnvoyPresence => ({
  protocol: 1,
  session_id: session,
  client_instance_id: process,
  instance_missing: false,
  plugin: "test",
  plugin_version: "1.0.0",
  machine_id: "machine",
  host: "host",
  dir: "/",
  title: "a session",
  capabilities: ["ordinary"],
});
