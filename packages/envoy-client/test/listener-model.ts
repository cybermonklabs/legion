import {
  BUS_UNANSWERED_PREFIX,
  canonicalRole,
  claimProject,
  legacyAgentSubject,
  legacyTwin,
  ROLE_TOPIC_PREFIX,
  roleClaimKey,
  roleProject,
} from "@legion/contracts";
import { z } from "zod";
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
  readonly order: number;
  readonly topics: readonly string[];
  readonly shortKeys: readonly string[];
  readonly applied: boolean;
  readonly status: number | undefined;
  readonly body: unknown;
  readonly held: HoldPoint | undefined;
  readonly holdEnd: HoldEnd | undefined;
  readonly end: CallEnd | undefined;
}

export interface ListenerRow {
  readonly order: number;
  readonly topics: readonly string[];
  readonly shortKeys: readonly string[];
  readonly writes: number;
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
  readonly fail: (status: number) => void;
  readonly drop: () => void;
}

export interface CaughtHold {
  readonly arrival: Arrival;
  readonly open: () => boolean;
  readonly release: () => void;
  readonly fail: (status: number) => void;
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
  ) => () => void;
  readonly seedRow: (
    sessionID: string,
    row: { readonly order: number; readonly topics: readonly string[] }
  ) => void;
  readonly kill: (process: string) => void;
  readonly roleClaim: (role: string) => RoleClaimRow | undefined;
}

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
  interest_order: z.number().nonnegative().refine(Number.isInteger).nullish(),
  client_instance_id: z.string().nullish(),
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
  readonly order: number;
  readonly topics: readonly string[];
  readonly dir: string;
  readonly instance: string;
  readonly role: RoleCall | undefined;
  readonly refusal: Decision | undefined;
};

type StoredRow = {
  readonly order: number;
  readonly topics: readonly string[];
  readonly dir: string;
  readonly updatedAt: number;
  readonly writes: number;
};

type RowWrite = Pick<StoredRow, "order" | "topics" | "dir">;

type Ending =
  | { readonly kind: "release" }
  | { readonly kind: "fail"; readonly status: number }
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
    order: 0,
    topics: [],
    dir: "",
    instance: "",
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
    order: body.data.interest_order ?? 0,
    topics: body.data.topics ?? [],
    dir: body.data.dir ?? "",
    instance: (body.data.client_instance_id ?? "").trim(),
  };
  if (call.session === "") {
    return {
      ...call,
      refusal: unapplied(400, { error: "session_id is required", expected: ["session_id"] }),
    };
  }
  if (call.order > Number.MAX_SAFE_INTEGER) {
    return {
      ...call,
      refusal: unapplied(400, {
        error: `interest_order may be at most ${Number.MAX_SAFE_INTEGER}`,
        expected: ["interest_order"],
      }),
    };
  }
  return call;
}

