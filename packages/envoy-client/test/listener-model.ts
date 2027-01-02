import {
  AGENT_TOPIC_PREFIX,
  BUS_UNANSWERED_PREFIX,
  canonicalRole,
  canonicalTopic,
  claimProject,
  legacyAgentSubject,
  legacyTwin,
  ROLE_TOPIC_PREFIX,
  roleClaimKey,
  roleProject,
} from "@legion/contracts";
import { z } from "zod";
import { taskSubagentOwner } from "../src/task-subagent-address";
import { consumerDelivery } from "./subscribe-answer";

export type HoldPoint = "before-apply" | "after-apply";

export type ListenerOp = "subscribe" | "unsubscribe" | "read" | "claim" | "role" | "unmodelled";

export type HoldEnd = "released" | "failed" | "dropped" | "aborted";

export type CallEnd = "answered" | "reset" | "aborted" | "killed";

export interface Arrival {
  readonly index: number;
  readonly process: string;
  readonly route: string;
  readonly op: ListenerOp;
  readonly session: string | undefined;
  readonly topics: readonly string[];
  readonly appliedAt: number | undefined;
  readonly status: number | undefined;
  readonly body: unknown;
  readonly held: HoldPoint | undefined;
  readonly holdEnd: HoldEnd | undefined;
  readonly end: CallEnd | undefined;
}

export interface ListenerRow {
  readonly topics: readonly string[];
}

export interface RoleClaimRow {
  readonly holder: string;
  readonly clientInstanceID: string;
  readonly handedBack: boolean;
  readonly revision: number;
}

export interface ListenerHold {
  readonly reached: Promise<Arrival>;
  readonly release: () => void;
  readonly fail: (status: number, body?: unknown) => void;
  readonly drop: () => void;
}

export interface CaughtHold {
  readonly arrival: Arrival;
  readonly open: () => boolean;
  readonly waits: () => boolean;
  readonly appliedWithinMs: number;
  readonly release: () => void;
  readonly fail: (status: number, body?: unknown) => void;
  readonly drop: () => void;
}

export interface ListenerModel {
  readonly fetchFor: (process: string) => typeof fetch;
  readonly row: (sessionID: string) => ListenerRow | undefined;
  readonly log: () => readonly Arrival[];
  readonly holdNext: (match: (arrival: Arrival) => boolean, where: HoldPoint) => ListenerHold;
  readonly holdEvery: (
    match: (arrival: Arrival) => boolean,
    where: HoldPoint,
    caught: (hold: CaughtHold) => void
  ) => void;
  readonly seedRow: (sessionID: string, topics: readonly string[]) => void;
  readonly kill: (process: string) => void;
  readonly roleClaim: (role: string) => RoleClaimRow | undefined;
}

export interface RelayedMail<Message extends { readonly reply: string }> {
  readonly send: (subject: string, message: Message, push: RelayPush<Message>) => void;
  readonly subscribed: (subject: string, push: RelayPush<Message>) => void;
  readonly answered: (reply: string, answer: string) => void;
}

type RelayPush<Message> = (message: Message, delivered: number) => void;

export function createRelayedMail<
  Message extends { readonly reply: string },
>(): RelayedMail<Message> {
  const open = new Map<
    string,
    { readonly subject: string; readonly message: Message; delivered: number }
  >();
  return {
    send(subject, message, push) {
      open.set(message.reply, { subject, message, delivered: 1 });
      push(message, 1);
    },
    subscribed(subject, push) {
      for (const sent of open.values()) {
        if (sent.subject !== subject) continue;
        sent.delivered += 1;
        push(sent.message, sent.delivered);
      }
    },
    answered(reply, answer) {
      if (answer === "done") open.delete(reply);
    },
  };
}

/**
 * What an unfollow that names an ordinary topic outlives. The `older` listener applies it for 12
 * seconds, also after its caller hung up; the `newer` one for 3.5 seconds, and not after a hang-up.
 */
export type ListenerAge = "newer" | "older";

export const UNFOLLOW_APPLIED_WITHIN_MS: Readonly<Record<ListenerAge, number>> = {
  newer: 3_500,
  older: 12_000,
};

export const HAND_BACK_APPLIED_WITHIN_MS = 12_000;

