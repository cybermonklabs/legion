import { type Envelope, IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { bearerCredential } from "../bearer";
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  postDeliveryReply,
  type RenderInboundResult,
} from "../delivery";
import { DispatchServiceError } from "../dispatch-http";
import type {
  RoleGiven,
  RoleName,
  RoleWord,
  SessionGiven,
  SessionItem,
  SessionNews,
} from "../native/host";
import type { HandledIdentity } from "./identity";
import { createStoreHold } from "./record-delivery";
import type {
  Binding,
  ConfirmedHostRecords,
  DurableEffect,
  HostRecord,
  RecordView,
} from "./records";
import { BINDING, deterministicStore, found, T0 } from "./records-test-fixtures";
import {
  type Acceptance,
  type HostMessage,
  type MailTimes,
  NeverShownError,
  type OpenSessionMail,
  openSessionMailHost,
  type Placed,
  type SessionMailHarness,
  type SessionMailHostSetup,
} from "./session-mail-host";

const SETTLE_TURNS = 10_000;
export const MINUTE = 60_000;
export const SESSION = BINDING.sessionId;
/** An id that every plain object has a field for. */
export const PROTO = "__proto__";
/** `cameBy` is 0, which is a move too, and the last field is one that the host does not know. */
export const AT = {
  logId: "log-a",
  listSeq: 9_007_199_254_740_993n,
  cameBy: 0,
  aLaterField: "kept",
};
export const POST = "5b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";

const attemptOf = ({ id, attempt }: DispatchDelivery): string => `${id}:${attempt}`;

type MessageItem = Extract<SessionItem, { readonly kind: "message" }>;
type Item = Omit<Partial<MessageItem>, "kind" | "mail" | "envelope"> & {
  readonly mail?: Partial<MessageItem["mail"]>;
};

function itemOf(id: string, envelope: object, { mail, ...item }: Item): MessageItem {
  return {
    kind: "message",
    mail: {
      message_id: id,
      first_at: T0 + 1_000,
      publication_digest: `digest-${id}`,
      origin_subject: `notifications.agent.${SESSION}`,
      origin_project: "project-a",
      body: JSON.stringify(envelope),
      ...mail,
    },
    envelope: envelope as Envelope,
    ...item,
  };
}

export function message(id: string, words = id, item: Item = {}): MessageItem {
  const envelope = {
    event_id: `event-${id}`,
    source: "agent",
    source_session: "sender-a",
    source_event_id: `event-${id}`,
    topic: `notifications.agent.${SESSION}`,
    dedupe_key: `publish.${id}`,
    issued_at: T0,
    payload_summary: words,
    trace_id: `trace-${id}`,
  };
  return itemOf(id, envelope, item);
}

export function roleCopy(
  { envelope, mail }: MessageItem,
  { repeat = false }: { readonly repeat?: boolean } = {}
): Omit<Extract<RoleGiven, { readonly kind: "copy" }>, "role" | "answer"> {
  const { message_id: copy, ...stored } = mail;
  return { kind: "copy", envelope, mail: { ...stored, copy, seq: 1n, repeat } };
}

interface Sending {
  readonly post?: string;
  readonly mode?: "btw" | "steer";
  readonly attempt?: number;
  /** The session that the person sent it to. */
  readonly to?: string;
  readonly by?: { readonly kind: "user" | "session"; readonly id: string };
}

export function personsMessage(
  id: string,
  body: string,
  item: Item = {},
  {
    post = POST,
    mode = "steer",
    attempt = 1,
    to = SESSION,
    by: actor = { kind: "user", id: "alice" },
  }: Sending = {}
): MessageItem {
  const topic = `notifications.agent.${to}`;
  const payload = {
    event: {
      id: 0,
      issue_key: null,
      artifact_id: null,
      project: "",
      seq: 0,
      type: "message.created",
      actor,
      notify: false,
      created_at: "2026-12-27T12:00:00Z",
      payload: {
        id: post,
        issue_key: null,
        author: actor,
        body,
        target: `session:${to}`,
        in_reply_to: null,
        created_at: "2026-12-27T12:00:00Z",
        edited_at: null,
        deliveries: [],
      },
    },
    delivery: { attempt, mode },
  };
  const envelope = {
    event_id: `event-${id}`,
    source: "dispatch",
    source_event_id: `event-${id}`,
    topic,
    dedupe_key: `dispatch:message:${post}:1`,
    issued_at: T0,
    payload_summary: body,
    payload: JSON.stringify(payload),
    trace_id: `trace-${id}`,
  };
  return itemOf(id, envelope, { ...item, mail: { origin_subject: topic, ...item.mail } });
}

type Gap = Extract<SessionItem, { readonly kind: "gap" }>["gap"];

