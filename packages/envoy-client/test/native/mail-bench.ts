import {
  type CanonicalScope,
  type EnvoyPresence,
  type NativeHeaders,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { headers, type NatsConnection } from "@nats-io/nats-core";
import type {
  HostWord,
  SessionMailHost,
  SessionMailNotice,
  SessionMailOptions,
  SessionNews,
} from "../../src/native/host";
import { MailLinks } from "../../src/native/mail-links";
import { openSessionMail, type SessionMailOpening } from "../../src/native/mail-open";
import type { SessionMail } from "../../src/native/mail-options";
import { NativeMail } from "../../src/native/native-mail";
import { envelopeText } from "./envelope-text";
import { REVIEWER, rightsTo, SESSION } from "./hub-bench";
import { StandInRoleService } from "./hub-service";
import { type MemoryConnection, MemoryHub } from "./memory-nats";
import { Timeline } from "./role-mail-runs/timeline";
import { SessionService } from "./session-mail/service";
import type { LiveFault, Verb } from "./session-mail/types";

/** The session and role services share one driven in-memory hub. */
export class Bench {
  readonly startedAt = 1800000000000;
  readonly clock = new Timeline(this.startedAt, 30);
  readonly hub = new MemoryHub(this.clock);
  readonly server = this.hub.connect();
  readonly service = new SessionService(this.clock);
  readonly roles: StandInRoleService;
  readonly sent: { readonly at: number; readonly subject: string; readonly data: Uint8Array }[] =
    [];
  readonly seen: string[] = [];
  readonly notices: SessionMailNotice[] = [];
  readonly logs: string[] = [];
  readonly news: SessionNews[] = [];
  readonly open = new Map<string, (word: HostWord) => void>();
  hold: "session" | "role" | undefined;
  presence: Partial<EnvoyPresence> = {};
  saved: Partial<SessionMailOptions> = {};
  save: (news: SessionNews) => Promise<void> = async () => {};
  onGive: () => void = () => {};
  beforeSignIn: () => Promise<void> = async () => {};
  refresh: (signal: AbortSignal) => Promise<boolean> = async () => true;
  links!: MailLinks;
  mail!: NativeMail;
  #ready = false;
  #rights = rightsTo("ACME");
  #changed = () => {};
  #connection: (MemoryConnection & NatsConnection) | undefined;
  #serviceConnection: string | undefined;
  readonly #connections = new Map<string, string>();

  constructor() {
    const deliver = this.hub.deliver.bind(this.hub);
    this.hub.deliver = (subject, data, reply, messageHeaders) => {
      this.sent.push({ at: this.clock.now(), subject, data });
      deliver(subject, data, reply, messageHeaders);
    };
    const heartbeatSink = new Proxy(this.server, {
      get: (target, key) => {
        if (key === "publish") return () => {};
        const value: unknown = Reflect.get(target, key);
        return typeof value === "function" ? value.bind(target) : value;
      },
    });
    this.roles = new StandInRoleService(
      { calls: this.server, pushes: this.server, heartbeats: heartbeatSink },
      this.clock
    );
    for (const verb of ["heartbeat", "list", "mail", "receipt", "refuse"] as const) {
      this.server.subscribe(`envoy.catchup.v1.${verb}.session.*.*`, {
        callback: (error, message) => {
          if (error !== null) throw error;
          const context = message.subject.split(".").at(-1) ?? "";
          const connection = this.#connections.get(context);
          if (connection === undefined) throw new Error("unknown service connection");
          const fields: NativeHeaders = [...(message.headers ?? [])].flatMap(([key, values]) =>
            values.map((value) => [key, value] as const)
          );
          this.service.send(connection, {
            subject: message.subject,
            body: message.data,
            headers: fields,
            ...(message.reply ? { reply: message.reply } : {}),
          });
        },
      });
    }
  }

  opening(): SessionMailOpening {
    const host: SessionMailHost = {
      give: (item) => {
        const isRole = "role" in item;
        const text =
          item.kind === "message" || item.kind === "copy"
            ? item.envelope.payload_summary
            : item.kind;
        this.seen.push(text);
        const answer = (word: HostWord) => item.answer(word as "handled");
        this.onGive();
        if (this.hold === (isRole ? "role" : "session")) this.open.set(text, answer);
        else answer("handled");
      },
      tell: () => {},
      tellSession: (notice) => this.notices.push(notice),
      save: async (news) => {
        this.news.push(news);
        await this.save(news);
      },
      wholeList: async () => [],
    };
    return {
      session: SESSION,
      process: "p1",
      host,
      start: { changes: [], listConfirmedAt: this.startedAt, isNew: true, ...this.saved },
      clock: this.clock,
      random: () => 0,
      log: (_level, text) => this.logs.push(text),
      presence: () => this.#presence(),
      signIn: async () => {
        await this.beforeSignIn();
        const connection = this.hub.connect();
        this.#connection = connection;
        this.#listen(this.#rights);
        const rights = this.#rights;
        return {
          connection,
          rights,
          current: () => rights === this.#rights,
          refresh: (signal: AbortSignal) => this.refresh(signal),
          follow: (changed) => {
            this.#changed = changed;
            return () => {};
          },
        };
      },
    };
  }

  session(): SessionMail {
    return openSessionMail(this.opening());
  }

  start(role = false): void {
    const { start, ...options } = this.opening();
    this.links = new MailLinks(options);
    this.mail = new NativeMail({
      ...options,
      sessionMail: start,
      wire: this.links,
      capabilities: this.links.capabilities,
    });
    this.links.start(this.mail);
    void this.mail.ready.then(() => {
      this.#ready = true;
    });
    if (role) this.mail.want(REVIEWER);
  }

  ready(): boolean {
    return this.#ready;
  }

  run(ms: number): Promise<void> {
    return this.clock.runUntil(this.clock.now() + ms);
  }

  /** What the service's next live copies to the session's present connection come with. */
  planLive(...faults: readonly LiveFault[]): void {
    this.service.planLive(this.#serviceConnection ?? "", ...faults);
  }

  calls(verb: Verb) {
    return this.service.asked.filter((call) => call.verb === verb);
  }

  broken() {
    return this.roles.faults;
  }

  store(id: number, project = "ACME", mode?: string): void {
    this.service.store(SESSION, {
      id: id.toString(16).padStart(64, "0"),
      body:
        mode === undefined
          ? envelopeText(`m${id}`)
          : JSON.stringify({
              ...JSON.parse(envelopeText(`m${id}`)),
              payload: JSON.stringify({ delivery: { mode } }),
            }),
      ...(mode === undefined
        ? {}
        : { origin_subject: `notifications.agent.${project}.${SESSION}` }),
      project,
    });
  }

  answer(text: string, word: HostWord): void {
    const answer = this.open.get(text);
    if (answer === undefined) throw new Error(`no open ${text}`);
    this.open.delete(text);
    answer(word);
  }

  break(): void {
    this.#connection?.break();
  }

  /** The client gives the connection up, as it does once its own redials have failed. */
  giveUp(): void {
    void this.#connection?.close();
  }

  comeBack(): void {
    this.#listen(this.#rights);
    this.#connection?.comeBack();
  }

  rights(projects: readonly string[]): void {
    this.#rights = rightsTo(...projects);
    this.#changed();
  }

  #listen(rights: CanonicalScope): void {
    const context = tokenAnswerContextId(rights, SESSION);
    if (this.#serviceConnection !== undefined) this.service.disconnect(this.#serviceConnection);
    this.#serviceConnection = this.service.connect(
      { session: SESSION, program: "p1", rights },
      (frame) => {
        const made = headers();
        for (const [key, value] of frame.headers) made.append(key, value);
        this.server.publish(frame.subject, frame.body, { headers: made });
      }
    );
    this.#connections.set(context, this.#serviceConnection);
  }

  #presence(): EnvoyPresence {
    return {
      protocol: 1,
      session_id: SESSION,
      client_instance_id: "p1",
      instance_missing: false,
      plugin: "test",
      plugin_version: "1",
      machine_id: "machine",
      host: "host",
      dir: "/",
      title: "session",
      capabilities: ["steer"],
      ...this.presence,
    };
  }
}
