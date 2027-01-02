import { DELIVERY_CAPABILITIES, type Envelope, IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { keyedLayer } from "../../test/keyed-layer";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { bearerCredential } from "../bearer";
import { type DeliveryReplyArgs, type DispatchDelivery, postDeliveryReply } from "../delivery";
import { DispatchServiceError, type UnsubscribeRequest } from "../dispatch-http";
import type { HostWord, RoleGiven, RoleName } from "../native/host";
import type { SessionGap, TopicChange } from "../native/session-news";
import { FollowedTopics } from "./followed-topics";
import { digestOfWords, type HandledIdentity } from "./identity";
import { createStoreHold } from "./record-delivery";
import { createRecordRuntime, type RecordRuntime } from "./record-runtime";
import type {
  Binding,
  ConfirmedHostRecords,
  DurableEffect,
  HostRecord,
  HostWrite,
  RecordView,
  Unavailable,
} from "./records";
import { BINDING, deterministicStore, found, T0 } from "./records-test-fixtures";
import { createTopicTurns } from "./removals";
import type { SessionGiven, SessionItem, SessionNews } from "./session-mail";
import {
  type Acceptance,
  type HostMessage,
  type MailTimes,
  NeverShownError,
  type OpenRecord,
  type OpenSessionMail,
  openSessionMailHost,
  type Placed,
  type SessionMailHarness,
  type SessionMailHostSetup,
  SkippedChecksCard,
  type StopEnd,
  unsavedLines,
} from "./session-mail-host";
import { recordLost } from "./session-mail-news";
import { createSessionOutage, type SessionOutage } from "./session-outage";

const SETTLE_TURNS = 10_000;
export const MINUTE = 60_000;
export const SESSION = BINDING.sessionId;
export const NEXT = "recipient-b";
export const PROTO = "__proto__";
export const AT = {
  logId: "log-a",
  listSeq: 9_007_199_254_740_993n,
  write: "write-a",
  cameBy: 9_007_199_254_740_995n,
  aLaterField: "kept",
};
export const SAVED_AT = { ...AT, listSeq: String(AT.listSeq), cameBy: String(AT.cameBy) };
export const POST = "5b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";

const attemptOf = ({ id, attempt }: DispatchDelivery): string => `${id}:${attempt}`;

type MessageItem = Extract<SessionItem, { readonly kind: "message" }>;
type Item = Omit<Partial<MessageItem>, "kind" | "mail"> & {
  readonly mail?: Partial<MessageItem["mail"]>;
};

function itemOf(id: string, envelope: object, { mail, ...item }: Item): MessageItem {
  return {
    kind: "message",
    mail: {
      session: SESSION,
      seq: 1n,
      before: 0n,
      log_id: AT.logId,
      log_seq: 1n,
      list_seq: AT.listSeq,
      message_id: id,
      kind: "message",
      first_at: T0 + 1_000,
      publication_digest: `digest-${id}`,
      publisher: "publisher-a",
      mention_dedupe_keys: new Map(),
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
  readonly resource?: "message" | "comment";
  readonly post?: string;
  readonly mode?: "btw" | "steer";
  readonly attempt?: number;
  readonly to?: string;
  readonly by?: { readonly kind: "user" | "session"; readonly id: string };
}

export function personsMessage(
  id: string,
  body: string,
  item: Item = {},
  {
    resource = "message",
    post = POST,
    mode = "steer",
    attempt = 1,
    to = SESSION,
    by: actor = { kind: "user", id: "alice" },
  }: Sending = {}
): MessageItem {
  const topic = `notifications.agent.${to}`;
  const target = `session:${to}`;
  const [addressed, named] =
    resource === "message"
      ? [{ target, in_reply_to: null }, {}]
      : [
          {
            artifact_id: null,
            artifact_name: "",
            direct_session_id: to,
            reply_to: null,
            answers: null,
            ask_id: null,
            deleted_at: null,
            deleted_by: null,
            mentions: [{ target, delivery: mode, session_id: to }],
            reply_block: null,
          },
          { comment_id: post, target },
        ];
  const payload = {
    event: {
      id: 0,
      issue_key: null,
      artifact_id: null,
      project: "",
      seq: 0,
      type: `${resource}.created`,
      actor,
      notify: false,
      created_at: "2026-12-27T12:00:00Z",
      payload: {
        id: post,
        issue_key: null,
        author: actor,
        body,
        ...addressed,
        created_at: "2026-12-27T12:00:00Z",
        edited_at: null,
        deliveries: [],
      },
    },
    delivery: { attempt, mode, ...named },
  };
  const envelope = {
    event_id: `event-${id}`,
    source: "dispatch",
    source_event_id: `event-${id}`,
    topic,
    dedupe_key: `dispatch:${resource}:${post}:1`,
    issued_at: T0,
    payload_summary: body,
    payload: JSON.stringify(payload),
    trace_id: `trace-${id}`,
  };
  return itemOf(id, envelope, { ...item, mail: { origin_subject: topic, ...item.mail } });
}

export function loss(fields: Partial<SessionGap> = {}): SessionGap {
  const said = { kind: "lost", session: SESSION, mailbox_id: "mailbox-a", since: T0, ...fields };
  return { gap_id: digestOfWords(Object.values(said).join("/")).slice(0, 32), ...said };
}

export function gap({ followsSlept, ...fields }: Partial<SessionGap> = {}): SessionItem {
  return {
    kind: "gap",
    gap: loss(fields),
    ...(followsSlept === undefined ? {} : { followsSlept }),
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

export type NewRecord = Pick<HostRecord, "kind" | "payload">;

const ISSUE_TOPIC = "notifications.dispatch.issue.ACME-7";
const TEAM_TOPIC = "notifications.team.alpha";

export const REMOVED = {
  eventId: "dispatch-7",
  named: `${ISSUE_TOPIC}.>`,
  topics: [ISSUE_TOPIC, `${ISSUE_TOPIC}.>`],
  team: TEAM_TOPIC,
  seed: {
    kind: "follow-change",
    payload: {
      operation: "replace",
      topics: [ISSUE_TOPIC, `${ISSUE_TOPIC}.>`, TEAM_TOPIC],
      native: {
        list: {
          topics: [ISSUE_TOPIC, `${ISSUE_TOPIC}.>`, TEAM_TOPIC],
          leavesOut: [],
          at: SAVED_AT,
        },
      },
    },
  } satisfies NewRecord,
};

export function removalMessage(
  id = "removal",
  topics: readonly string[] = [REMOVED.named]
): MessageItem {
  const by = { kind: "user", id: "alice" };
  const notice = {
    ...message(id).envelope,
    event_id: REMOVED.eventId,
    source: "dispatch",
    payload: JSON.stringify({
      issue_key: "ACME-7",
      type: "subscription.removed",
      created_at: new Date(T0).toISOString(),
      actor: by,
      notify: true,
      payload: { session_id: SESSION, by, topics },
    }),
  };
  return itemOf(id, notice, {});
}

export class RemovalAgent {
  readonly followed: FollowedTopics;
  readonly handed: TopicChange[] = [];
  readonly steps: string[] = [];
  readonly removals: NonNullable<SessionMailHostSetup["removals"]>;
  open: readonly UnsubscribeRequest[] = [];
  readonly #turns = createTopicTurns(() => T0);

  constructor(...topics: readonly string[]) {
    this.followed = new FollowedTopics(topics);
    this.removals = {
      dispatch: async () => ({
        unsubscribeRequests: async () => {
          this.steps.push("list");
          return this.open;
        },
        reportUnsubscribeRequest: async (_session, eventId) => {
          this.steps.push(`report ${eventId}`);
        },
      }),
      followed: this.followed,
      turns: this.#turns,
      isFollowed: (topic) => this.followed.has(topic),
      isFollowedAfter: (topic, askedAt) => this.#turns.isFollowedAfter(topic, askedAt),
      inTurn: (_topics, ask) => ask(),
      takeOut: async (ended) => {
        for (const topic of ended) this.followed.delete(topic);
      },
      log: () => undefined,
      handOn: (changes) => this.handed.push(...changes),
    };
  }

  get asks(): readonly string[] {
    return this.handed.map(({ kind, topic }) => `${kind} ${topic}`);
  }

  follow(...topics: readonly string[]): void {
    for (const topic of topics) this.followed.add(topic);
    this.#turns.follow(topics);
  }
}

export const STOP_WORDS = { "not-run": "it did not run", "not-known": "it may have run" };

export class ReplyRoute {
  readonly requests: {
    readonly path: string;
    readonly key: string | null;
    readonly body: unknown;
  }[] = [];
  readonly accepted: {
    readonly body?: string | undefined;
    readonly error?: string | undefined;
  }[] = [];
  outages = 0;
  readonly #target: string;
  readonly #successors: readonly string[];

  constructor(target: string, successors: readonly string[]) {
    this.#target = target;
    this.#successors = successors;
  }

  async during(run: () => Promise<void>): Promise<void> {
    const otherFetch = globalThis.fetch;
    globalThis.fetch = Object.assign(
      keyedLayer((input: string | URL | Request, init?: RequestInit) =>
        this.#answer(
          input instanceof Request ? new Request(input, init) : new Request(input.toString(), init)
        )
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
    const { pathname, search } = new URL(request.url);
    if (request.method === "GET") {
      const deliveries = [{ attempt: 1, session_id: this.#target }];
      return Response.json({ message: { id: POST, deliveries }, replies: [] });
    }
    const reply = (await request.json()) as DeliveryReplyArgs & {
      readonly actor: { readonly id: string };
    };
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    this.requests.push({ path: `${pathname}${search}`, key, body: reply });
    if (this.outages > 0) {
      this.outages -= 1;
      return Response.json({ code: "ENVOY_UNAVAILABLE", error: "no answer" }, { status: 503 });
    }
    const { actor, body, error, command_outcome: outcome } = reply;
    const isSuccessor = this.#successors.includes(actor.id);
    if (actor.id !== this.#target && !(isSuccessor && outcome === undefined))
      return Response.json({ code: "REPLY_FORBIDDEN", error: "not its message" }, { status: 403 });
    this.accepted.push({ body, error });
    return Response.json({ id: "reply-1", body, in_reply_to: POST });
  }
}

export class World {
  readonly timeline = new Timeline(T0, SETTLE_TURNS);
  readonly store = deterministicStore(false);
  readonly read: string[] = [];
  readonly shown: HostMessage[] = [];
  readonly commands: string[] = [];
  readonly asked: string[] = [];
  readonly posts: { readonly id: string; readonly result: DeliveryReplyArgs }[] = [];
  readonly claims: RoleName[] = [];
  readonly keys = new Set<string | undefined>();
  readonly taken = new Set<string>();
  readonly logged: string[] = [];
  isBusy = false;
  hasQueue = false;
  accept: (
    delivery: DispatchDelivery,
    signal: AbortSignal,
    isNew: () => Promise<boolean>
  ) => Promise<Acceptance> = async (delivery) => ({ kind: "taken", delivery });
  refusePost: () => Error | undefined = () => undefined;
  replyRoute: ReplyRoute | undefined;
  onPlace: () => void = () => undefined;
  isNeverShown = false;
  readonly rejects = new Set<string>();
  readonly rejectsOnce = new Set<string>();
  readonly drops = new Map<string, Promise<void>>();
  mayHaveSeen: boolean | Promise<boolean> = false;
  knowsHandOver = false;
  isUnread = false;
  savesHandOver = false;
  stillHandling: SessionMailHarness["stillHandling"] = () => undefined;
  takeOver: NonNullable<SessionMailHarness["takeOver"]> = () => undefined;
  readonly owes = new Map<string, () => Promise<void>>();
  takesBack: "as it is" | "not-known" | "seen" = "as it is";
  readonly askedBackForStop: boolean[] = [];
  takingBack: Promise<void> | undefined;
  readonly givesUp = new Map<string, (end: StopEnd) => void>();
  mailTimes: Partial<MailTimes> = {};
  readonly earlier = new Map<string, World>();
  readonly slow = new Map<string, Promise<void>>();
  noAnswer: string | undefined;
  holdWrite: (batch: readonly HostRecord[]) => Promise<void> | undefined = () => undefined;
  writes = 0;
  kill: { readonly at: number; readonly when: "before" | "after" } | undefined;
  losesAnswerAt: number | undefined;
  follows: readonly string[] = [];
  readonly ended: (readonly string[])[] = [];
  readonly restored: (readonly string[])[] = [];
  endFollows: (topics: readonly string[]) => Promise<void> = async (topics) => {
    this.ended.push(topics);
  };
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

  openRecord(): OpenRecord {
    return { binding: this.binding, records: this.store.open() };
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

  relayRecords(): RecordRuntime {
    const { binding } = this;
    const store = this.store.open();
    return createRecordRuntime({
      journal: {
        binding,
        store,
        place: "the store of this test",
        tellsSaves: true,
        isOpen: () => true,
        open: () => store.read(binding),
        effectOf: (row) => store.confirmRow(binding, row),
        writeEntry: () => undefined,
        savedEntry: async () => ({ kind: "found", value: undefined }),
        took: () => undefined,
        mayOwnLine: async () => ({ kind: "found", value: false }),
        branchMoved: () => undefined,
      },
      log: (line) => this.logged.push(line),
      outage: {
        waits: () => undefined,
        refused: () => undefined,
        openRefused: () => undefined,
        answered: () => undefined,
        sessionChanged: () => undefined,
        close: () => undefined,
      },
    });
  }

  async start(options: Partial<SessionMailHostSetup> = {}): Promise<Process> {
    const process = this.launch();
    await process.open(options);
    return process;
  }

  async startWithLostRecord(options: Partial<SessionMailHostSetup> = {}): Promise<Process> {
    this.seed({ kind: "native-session", payload: recordLost(this.timeline.now()) });
    return this.start(options);
  }

  async openBeside(options: Partial<SessionMailHostSetup> = {}): Promise<Process> {
    const process = this.#next();
    await process.open(options);
    return process;
  }

  launch(): Process {
    this.#process?.end();
    this.mailTimes = {};
    this.#waiting = [];
    return this.#next();
  }

  #next(): Process {
    const newId = (): string => {
      this.#ids += 1;
      return `id-${this.#ids}`;
    };
    const process = new Process(this, newId);
    this.#process = process;
    return process;
  }

  whenFree(go: () => void): void {
    if (this.isBusy) this.#waiting.push(go);
    else go();
  }
}

export class NextWorld extends World {
  override get binding(): Binding {
    return { ...BINDING, sessionId: NEXT };
  }
}

export class ProtoWorld extends World {
  override get binding(): Binding {
    return { ...BINDING, sessionId: PROTO };
  }
}

export class Process {
  onAnswer: () => void = () => undefined;
  readonly #world: World;
  readonly #answers = new Map<object, HostWord>();
  #isAlive = true;
  #mail: OpenSessionMail | undefined;
  readonly harness: SessionMailHarness;
  readonly outage: SessionOutage;
  readonly #note: (text: string) => Promise<boolean>;
  readonly #newId: () => string;

  constructor(world: World, newId: () => string) {
    this.#world = world;
    this.#newId = newId;
    this.harness = this.#harness();
    this.#note = unsavedLines({
      sessionId: world.binding.sessionId,
      harness: this.harness,
      failed: (error) => world.logged.push(String(error)),
      newId,
    });
    this.outage = createSessionOutage({
      clock: world.timeline,
      note: this.#note,
      save: async () => true,
      told: new Set(),
    });
  }

  get mail(): OpenSessionMail {
    if (this.#mail === undefined) throw new Error("the host did not open");
    return this.#mail;
  }

  setup(): SessionMailHostSetup {
    const { timeline, logged } = this.#world;
    return {
      binding: this.#world.binding,
      records: this.#records(),
      harness: this.harness,
      hold: createStoreHold({
        awaitRetry: () => {
          const { promise, resolve } = Promise.withResolvers<void>();
          timeline.setTimer(250, resolve);
          return promise;
        },
        now: () => timeline.now(),
      }),
      outage: this.outage,
      claimRole: (role) => this.#world.claims.push(role),
      roleAnswered: () => undefined,
      note: this.#note,
      opening: new AbortController().signal,
      listStands: Promise.resolve(undefined),
      mailTimes: () => ({ nothingMissingAt: new Map(), ...this.#world.mailTimes }),
      takes: () => DELIVERY_CAPABILITIES,
      clock: timeline,
      clockOffset: () => undefined,
      log: (line) => logged.push(line),
      newId: this.#newId,
      startsFirst: false,
      recordOf: async (session) => this.#world.earlier.get(session)?.openRecord(),
    };
  }

  async open(options: Partial<SessionMailHostSetup>): Promise<void> {
    void openSessionMailHost({ ...this.setup(), ...options }).then((mail) => {
      this.#mail = mail;
    });
    await this.#world.settle();
  }

  end(): void {
    this.#isAlive = false;
    void this.#mail?.close();
  }

  get isAlive(): boolean {
    return this.#isAlive;
  }

  give(item: SessionItem): object {
    const key = {};
    const answer = (word: HostWord): void => this.#answer(key, word);
    void this.mail.host.give({ ...item, answer } as SessionGiven);
    return key;
  }

  giveRole(
    role: RoleName,
    item: Omit<Extract<RoleGiven, { readonly kind: "copy" }>, "role" | "answer">
  ): object {
    const key = {};
    const answer = (word: HostWord): void => this.#answer(key, word);
    void this.mail.host.give({ ...item, role, answer });
    return key;
  }

  giveUnreadable(role: RoleName, copy: string): object {
    const key = {};
    const answer = (word: HostWord): void => this.#answer(key, word);
    void this.mail.host.give({ kind: "unreadable", copy, role, answer });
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

  answerTo(key: object): HostWord | undefined {
    return this.#answers.get(key);
  }

  async handle(item: SessionItem): Promise<HostWord | undefined> {
    const key = this.give(item);
    await this.#world.settle();
    return this.answerTo(key);
  }

  #answer(key: object, word: HostWord): void {
    if (this.#answers.has(key)) throw new Error("the host answered one call twice");
    if (!this.#isAlive) return;
    this.#answers.set(key, word);
    this.onAnswer();
  }

  #records(): ConfirmedHostRecords {
    const world = this.#world;
    const records = world.store.open();
    const receipted = (binding: Binding, saved: HostWrite): HostWrite =>
      saved.kind === "committed" ? { ...saved, receipt: { ...saved.receipt, binding } } : saved;
    const write = async <Answer>(
      batch: readonly HostRecord[],
      save: () => Promise<Answer>
    ): Promise<Answer | Unavailable> => {
      const held = world.holdWrite(batch);
      if (held !== undefined) await held;
      if (!this.#isAlive) return new Promise(() => undefined);
      world.writes += 1;
      if (world.losesAnswerAt === world.writes) {
        world.losesAnswerAt = undefined;
        await save();
        return { kind: "unavailable", reason: "the answer was lost" };
      }
      if (world.kill?.at !== world.writes) return await save();
      if (world.kill.when === "after") await save();
      this.end();
      return new Promise(() => undefined);
    };
    return {
      ...records,
      append: (binding, batch) =>
        write(batch, async () => receipted(binding, await records.append(binding, batch))),
      appendIf: (binding, batch, may) =>
        write(batch, async () => {
          const saved = await records.appendIf(binding, batch, may);
          return saved.kind === "refused" ? saved : receipted(binding, saved);
        }),
    };
  }

  #place(
    identity: HandledIdentity,
    text: string,
    givenUp?: Promise<StopEnd>,
    begin?: () => Promise<void>,
    shouldShow?: () => boolean | Promise<boolean>
  ): Placed<DurableEffect> {
    const world = this.#world;
    const admitted = Promise.withResolvers<void>();
    const effect = Promise.withResolvers<DurableEffect>();
    let state: "queued" | "seen" | "gone" | StopEnd = "queued";
    void givenUp?.then((end) => {
      state = end;
    });
    void world.drops.get(text)?.then(() => {
      if (!world.drops.delete(text) || state !== "queued") return;
      state = "gone";
      effect.reject(new Error("the harness dropped it"));
    });
    queueMicrotask(world.onPlace);
    const show = (): void => {
      if (!this.#isAlive || state !== "queued") return;
      const decision = world.isNeverShown ? false : shouldShow?.();
      if (decision instanceof Promise) {
        void decision.then(place, effect.reject);
        return;
      }
      place(decision);
    };
    const place = (shown: boolean | undefined): void => {
      if (!this.#isAlive || state !== "queued") return;
      if (shown === false) {
        admitted.resolve();
        effect.reject(
          world.isNeverShown
            ? new NeverShownError("the harness cannot show it")
            : new SkippedChecksCard()
        );
        return;
      }
      if (world.rejects.has(text) || world.rejectsOnce.delete(text)) {
        const error = new Error("the harness takes nothing now");
        admitted.reject(error);
        effect.reject(error);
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
    };
    if (begin === undefined) world.whenFree(show);
    else void begin().then(() => world.whenFree(show), effect.reject);
    if (world.hasQueue) admitted.resolve();
    return {
      admitted: admitted.promise,
      effect: effect.promise,
      takeBack: async (forStop = false) => {
        world.askedBackForStop.push(forStop);
        if (world.takingBack !== undefined) await world.takingBack;
        if (forStop && state === "not-run") return "taken";
        if (forStop && state === "not-known") return "not-known";
        if (state !== "queued") return "seen";
        if (world.takesBack !== "as it is") return world.takesBack;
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
      stopWords: STOP_WORDS,
      follows: () => world.follows,
      endFollows: (topics) => world.endFollows(topics),
      restoreFollows: async (follows: readonly { readonly topic: string }[]) => {
        const topics = follows.map(({ topic }) => topic);
        world.restored.push(topics);
        world.follows = [...new Set([...world.follows, ...topics])];
      },
      show: (message, begin, owe) => {
        const { identity, rendered, lines, startsTurn } = message;
        world.shown.push(message);
        const words =
          rendered.delivery?.body ?? rendered.envelope?.payload_summary ?? rendered.content;
        if (owe !== undefined) world.owes.set(words, owe);
        const text = wordsOf(lines, startsTurn ? words : `(card) ${words}`);
        return this.#place(
          identity,
          text,
          undefined,
          world.savesHandOver ? begin : undefined,
          rendered.shouldShowPullRequestCard
        );
      },
      note: ({ identity, text }) => this.#place(identity, text),
      isCommand: (text) => text.startsWith("!"),
      accept: async (delivery, signal, _rendered, isNew) => {
        if (delivery.mode === "btw") return { kind: "card" };
        const word = await world.accept(delivery, signal, isNew);
        if (word.kind === "taken") world.taken.add(attemptOf(delivery));
        return word;
      },
      carryOut: ({ identity, delivery, lines }, begin) => {
        if (delivery.mode === "btw") {
          world.asked.push(delivery.body);
          const answer = async () => {
            await world.slow.get(delivery.body);
            const result =
              world.noAnswer === undefined
                ? { body: `answer to ${delivery.body}` }
                : { error: world.noAnswer };
            return { kind: "answered-side-question" as const, result };
          };
          return { admitted: Promise.resolve(), effect: answer(), takeBack: async () => "seen" };
        }
        if (!delivery.body.startsWith("!")) {
          const givenUp = Promise.withResolvers<StopEnd>();
          world.givesUp.set(delivery.body, givenUp.resolve);
          const words = wordsOf(lines, `turn: ${delivery.body}`);
          const placed = this.#place(identity, words, givenUp.promise);
          return {
            admitted: placed.admitted,
            effect: Promise.race([
              placed.effect.then((effect) => ({ kind: "conversation" as const, effect })),
              givenUp.promise.then((end) => ({ kind: "stopped" as const, end })),
            ]),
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
      knowsHandOver: () => world.knowsHandOver,
      mayHaveSeen: async () => world.mayHaveSeen,
      isUnread: async () => world.isUnread,
      stillHandling: (identity) => world.stillHandling(identity),
      takeOver: (identity) => world.takeOver(identity),
    };
  }
}