const SUBSCRIBE_PATH = "/v1/interests/subscribe";
const UNSUBSCRIBE_PATH = "/v1/interests/unsubscribe";
const INTEREST_PATH = "/v1/interests/";
const ROLE_SET_PATH = "/v1/roles/set";
const ROLE_PATH = "/v1/roles/";
const NOTIFICATION_PREFIX = "notifications.";
const MACHINE_ID = "listener-model";

const InterestCallSchema = z.object({
  session_id: z.string().nullish(),
  dir: z.string().nullish(),
  topics: z.array(z.string()).nullish(),
  client_instance_id: z.string().nullish(),
  holder_epochs: z.record(z.string(), z.number()).nullish(),
});

const RoleSetSchema = z.object({
  session_id: z.string().nullish(),
  role: z.string().nullish(),
  soft: z.boolean().nullish(),
  previous_session_id: z.string().nullish(),
  client_instance_id: z.string().nullish(),
});

type Decision = { readonly applied: boolean; readonly status: number; readonly body: unknown };

type RoleCall = {
  readonly role: string;
  readonly soft: boolean;
  readonly previous: string;
  readonly warning: string | undefined;
};

type Parsed = {
  readonly op: ListenerOp;
  readonly session: string;
  readonly topics: readonly string[];
  readonly dir: string;
  readonly instance: string;
  readonly epochs: ReadonlyMap<string, number>;
  readonly role: RoleCall | undefined;
  readonly refusal: Decision | undefined;
};

type StoredRow = {
  readonly topics: readonly string[];
  readonly dir: string;
  readonly updatedAt: number;
};

type Ending =
  | { readonly kind: "release" }
  | { readonly kind: "fail"; readonly status: number; readonly body?: unknown }
  | { readonly kind: "drop" }
  | { readonly kind: "abort"; readonly reason: unknown };

type Settler<T> = { readonly promise: Promise<T>; readonly resolve: (value: T) => void };

type PendingHold = {
  readonly match: (arrival: Arrival) => boolean;
  readonly where: HoldPoint;
  readonly reached: Settler<Arrival>;
  readonly ended: Settler<Ending>;
  caught: { readonly arrival: Mutable<Arrival>; readonly released: () => void } | undefined;
  done: boolean;
};

type Mutable<T> = { -readonly [Key in keyof T]: T[Key] };

const HOLD_ENDS: { readonly [Kind in Ending["kind"]]: HoldEnd } = {
  release: "released",
  fail: "failed",
  drop: "dropped",
  abort: "aborted",
};

function unapplied(status: number, body: unknown): Decision {
  return { applied: false, status, body };
}

function parseClaim(raw: unknown, none: Omit<Parsed, "op">): Parsed {
  const body = RoleSetSchema.safeParse(raw);
  if (!body.success) {
    return { ...none, op: "claim", refusal: unapplied(400, { error: "invalid json" }) };
  }
  const call: Parsed = {
    ...none,
    op: "claim",
    session: (body.data.session_id ?? "").trim(),
    instance: (body.data.client_instance_id ?? "").trim(),
  };
  const requested = (body.data.role ?? "").trim();
  if (call.session === "") {
    return {
      ...call,
      refusal: unapplied(400, { error: "session_id is required", expected: ["session_id"] }),
    };
  }
  if (requested === "") {
    return { ...call, refusal: unapplied(400, { error: "role is required", expected: ["role"] }) };
  }
  const role = roleClaimKeyOf(requested);
  const { name, legacy } = canonicalRole(requested);
  const current = `${roleProject(name)}.${name}`;
  return {
    ...call,
    topics: [`${ROLE_TOPIC_PREFIX}${role}`],
    role: {
      role,
      soft: body.data.soft === true,
      previous: (body.data.previous_session_id ?? "").trim(),
      warning: legacy ? `${requested} is the old form of ${current}; claim ${current}` : undefined,
    },
  };
}

