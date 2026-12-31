import { expect } from "bun:test";
import {
  type CanonicalScope,
  type EnvoyPresence,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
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
import type { Call, Verb } from "./session-mail/types";
import { MAILBOX_STREAM, SERVICE_GRANTS, SESSION_GRANT } from "./session-hub-sources";

export const FIRST = rightsTo("ACME");
export const LATER = rightsTo("ACME", "OPS");
const STREAM = "ENVOY_MAILBOXES";
const STREAM_LEADER = "server-1";
const ANSWER_MS = 1_000;
const PAGE_LATE_MS = 300;
const EVERYTHING = { publish: [">"], subscribe: [">"] };

export const contextOf = (rights: CanonicalScope) => tokenAnswerContextId(rights, SESSION);

export const AUTHORIZATION = `authorization { users: [
${userOf("operator", EVERYTHING)}
${userOf("reads", SERVICE_GRANTS.reads)}
${userOf("fanout", SERVICE_GRANTS.fanout)}
${userOf("roles", services.role_service)}
${userOf("role-storage", services.role_storage)}
${[FIRST, LATER]
  .map(contextOf)
  .map((context) => userOf(context, SESSION_GRANT, { session: SESSION, context }))
  .join("\n")}
] }`;

export interface HubOpening {
  readonly process?: string;
  readonly session?: string;
  readonly start?: Partial<SessionMailOptions>;
  /** The rights that the sign-in names, where they are not those of its login. */
  readonly stated?: CanonicalScope;
  readonly onConnection?: (connection: NatsConnection) => void;
}

/** Beside heartbeats this connection begins with `first`, and no receipt goes out before its page, which comes late, is there. */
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

/** One session and its host over the cluster's servers, with a mailbox stream of its own. */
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

  constructor(readonly cluster: NatsCluster) {
    this.#refusedBefore = cluster.refusals().length;
  }

  /** What the servers have refused since this session began. */
  refusals(): string[] {
    return this.cluster.refusals().slice(this.#refusedBefore);
  }

  /** Nothing was refused, and neither side has a fault to tell. */
  expectQuiet(): void {
    expect(this.refusals()).toEqual([]);
    expect(this.service.faults).toEqual([]);
    expect(this.logged.filter((line) => !line.startsWith("info"))).toEqual([]);
  }

  async start(): Promise<void> {
    this.operator = await this.dial(1, "operator");
    const manager = await jetstreamManager(this.operator, { timeout: ANSWER_MS });
    if (
      await manager.streams
        .names()
        .next()
        .then((names) => names.includes(STREAM))
    )
      await manager.streams.delete(STREAM);
    await manager.streams.add({ name: STREAM, num_replicas: 3, ...MAILBOX_STREAM });
    const whole = () =>
      until("the stream to have a leader and two copies", async () => {
        const info = await manager.streams.info(STREAM).catch(() => undefined);
        const isWhole = info?.cluster?.replicas?.every(({ current }) => current);
        return isWhole && info?.cluster?.leader;
      });
    if ((await whole()) !== STREAM_LEADER) {
      await this.operator.request(
        `$JS.API.STREAM.LEADER.STEPDOWN.${STREAM}`,
        JSON.stringify({ placement: { preferred: STREAM_LEADER } })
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

  /** What a host has saved and gives back at the next start. */
  saved(mail: SessionMail): SessionMailOptions {
    const answered = new Set(this.news.flatMap((news) => news.answered));
    const list = this.news.findLast((news) => news.list !== undefined)?.list;
    const record = this.news.findLast((news) => news.projectRecord !== undefined)?.projectRecord;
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

  /** Runs `act` as the session's connection is lost, before it can be back. */
  async onLoss(act: () => void): Promise<void> {
    for await (const { type } of this.sessions.at(-1)?.status() ?? [])
      if (type === "disconnect") return act();
  }

  /** The answer to the next read takes so long that a receipt could go before it. */
  latePage(): void {
    this.service.service.plan("mail", { answer: { lateBy: PAGE_LATE_MS } });
  }

  answerAll(): void {
    this.isHolding = () => false;
    for (const answer of this.open.values()) answer();
    this.open.clear();
  }

  allConfirmed(): Promise<unknown> {
    return until("each receipt", () => {
      this.expectQuiet();
      return this.service.isAllConfirmed();
    });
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