function superseded(session: string, stored: number, requested: number): Decision | undefined {
  if (requested === 0 || requested >= stored) return undefined;
  return unapplied(409, {
    error: `envoy: ${session}'s interest record stores interest order ${stored}, above this call's ${requested}: a newer subscribe or unsubscribe of the session is already applied`,
    reason: "interest_order_superseded",
    stored_order: stored,
  });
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

function oneInterest(topic: string): string {
  const role = roleOfTopic(topic);
  return role === undefined ? (legacyTwin(topic) ?? topic) : `${ROLE_TOPIC_PREFIX}${role}`;
}

function sameRow(stored: StoredRow, next: RowWrite): boolean {
  return (
    stored.order === next.order &&
    stored.dir === next.dir &&
    stored.topics.length === next.topics.length &&
    stored.topics.every((topic, index) => topic === next.topics[index])
  );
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

function failureBody(status: number): { readonly error: string } {
  return {
    error:
      status === 503
        ? `${BUS_UNANSWERED_PREFIX}: nats: timeout`
        : `the listener model failed this call with status ${status}`,
  };
}

function connectionReset(): Error {
  return Object.assign(
    new TypeError(
      "The socket connection was closed unexpectedly. For more information, pass `verbose: true` in the second argument to fetch()"
    ),
    { code: "ECONNRESET" }
  );
}

export function createListenerModel(): ListenerModel {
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
  let claimRevision = 0;

  const write = (session: string, next: RowWrite): StoredRow => {
    const row = {
      ...next,
      updatedAt: Date.now(),
      writes: (rows.get(session)?.writes ?? 0) + 1,
    };
    rows.set(session, row);
    return row;
  };

  const subscribeRow = (call: Parsed): Decision => {
    const stored = rows.get(call.session);
    const refusal = superseded(call.session, stored?.order ?? 0, call.order);
    if (refusal !== undefined) return refusal;
    const next = {
      order: Math.max(stored?.order ?? 0, call.order),
      topics: [
        ...new Set([...(stored?.topics ?? []), ...call.topics, legacyAgentSubject(call.session)]),
      ]
        .sort()
        .filter((topic) => topic.startsWith(NOTIFICATION_PREFIX)),
      dir: call.dir === "" ? (stored?.dir ?? "") : call.dir,
    };
    const row = stored !== undefined && sameRow(stored, next) ? stored : write(call.session, next);
    return {
      applied: true,
      status: 200,
      body: {
        ...interestWire(call.session, row),
        delivery: consumerDelivery(call.session),
        subagent_direct: true,
      },
    };
  };

  const releaseRoleClaims = (call: Parsed): Set<string> => {
    const kept = new Set<string>();
    for (const topic of call.topics) {
      const role = roleOfTopic(topic);
      const standing = role === undefined ? undefined : claims.get(role);
      if (role === undefined || standing === undefined || standing.holder !== call.session) {
        continue;
      }
      if (standing.clientInstanceID !== "" && standing.clientInstanceID === call.instance) {
        claimRevision += 1;
        claims.delete(role);
        continue;
      }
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
    const refusal = superseded(call.session, stored?.order ?? 0, call.order);
    if (refusal !== undefined) return refusal;
    const removed = (topics: readonly string[]): Decision => ({
      applied: true,
      status: 200,
      body: { removed: topics },
    });
    if (call.topics.length === 0) {
      if (stored !== undefined) {
        write(call.session, {
          order: Math.max(stored.order, call.order),
          topics: [],
          dir: stored.dir,
        });
      }
      return removed([]);
    }
    const kept = releaseRoleClaims(call);
    const taken = call.topics.filter((topic) => !kept.has(topic));
    if (stored === undefined || taken.length === 0) return removed([]);
    const cut = new Set(taken.map(oneInterest));
    const others = stored.topics.filter(
      (topic) => cut.has(oneInterest(topic)) && !taken.includes(topic)
    );
    write(call.session, {
      order: Math.max(stored.order, call.order),
      topics: stored.topics.filter((topic) => !cut.has(oneInterest(topic))),
      dir: stored.dir,
    });
    return removed([...taken, ...others]);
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
    const merged = { ...claimant, topics: [...new Set([...claimant.topics, topic])].sort() };
    const row = sameRow(claimant, merged) ? claimant : write(call.session, merged);
    claimRevision += 1;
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
      write(standing.holder, {
        ...former,
        topics: former.topics.filter((each) => oneInterest(each) !== oneInterest(topic)),
      });
    }
    return {
      applied: true,
      status: 200,
      body: {
        ...interestWire(call.session, row),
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

  const endHold = (hold: PendingHold, ending: Ending): void => {
    if (hold.caught === undefined || hold.done) return;
    hold.done = true;
    const { arrival, released } = hold.caught;
    arrival.holdEnd = HOLD_ENDS[ending.kind];
    if (ending.kind === "release") released();
    if (ending.kind === "fail") {
      arrival.status = ending.status;
      arrival.body = failureBody(ending.status);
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
      fail: (status) => {
        if (!Number.isInteger(status) || status < 400 || status > 599) {
          throw new RangeError(`a hold fails its call with a 4xx or 5xx status, not ${status}`);
        }
        act({ kind: "fail", status });
      },
      drop: () => act({ kind: "drop" }),
    };
  };

  const catchHold = (
    arrival: Mutable<Arrival>,
    where: HoldPoint,
    released: () => void
  ): PendingHold | undefined => {
    const seen = structuredClone(arrival);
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
    hold.reached.resolve(structuredClone(arrival));
    rule?.caught({
      arrival: structuredClone(arrival),
      open: () => !hold.done,
      ...actionsOf(hold),
    });
    return hold;
  };

  const waitOn = async (
    hold: PendingHold,
    process: string,
    signal: AbortSignal | undefined
  ): Promise<Ending> => {
    const onAbort = () => {
      if (!killed.has(process)) endHold(hold, { kind: "abort", reason: signal?.reason });
    };
    signal?.addEventListener("abort", onAbort);
    if (signal?.aborted) onAbort();
    try {
      return await hold.ended.promise;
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
      order: parsed.order,
      topics: [...parsed.topics],
      shortKeys: parsed.topics.filter((topic) => !topic.startsWith(NOTIFICATION_PREFIX)),
      applied: false,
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
      arrival.applied = decision.applied;
      arrival.status = decision.status;
      arrival.body = decision.body;
    };
    const before = catchHold(arrival, "before-apply", decide);
    if (before === undefined) {
      decide();
    } else {
      const ending = await waitOn(before, process, signal);
      if (ending.kind !== "release") return settle(process, arrival, ending);
    }
    const after = catchHold(arrival, "after-apply", () => undefined);
    const ending = after === undefined ? undefined : await waitOn(after, process, signal);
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
      return stored === undefined
        ? undefined
        : {
            order: stored.order,
            topics: [...stored.topics],
            shortKeys: stored.topics.filter((topic) => !topic.startsWith(NOTIFICATION_PREFIX)),
            writes: stored.writes,
          };
    },
    log: () => arrivals.map((arrival) => structuredClone(arrival)),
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
      const rule = { match, where, caught };
      standing.push(rule);
      return () => {
        if (standing.includes(rule)) standing.splice(standing.indexOf(rule), 1);
      };
    },
    seedRow: (sessionID, { order, topics }) => {
      if (!Number.isSafeInteger(order) || order < 0) {
        throw new RangeError(
          `a row stores an interest order from 0 to ${Number.MAX_SAFE_INTEGER}, not ${order}`
        );
      }
      write(sessionID, { order, topics: [...topics], dir: rows.get(sessionID)?.dir ?? "" });
    },
    kill: (process) => {
      killed.add(process);
    },
    roleClaim: (role) => {
      const standing = claims.get(roleClaimKeyOf(role));
      return standing === undefined ? undefined : { ...standing };
    },
  };
}