function parse(method: string, path: string, text: string): Parsed {
  const none = {
    session: "",
    topics: [],
    dir: "",
    instance: "",
    epochs: new Map<string, number>(),
    role: undefined,
    refusal: undefined,
  };
  const op =
    path === SUBSCRIBE_PATH
      ? "subscribe"
      : path === UNSUBSCRIBE_PATH
        ? "unsubscribe"
        : path === ROLE_SET_PATH
          ? "claim"
          : undefined;
  if (op === undefined) {
    const prefix = path.startsWith(ROLE_PATH) ? ROLE_PATH : INTEREST_PATH;
    const named = path.startsWith(prefix) ? path.slice(prefix.length) : "";
    if (method !== "GET" || named === "" || named.includes("/"))
      return { ...none, op: "unmodelled" };
    if (prefix === INTEREST_PATH)
      return { ...none, op: "read", session: decodeURIComponent(named) };
    const role = roleClaimKeyOf(decodeURIComponent(named));
    return {
      ...none,
      op: "role",
      topics: [`${ROLE_TOPIC_PREFIX}${role}`],
      role: { role, soft: false, previous: "", warning: undefined },
    };
  }
  if (method !== "POST") {
    return { ...none, op, refusal: unapplied(405, { error: "method not allowed" }) };
  }
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    return { ...none, op, refusal: unapplied(400, { error: "invalid json" }) };
  }
  if (op === "claim") return parseClaim(raw, none);
  const body = InterestCallSchema.safeParse(raw);
  if (!body.success) return { ...none, op, refusal: unapplied(400, { error: "invalid json" }) };
  const call: Parsed = {
    ...none,
    op,
    session: (body.data.session_id ?? "").trim(),
    topics: body.data.topics ?? [],
    dir: body.data.dir ?? "",
    instance: (body.data.client_instance_id ?? "").trim(),
    epochs: new Map(
      Object.entries(body.data.holder_epochs ?? {}).map(([role, epoch]) => [
        roleClaimKeyOf(role),
        epoch,
      ])
    ),
  };
  if (call.session === "") {
    return {
      ...call,
      refusal: unapplied(400, { error: "session_id is required", expected: ["session_id"] }),
    };
  }
  return call;
}

function roleClaimKeyOf(role: string): string {
  const { project, name, legacy } = canonicalRole(role);
  const claimed = claimProject(name, legacy ? undefined : project);
  return roleClaimKey(claimed instanceof Error ? roleProject(name) : claimed, name);
}

function roleOfTopic(topic: string): string | undefined {
  const lane = topic.startsWith(ROLE_TOPIC_PREFIX)
    ? topic.slice(ROLE_TOPIC_PREFIX.length)
    : undefined;
  if (lane !== undefined && !/[*>]/.test(lane) && !canonicalRole(lane).legacy) {
    return roleClaimKeyOf(lane);
  }
  const named = legacyTwin(topic) ?? topic;
  if (!named.startsWith(ROLE_TOPIC_PREFIX)) return undefined;
  const role = named.slice(ROLE_TOPIC_PREFIX.length);
  return role === "" || /[*>]/.test(role) ? undefined : role;
}

function isOtherInbox(session: string, topic: string): boolean {
  if (!topic.startsWith(AGENT_TOPIC_PREFIX)) return false;
  const named = legacyTwin(topic) ?? topic;
  if (named === legacyAgentSubject(session)) return false;
  const owner = taskSubagentOwner(named.slice(AGENT_TOPIC_PREFIX.length));
  return owner !== session || /[*>]/.test(topic);
}

function followWarnings(session: string, topics: readonly string[]): readonly string[] {
  const own = legacyAgentSubject(session);
  const refused = topics
    .filter((topic) => isOtherInbox(session, topic))
    .map(
      (topic) =>
        `${topic} was not registered: it reaches a private stream subject (another session's inbox, a failed-delivery lane, a session's list, the record of a refused message, or a Legion controller notice lane), and of those a session registers only its own agent subject, ${own}, and the notice lane of a project whose controller role it holds`
    );
  const old = topics.flatMap((topic) => {
    const { canonical, legacy } = canonicalTopic(topic);
    if (!legacy || topic === own || isOtherInbox(session, topic)) return [];
    const advice = canonical.startsWith(ROLE_TOPIC_PREFIX)
      ? `; a role's lane delivers nothing to an interest: claim ${canonical.slice(ROLE_TOPIC_PREFIX.length)} through POST /v1/roles/set`
      : `; register ${canonical}`;
    return [`${topic} is the old form of ${canonical}${advice}`];
  });
  const short = [...new Set(topics)]
    .sort()
    .filter((topic) => !topic.startsWith(NOTIFICATION_PREFIX))
    .map(
      (topic) =>
        `${topic} was not registered: the consumer filter of ${session} carries only topics that begin with the literal notifications., since every topic a session follows has its canonical name there and a topic with a wildcard first token could widen the filter through its reduction; follow a topic that begins with notifications. instead`
    );
  return [...refused, ...short, ...old];
}