export function gap(fields: Partial<Gap> = {}): SessionItem {
  return {
    kind: "gap",
    gap: { kind: "lost", session: SESSION, mailbox_id: "mailbox-a", since: T0, ...fields },
  };
}

export const news = (fields: Partial<SessionNews>): SessionNews => ({
  answered: [],
  refused: [],
  takenOff: [],
  takenOn: [],
  ...fields,
});

export const list = (...topics: readonly string[]): NonNullable<SessionNews["list"]> => ({
  topics,
  leavesOut: [],
  at: AT,
});

type NewRecord = Pick<HostRecord, "kind" | "payload">;

/**
 * Dispatch's reply route, for a message that a person sent to `target`. The session at the end of
 * the chain that starts there may reply in its own name: as a follow-up, and with no outcome of a
 * command, since it took no attempt.
 */
export class ReplyRoute {
  readonly requests: {
    readonly path: string;
    readonly key: string | null;
    readonly body: unknown;
  }[] = [];
  /** So many requests get no word from Dispatch first. */
  outages = 0;
  readonly #replacedBy = new Map([
    ["old-a", "old-b"],
    ["old-b", SESSION],
  ]);
  readonly #target: string;

  constructor(target: string) {
    this.#target = target;
  }

  async during(run: () => Promise<void>): Promise<void> {
    const otherFetch = globalThis.fetch;
    globalThis.fetch = Object.assign(
      keyedLayer((input: RequestInfo | URL, init?: RequestInit) =>
        this.#answer(new Request(input, init))
      ),
      { preconnect: otherFetch.preconnect }
    ) as typeof fetch;
    try {
      await run();
    } finally {
      globalThis.fetch = otherFetch;
    }
  }

  async #answer(request: Request): Promise<Response> {
    const { pathname, search, searchParams } = new URL(request.url);
    const body = (await request.json()) as {
      readonly actor?: { readonly id?: string };
      readonly command_outcome?: string;
    };
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    this.requests.push({ path: `${pathname}${search}`, key, body });
    if (this.outages > 0) {
      this.outages -= 1;
      return Response.json({ code: "ENVOY_UNAVAILABLE", error: "no answer" }, { status: 503 });
    }
    let last = this.#replacedBy.get(this.#target);
    for (let next = last; next !== undefined; next = this.#replacedBy.get(next)) last = next;
    const mayReply =
      body.actor?.id === last &&
      searchParams.get("follow_up") === "true" &&
      body.command_outcome === undefined;
    return mayReply
      ? Response.json({})
      : Response.json({ code: "REPLY_FORBIDDEN", error: "not its message" }, { status: 403 });
  }
}

export class World {
  readonly timeline = new Timeline(T0, SETTLE_TURNS);
  readonly store = deterministicStore(false);
  /**
   * What the agent has read, in its order. "(card)" stands before one that starts no turn, and
   * "turn:" before the words of a person whose message Dispatch let the session take.
   */
  readonly read: string[] = [];
  readonly shown: HostMessage[] = [];
  readonly commands: string[] = [];
  readonly posts: { readonly id: string; readonly result: DeliveryReplyArgs }[] = [];
  readonly keys = new Set<string | undefined>();
  /** Attempts that Dispatch let the session take. It takes the outcome of a command for no other. */
  readonly taken = new Set<string>();
  readonly logged: string[] = [];
  isBusy = false;
  hasQueue = false;
  accept: (delivery: DispatchDelivery, signal: AbortSignal) => Promise<Acceptance> = async (
    delivery
  ) => ({ kind: "taken", delivery });
  refusePost: () => Error | undefined = () => undefined;
  /** Where it stands, each answer goes through the real client to it. */
  replyRoute: ReplyRoute | undefined;
  onPlace: () => void = () => undefined;
  isNeverShown = false;
  wasRead = true;
  mayHaveSeen = false;
  takesBack: "as it is" | "not-known" = "as it is";
  /** What the library's status says. A new process starts without it. */
  mailTimes: MailTimes = {};
  readonly slow = new Map<string, Promise<void>>();
  writes = 0;
  kill: { readonly at: number; readonly when: "before" | "after" } | undefined;
  losesAnswerAt: number | undefined;
  #waiting: (() => void)[] = [];
  #process: Process | undefined;
  #ids = 0;
  #seeds = 0;

  constructor(...seeds: readonly NewRecord[]) {
    this.store.rebind(this.binding);
    this.#initialize();
    this.seed(...seeds);
  }

  get binding(): Binding {
    return BINDING;
  }