function oneInterest(topic: string): string {
  const role = roleOfTopic(topic);
  return role === undefined ? (legacyTwin(topic) ?? topic) : `${ROLE_TOPIC_PREFIX}${role}`;
}

const isUnfollow = ({ op, topics }: Pick<Arrival, "op" | "topics">): boolean =>
  op === "unsubscribe" && topics.some((topic) => roleOfTopic(topic) === undefined);

function appliedWithinMs(arrival: Arrival, age: ListenerAge): number {
  if (isUnfollow(arrival)) return UNFOLLOW_APPLIED_WITHIN_MS[age];
  return arrival.op === "unsubscribe" ? HAND_BACK_APPLIED_WITHIN_MS : Number.POSITIVE_INFINITY;
}

function interestWire(session: string, row: StoredRow) {
  return {
    session_id: session,
    machine_id: MACHINE_ID,
    dir: row.dir,
    topics: [...row.topics],
    updated_at: row.updatedAt,
  };
}

function failureBody(status: number): { readonly error: string; readonly code?: string } {
  return status === 503
    ? { error: `${BUS_UNANSWERED_PREFIX}: nats: timeout`, code: "bus_unanswered" }
    : { error: `the listener model failed this call with status ${status}` };
}

function connectionReset(): Error {
  return Object.assign(
    new TypeError(
      "The socket connection was closed unexpectedly. For more information, pass `verbose: true` in the second argument to fetch()"
    ),
    { code: "ECONNRESET" }
  );
}

/** `HARNESS_LISTENER=older` in the environment gives every model that names no age the older rule. */
export function createListenerModel({
  age = process.env["HARNESS_LISTENER"] === "older" ? "older" : "newer",
}: {
  readonly age?: ListenerAge;
} = {}): ListenerModel {
  const rows = new Map<string, StoredRow>();
  const arrivals: Mutable<Arrival>[] = [];
  const holds: PendingHold[] = [];
  const standing: {
    readonly match: (arrival: Arrival) => boolean;
    readonly where: HoldPoint;
    readonly caught: (hold: CaughtHold) => void;
  }[] = [];
  const killed = new Set<string>();
  const claims = new Map<string, RoleClaimRow>();
  const claimEpochs = new Map<string, number>();
  let claimRevision = 0;
  let applies = 0;

  const write = (session: string, topics: readonly string[], dir: string): StoredRow => {
    const row = { topics, dir, updatedAt: Date.now() };
    rows.set(session, row);
    return row;
  };

  const subscribeRow = (call: Parsed): Decision => {
    const stored = rows.get(call.session);
    const topics = [
      ...new Set([...(stored?.topics ?? []), ...call.topics, legacyAgentSubject(call.session)]),
    ]
      .sort()
      .filter(
        (topic) => topic.startsWith(NOTIFICATION_PREFIX) && !isOtherInbox(call.session, topic)
      );
    const row = write(call.session, topics, call.dir === "" ? (stored?.dir ?? "") : call.dir);
    const warnings = followWarnings(call.session, call.topics);
    return {
      applied: true,
      status: 200,
      body: {
        ...interestWire(call.session, row),
        ...(warnings.length === 0 ? {} : { warnings }),
        delivery: consumerDelivery(call.session),
        subagent_direct: true,
      },
    };
  };

  const isSuperseded = (role: string, call: Parsed): boolean =>
    (call.epochs.get(role) ?? Number.POSITIVE_INFINITY) < (claimEpochs.get(role) ?? 0);

  const freed = (role: string, claim: RoleClaimRow, call: Parsed): boolean => {
    const isOwn = claim.holder === call.session && call.instance !== "";
    if (!isOwn || claim.clientInstanceID !== call.instance) return false;
    claimRevision += 1;
    claims.delete(role);
    return true;
  };

  const releaseRoleClaims = (call: Parsed): Set<string> => {
    const kept = new Set<string>();
    for (const topic of call.topics) {
      const role = roleOfTopic(topic);
      const standing = role === undefined ? undefined : claims.get(role);
      if (role === undefined || standing === undefined || standing.holder !== call.session) {
        continue;
      }
      if (isSuperseded(role, call)) {
        kept.add(topic);
        continue;
      }
      if (freed(role, standing, call)) continue;
      kept.add(topic);
      if (call.instance === "" && !standing.handedBack) {
        claimRevision += 1;
        claims.set(role, { ...standing, handedBack: true, revision: claimRevision });
      }
    }
    return kept;
  };

  const unsubscribeRow = (call: Parsed): Decision => {
    const stored = rows.get(call.session);
    const removed = (
      topics: readonly string[],
      refusals: readonly { readonly role: string; readonly reason: string }[] = []
    ): Decision => ({
      applied: true,
      status: 200,
      body: { removed: topics, ...(refusals.length === 0 ? {} : { role_refusals: refusals }) },
    });
    if (call.topics.length === 0) {
      for (const [role, claim] of claims) freed(role, claim, call);
      if (stored !== undefined) write(call.session, [], stored.dir);
      return removed([]);
    }
    const refusals = [...call.epochs.keys()]
      .filter((role) => claims.get(role)?.holder === call.session && isSuperseded(role, call))
      .map((role) => ({ role, reason: "superseded" }));
    const kept = releaseRoleClaims(call);
    const taken = call.topics.filter((topic) => !kept.has(topic));
    if (stored === undefined || taken.length === 0) return removed([], refusals);
    const cut = new Set(taken.map(oneInterest));
    const others = stored.topics.filter(
      (topic) => cut.has(oneInterest(topic)) && !taken.includes(topic)
    );
    const left = stored.topics.filter((topic) => !cut.has(oneInterest(topic)));
    write(call.session, left, stored.dir);
    return removed([...taken, ...others], refusals);
  };

  const claimRole = (call: Parsed, { role, soft, previous, warning }: RoleCall): Decision => {
    const claimant = rows.get(call.session);
    if (claimant === undefined) return unapplied(404, { error: "session is not registered" });
    const standing = claims.get(role);
    const taken =
      standing === undefined ||
      !soft ||
      (standing.holder === call.session
        ? standing.clientInstanceID !== "" && standing.clientInstanceID === call.instance
        : standing.holder === previous || !rows.has(standing.holder));
    if (!taken) {
      return unapplied(409, {
        error: `role ${role} is held by ${standing.holder}`,
        role,
        holder: standing.holder,
      });
    }
    const topic = `${ROLE_TOPIC_PREFIX}${role}`;
    const topics = [...new Set([...claimant.topics, topic])].sort();
    const row = write(call.session, topics, claimant.dir);
    claimRevision += 1;
    if (standing?.holder !== call.session || standing.clientInstanceID !== call.instance) {
      claimEpochs.set(role, (claimEpochs.get(role) ?? 0) + 1);
    }
    claims.set(role, {
      holder: call.session,
      clientInstanceID: call.instance,
      handedBack: false,
      revision: claimRevision,
    });
    const former =
      standing === undefined || standing.holder === call.session
        ? undefined
        : rows.get(standing.holder);
    if (standing !== undefined && former !== undefined) {
      const left = former.topics.filter((each) => oneInterest(each) !== oneInterest(topic));
      write(standing.holder, left, former.dir);
    }
    return {
      applied: true,
      status: 200,
      body: {
        ...interestWire(call.session, row),
        holder_epoch: claimEpochs.get(role),
        ...(warning === undefined ? {} : { warnings: [warning] }),
      },
    };
  };

  const readRole = ({ role }: RoleCall): Decision => {
    const standing = claims.get(role);
    const holder = standing === undefined ? undefined : rows.get(standing.holder);
    if (standing === undefined || holder === undefined) {
      return unapplied(404, {
        error: `no holder for role ${role}`,
        reason: "unclaimed",
        claim_revision: 0,
      });
    }
    return unapplied(200, {
      capabilities: [],
      claim_revision: standing.revision,
      ...(standing.clientInstanceID === ""
        ? {}
        : { client_instance_id: standing.clientInstanceID }),
      dir: holder.dir,
      holder_epoch: claimEpochs.get(role),
      ...(standing.handedBack ? { handed_back: true } : {}),
      holder: standing.holder,
      holder_state: "live",
      host: MACHINE_ID,
      last_seen: holder.updatedAt,
      machine_id: MACHINE_ID,
      role,
      title: "",
    });
  };

  const apply = (call: Parsed): Decision => {
    switch (call.op) {
      case "subscribe":
        return subscribeRow(call);
      case "unsubscribe":
        return unsubscribeRow(call);
      case "read": {
        const stored = rows.get(call.session);
        return stored === undefined
          ? unapplied(404, { error: "nats: key not found" })
          : unapplied(200, interestWire(call.session, stored));
      }
      case "claim":
      case "role":
        if (call.role === undefined)
          throw new Error(`a ${call.op} call reached its apply unparsed`);
        return call.op === "claim" ? claimRole(call, call.role) : readRole(call.role);
      case "unmodelled":
        return unapplied(404, { error: "not found" });
    }
  };

  const hangUps: { readonly process: string; readonly end: () => void }[] = [];

  const endHold = (hold: PendingHold, ending: Ending): void => {
    if (hold.caught === undefined || hold.done) return;
    hold.done = true;
    const { arrival, released } = hold.caught;
    arrival.holdEnd = HOLD_ENDS[ending.kind];
    if (ending.kind === "release") released();
    if (ending.kind === "fail") {
      arrival.status = ending.status;
      arrival.body = ending.body ?? failureBody(ending.status);
    }
    hold.ended.resolve(ending);
  };

  const actionsOf = (hold: PendingHold): Omit<ListenerHold, "reached"> => {
    const act = (ending: Ending) => {
      if (hold.caught === undefined) {
        throw new Error("this hold has caught no call yet: wait for its reached promise first");
      }
      endHold(hold, ending);
    };
    return {
      release: () => act({ kind: "release" }),
      fail: (status, body) => {
        if (!Number.isInteger(status) || status < 400 || status > 599) {
          throw new RangeError(`a hold fails its call with a 4xx or 5xx status, not ${status}`);
        }
        act({ kind: "fail", status, body });
      },
      drop: () => act({ kind: "drop" }),
    };
  };

  const catchHold = (
    arrival: Mutable<Arrival>,
    where: HoldPoint,
    released: () => void
  ): PendingHold | undefined => {
    const seen = { ...arrival };
    const next = holds.find((pending) => pending.where === where && pending.match(seen));
    const rule =
      next === undefined
        ? standing.find((each) => each.where === where && each.match(seen))
        : undefined;
    if (next === undefined && rule === undefined) return undefined;
    if (next !== undefined) holds.splice(holds.indexOf(next), 1);
    const hold: PendingHold = next ?? {
      match: () => false,
      where,
      reached: Promise.withResolvers<Arrival>(),
      ended: Promise.withResolvers<Ending>(),
      caught: undefined,
      done: false,
    };
    hold.caught = { arrival, released };
    arrival.held = where;
    arrival.holdEnd = undefined;
    hold.reached.resolve({ ...arrival });
    rule?.caught({
      arrival: { ...arrival },
      open: () => !hold.done,
      waits: () => arrival.end === undefined && !killed.has(arrival.process),
      appliedWithinMs: appliedWithinMs(arrival, age),
      ...actionsOf(hold),
    });
    return hold;
  };

  const waitOn = async (
    hold: PendingHold,
    arrival: Arrival,
    signal: AbortSignal | undefined
  ): Promise<Ending> => {
    const { op, process } = arrival;
    const gaveUp = Promise.withResolvers<Ending>();
    const isBeforeApply = hold.where === "before-apply";
    const endsWithItsCaller = age === "newer" && isUnfollow(arrival) && isBeforeApply;
    const onAbort = () => {
      if (killed.has(process)) return;
      const ending: Ending = { kind: "abort", reason: signal?.reason };
      if (op === "unsubscribe" && isBeforeApply && !endsWithItsCaller) gaveUp.resolve(ending);
      else endHold(hold, ending);
    };
    if (endsWithItsCaller) {
      hangUps.push({ process, end: () => endHold(hold, { kind: "abort", reason: undefined }) });
    }
    signal?.addEventListener("abort", onAbort);
    if (signal?.aborted) onAbort();
    try {
      return await Promise.race([hold.ended.promise, gaveUp.promise]);
    } finally {
      signal?.removeEventListener("abort", onAbort);
    }
  };

  const settle = (
    process: string,
    arrival: Mutable<Arrival>,
    end: Exclude<Ending, { readonly kind: "release" }> | { readonly kind: "answer" }
  ): Promise<Response> => {
    if (killed.has(process)) {
      arrival.end = "killed";
      return Promise.withResolvers<never>().promise;
    }
    if (end.kind === "drop") {
      arrival.end = "reset";
      return Promise.reject(connectionReset());
    }
    if (end.kind === "abort") {
      arrival.end = "aborted";
      return Promise.reject(end.reason);
    }
    arrival.end = "answered";
    return Promise.resolve(
      Response.json(arrival.body, {
        ...(arrival.status === undefined ? {} : { status: arrival.status }),
        ...(arrival.status === 503 ? { headers: { "Retry-After": "1" } } : {}),
      })
    );
  };

  const call = async (process: string, ...request: Parameters<typeof fetch>): Promise<Response> => {
    const [input, init] = request;
    const sent =
      input instanceof Request ? new Request(input, init) : new Request(input.toString(), init);
    const signal = init?.signal ?? (input instanceof Request ? input.signal : undefined);
    const url = new URL(sent.url);
    const parsed = parse(sent.method, url.pathname, await sent.text());
    const arrival: Mutable<Arrival> = {
      index: arrivals.length,
      process,
      route: `${sent.method} ${url.pathname}`,
      op: parsed.op,
      session: parsed.session === "" ? undefined : parsed.session,
      topics: [...parsed.topics],
      appliedAt: undefined,
      status: undefined,
      body: undefined,
      held: undefined,
      holdEnd: undefined,
      end: undefined,
    };
    arrivals.push(arrival);
    if (killed.has(process)) return settle(process, arrival, { kind: "answer" });
    if (signal?.aborted) return settle(process, arrival, { kind: "abort", reason: signal.reason });
    const decide = () => {
      const decision = parsed.refusal ?? apply(parsed);
      if (decision.applied) {
        applies += 1;
        arrival.appliedAt = applies;
      }
      arrival.status = decision.status;
      arrival.body = decision.body;
    };
    const before = catchHold(arrival, "before-apply", decide);
    if (before === undefined) {
      decide();
    } else {
      const ending = await waitOn(before, arrival, signal);
      if (ending.kind !== "release") return settle(process, arrival, ending);
    }
    const after = catchHold(arrival, "after-apply", () => undefined);
    const ending = after === undefined ? undefined : await waitOn(after, arrival, signal);
    return settle(
      process,
      arrival,
      ending === undefined || ending.kind === "release" ? { kind: "answer" } : ending
    );
  };

  return {
    fetchFor: (process) =>
      Object.assign((...request: Parameters<typeof fetch>) => call(process, ...request), {
        preconnect: fetch.preconnect,
      }),
    row: (sessionID) => {
      const stored = rows.get(sessionID);
      return stored === undefined ? undefined : { topics: [...stored.topics] };
    },
    log: () => arrivals.map((arrival) => ({ ...arrival })),
    holdNext: (match, where) => {
      const hold: PendingHold = {
        match,
        where,
        reached: Promise.withResolvers<Arrival>(),
        ended: Promise.withResolvers<Ending>(),
        caught: undefined,
        done: false,
      };
      holds.push(hold);
      return { reached: hold.reached.promise, ...actionsOf(hold) };
    },
    holdEvery: (match, where, caught) => {
      standing.push({ match, where, caught });
    },
    seedRow: (sessionID, topics) => {
      write(sessionID, [...topics], rows.get(sessionID)?.dir ?? "");
    },
    kill: (process) => {
      killed.add(process);
      for (const hangUp of hangUps) if (hangUp.process === process) hangUp.end();
    },
    roleClaim: (role) => {
      const standing = claims.get(roleClaimKeyOf(role));
      return standing === undefined ? undefined : { ...standing };
    },
  };
}