  #initialize(): void {
    this.seed({
      kind: "initialization",
      payload: { firstUpgradedAt: T0 - 1, checkpoint: { sources: [] } },
    });
  }

  loseRecord(): void {
    this.store.raw.length = 0;
    this.#initialize();
  }

  seed(...records: readonly NewRecord[]): void {
    for (const record of records) {
      this.#seeds += 1;
      this.store.raw.push(
        JSON.stringify({
          format: 1,
          required: record.kind === "initialization",
          ...this.binding,
          id: `seed-${this.#seeds}`,
          recordedAt: T0,
          ...record,
        })
      );
    }
  }

  async view(): Promise<RecordView> {
    return found(await this.store.open().read(this.binding));
  }

  settle(): Promise<void> {
    return this.timeline.runUntil(this.timeline.now());
  }

  async pass(ms: number): Promise<void> {
    await this.settle();
    await this.timeline.runUntil(this.timeline.now() + ms);
    await this.settle();
  }

  async becomeFree(): Promise<void> {
    this.isBusy = false;
    for (const go of this.#waiting.splice(0)) go();
    await this.settle();
  }

  async start(options: Partial<SessionMailHostSetup> = {}): Promise<Process> {
    this.#process?.end();
    this.mailTimes = {};
    const process = new Process(this);
    this.#process = process;
    this.#waiting = [];
    await process.open(options, () => {
      this.#ids += 1;
      return `id-${this.#ids}`;
    });
    return process;
  }

  whenFree(go: () => void): void {
    if (this.isBusy) this.#waiting.push(go);
    else go();
  }
}

export class ProtoWorld extends World {
  override get binding(): Binding {
    return { ...BINDING, sessionId: PROTO };
  }
}

export class Process {
  readonly #world: World;
  readonly #answers = new Map<object, RoleWord>();
  #isAlive = true;
  #mail: OpenSessionMail | undefined;

  constructor(world: World) {
    this.#world = world;
  }

  get mail(): OpenSessionMail {
    if (this.#mail === undefined) throw new Error("the host did not open");
    return this.#mail;
  }

  async open(options: Partial<SessionMailHostSetup>, newId: () => string): Promise<void> {
    const { timeline, logged } = this.#world;
    let silentBefore = 0;
    let silentFrom: number | undefined;
    const storeSilentMs = (): number =>
      silentBefore + (silentFrom === undefined ? 0 : timeline.now() - silentFrom);
    const opening = openSessionMailHost({
      binding: this.#world.binding,
      records: this.#records(),
      harness: this.#harness(),
      hold: createStoreHold({
        awaitRetry: () => {
          const { promise, resolve } = Promise.withResolvers<void>();
          timeline.setTimer(250, resolve);
          return promise;
        },
        refused: () => {
          silentFrom ??= timeline.now();
        },
        answered: () => {
          silentBefore = storeSilentMs();
          silentFrom = undefined;
        },
      }),
      storeSilentMs,
      mailTimes: () => this.#world.mailTimes,
      clock: timeline,
      log: (line) => logged.push(line),
      newId,
      startsFirst: false,
      record: "kept",
      ...options,
    });
    void opening.then((mail) => {
      this.#mail = mail;
    });
    await this.#world.settle();
  }

  end(): void {
    this.#isAlive = false;
    this.#mail?.close();
  }

  get isAlive(): boolean {
    return this.#isAlive;
  }

  give(item: SessionItem): object {
    const key = {};
    const answer = (word: RoleWord): void => this.#answer(key, word);
    void this.mail.host.give({ ...item, answer } as SessionGiven);
    return key;
  }

  giveRole(
    role: RoleName,
    item: Omit<Extract<RoleGiven, { readonly kind: "copy" }>, "role" | "answer">
  ): object {
    const key = {};
    void this.mail.host.give({ ...item, role, answer: (word) => this.#answer(key, word) });
    return key;
  }

  giveRoleGap(role: RoleName, at: number): object {
    const key = {};
    void this.mail.host.give({
      kind: "gap",
      at,
      role,
      answer: (word) => this.#answer(key, word),
    });
    return key;
  }

  answerTo(key: object): RoleWord | undefined {
    return this.#answers.get(key);
  }

  async handle(item: SessionItem): Promise<RoleWord | undefined> {
    const key = this.give(item);
    await this.#world.settle();
    return this.answerTo(key);
  }

  #answer(key: object, word: RoleWord): void {
    if (this.#answers.has(key)) throw new Error("the host answered one call twice");
    if (this.#isAlive) this.#answers.set(key, word);
  }

  #records(): ConfirmedHostRecords {
    const world = this.#world;
    const records = world.store.open();
    return {
      ...records,
      append: async (binding, batch) => {
        if (!this.#isAlive) return new Promise(() => undefined);
        world.writes += 1;
        if (world.losesAnswerAt === world.writes) {
          world.losesAnswerAt = undefined;
          await records.append(binding, batch);
          return { kind: "unavailable", reason: "the answer was lost" };
        }
        if (world.kill?.at !== world.writes) {
          const result = await records.append(binding, batch);
          return result.kind === "committed"
            ? { ...result, receipt: { ...result.receipt, binding } }
            : result;
        }
        if (world.kill.when === "after") await records.append(binding, batch);
        this.end();
        return new Promise(() => undefined);
      },
    };
  }

  #place(identity: HandledIdentity, text: string): Placed<DurableEffect> {
    const world = this.#world;
    const admitted = Promise.withResolvers<void>();
    const effect = Promise.withResolvers<DurableEffect>();
    let state: "queued" | "seen" | "gone" = "queued";
    queueMicrotask(world.onPlace);
    world.whenFree(() => {
      if (!this.#isAlive || state !== "queued") return;
      if (world.isNeverShown) {
        admitted.resolve();
        effect.reject(new NeverShownError("the harness cannot show it"));
        return;
      }
      state = "seen";
      world.read.push(text);
      const { row } = world.store.show(identity, true, world.timeline.now());
      admitted.resolve();
      void (async () => {
        await world.slow.get(text);
        effect.resolve(found(await world.store.open().confirmRow(world.binding, row)));
      })();
    });
    if (world.hasQueue) admitted.resolve();
    return {
      admitted: admitted.promise,
      effect: effect.promise,
      takeBack: async () => {
        if (state !== "queued") return "seen";
        if (world.takesBack === "not-known") return "not-known";
        state = "gone";
        return "taken";
      },
    };
  }

  #harness(): SessionMailHarness {
    const world = this.#world;
    const wordsOf = (lines: readonly string[], words: string): string =>
      [...lines, words].join("\n");
    return {
      show: (message) => {
        const { identity, rendered, lines, startsTurn } = message;
        world.shown.push(message);
        const words =
          rendered.delivery?.body ?? rendered.envelope?.payload_summary ?? rendered.content;
        return this.#place(identity, wordsOf(lines, startsTurn ? words : `(card) ${words}`));
      },
      note: ({ identity, text }) => this.#place(identity, text),
      isPersonsTurn: (
        rendered
      ): rendered is RenderInboundResult & { readonly delivery: DispatchDelivery } =>
        rendered.delivery !== undefined && rendered.envelope?.source === "dispatch",
      isCommand: (text) => text.startsWith("!"),
      accept: async (delivery, signal) => {
        const word = await world.accept(delivery, signal);
        if (word.kind === "taken") world.taken.add(attemptOf(delivery));
        return word;
      },
      carryOut: ({ identity, delivery, lines }, begin) => {
        if (delivery.mode === "btw")
          return {
            admitted: Promise.resolve(),
            effect: Promise.resolve({
              kind: "answered-side-question" as const,
              result: { body: `answer to ${delivery.body}` },
            }),
            takeBack: async () => "seen",
          };
        if (!delivery.body.startsWith("!")) {
          const placed = this.#place(identity, wordsOf(lines, `turn: ${delivery.body}`));
          return {
            admitted: placed.admitted,
            effect: placed.effect.then((effect) => ({ kind: "conversation" as const, effect })),
            takeBack: placed.takeBack,
          };
        }
        const free = Promise.withResolvers<void>();
        let isTaken = false;
        world.whenFree(() => {
          if (this.#isAlive && !isTaken) free.resolve();
        });
        return {
          admitted: world.hasQueue ? Promise.resolve() : free.promise,
          effect: free.promise.then(async () => {
            await begin(delivery.body);
            world.commands.push(delivery.body);
            return {
              kind: "answered-command" as const,
              result: { body: `ran ${delivery.body}`, command_outcome: "ran" as const },
            };
          }),
          takeBack: async () => {
            isTaken = true;
            return "taken";
          },
        };
      },
      findAnswer: async () => undefined,
      post: async (delivery, reply, client) => {
        if (!this.#isAlive) return new Promise(() => undefined);
        const { key, ...result } = reply;
        world.keys.add(key);
        if (world.replyRoute !== undefined)
          return postDeliveryReply(
            { url: "http://dispatch.test", credential: bearerCredential("reply-token") },
            SESSION,
            delivery,
            reply,
            undefined,
            client
          );
        const error = world.refusePost();
        if (error !== undefined) throw error;
        if (result.command_outcome !== undefined && !world.taken.has(attemptOf(delivery)))
          throw new DispatchServiceError("REPLY_FORBIDDEN", 403, "the attempt was not accepted");
        world.posts.push({ id: delivery.id, result });
      },
      mayHaveSeen: async () => world.mayHaveSeen,
      wasRead: async () => world.wasRead,
      shownBeforeRecords: "it was shown before the update",
    };
  }
}
