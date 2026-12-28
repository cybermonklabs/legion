import { workTimeClassification } from "../../shared/timeline";
import { outsideIntervals } from "./work-sums";

/** R6's groups. They add up to the session's span in the window. */
export const levelOneGroups = [
  "work",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
] as const;
export type Group = (typeof levelOneGroups)[number];

/** The members that the rule list gives to `waiting`, `interrupted` and `outside_classifier` seconds. */
export const waitMembers = [
  "refused_model_call",
  "failed_model_request",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
] as const;

/** R2's activities. Each second of the span goes to exactly one of them. */
export const levelTwoMembers = [
  "model_work",
  "tool_work",
  "stalled",
  "residual_gap",
  "unknown",
  ...waitMembers,
] as const;
export type Member = (typeof levelTwoMembers)[number];

export type Span = { from: number; to: number };
/** An input the caller could not read, with the reason. */
export type Missing = { readonly missing: string };
export type Read<T> = T | Missing;

export type WaitTarget = { kind: string; target: string; callId: string };
/** One counted R6 interval with clock `whole`, uncut. */
export type StateInterval = Span & {
  state: string;
  waitKind: string;
  targets: readonly WaitTarget[];
};
/** A transcript row. `text` holds the start of an error row or a user turn. */
export type SessionMessage = { at: number; role: string; kind: string; text?: string };
/** A successful `envoy_subscribe` or `envoy_unsubscribe` call; `topics` null removes every topic. */
export type EnvoyCall = {
  at: number;
  op: "subscribe" | "unsubscribe";
  topics: readonly string[] | null;
};
/**
 * An `eval` cell, or a `write` whose kept text gives no path, that the pipeline cut at 4,000
 * characters and whose kept text names no Envoy call: it may hold one past the cut. That call may
 * have changed the subscriptions from the cut call on, until a read Envoy call later than the cut
 * call sets the state of every topic (an unsubscribe of all topics), or to the session's end; a
 * read subscribe or unsubscribe of named topics does not end it. Over that span, the `idle` and
 * `cause_unknown` seconds that pass the subscription rule may include waits on agents, and the
 * `agent_wait` seconds that only subscriptions read at or before the cut call give may include
 * idle time, since the call may have ended them.
 */
export type CutCall = { at: number; tool: "eval" | "write" };
/** A `declare_wait` that Legion accepted. */
export type DeclaredWait = { at: number; wakeAt: number; text: string };
export type PullRequestFacts = {
  queue: readonly Span[];
  ci: readonly Span[];
  closed: readonly number[];
};
/** A background job and the call that started it. */
export type BackgroundJob = { job: string; callId: string; at: number };
export type LegionRecords = {
  issue: string;
  role: string;
  lifecycle: readonly { at: number; kind: "launch" | "end" }[];
  claims: readonly { at: number; role: string; claim: string }[];
  phases: readonly { at: number; phase: string }[];
  admissionWaiting: readonly Span[];
};
export type LostInterval = Span & { causes: readonly string[] };
/**
 * One row of the pipeline's call records (`events.tool_call_days_scoped`): one call in one UTC
 * day, so a call that crosses midnight is two rows with one `callId`.
 */
export type ToolCall = { callId: string; class: string; from: number; to: number };
/**
 * One call class with a call open in the window: `workMs` is its share of R6 `tool_work`, null
 * when that share is unknown. Its open time and starts come from the Experiment page's read.
 */
export type ToolTime = { class: string; workMs: number | null };

/**
 * R6's classifier before Capture's F2, F4 and F5 change: for its sets the module derives F2 and F4.
 * Named here, not taken from the shared timeline, whose version may move on (N5).
 */
export const r6Prior = "r6-2026-12-22.2";
/**
 * The R6 version that gives F2, F4 and F5 itself, by the contract of INFRA-979's capture lead on
 * 28 December: a failed request's seconds are state `model` with the fact `model_request_failed`,
 * the gap after it keeps its state with the fact `after_failed_request`, which is not failed time,
 * a gap across an inbound message is `model` (fact `model_across_inbound`), and a build in a
 * literal wrapper is a `build` wait.
 */
export const r6Next = "r6-2026-12-28.1";
/** A fact of an `r6Next` set. `matched` is false when no `whole` interval of the set has its span. */
export type SetFact = Span & { kind: string; class: string; matched: boolean };
/** The part each fact kind decides, which reads unknown when a fact of that kind has no interval. */
const factMember: Readonly<Record<string, Member>> = {
  model_request_failed: "failed_model_request",
  model_across_inbound: "model_work",
};

/** One session's newest `ok` R6 set: its classifier, the span its counted intervals cover, those
 * intervals that touch the window, and its facts. */
export type StateSet = {
  classifier: string;
  classified: Span | undefined;
  intervals: readonly StateInterval[];
  /** The facts of an `r6Next` set that touch the window; null for a set of an earlier version. */
  facts: Read<readonly SetFact[]> | null;
};

/**
 * One session's records. `span` is the transcript's span and `set` its R6 set: when either is not
 * read, or the session has no `ok` set, every part is unknown with the reason, never 0 or a
 * shrunken span (R8, N10). `messages` holds every assistant error row and every user turn the
 * daemon sends on a relaunch, with their text; for a subagent, also its own answers and its
 * parent's messages. `legion` is null for a session that is not a Legion worker.
 */
export type SessionInput = {
  kind: "worker" | "subagent" | "other";
  repository: string;
  span: Read<Span>;
  set: Read<StateSet>;
  messages: Read<readonly SessionMessage[]>;
  lastMessage: Read<SessionMessage | null>;
  callClasses: Read<ReadonlyMap<string, string>>;
  jobs: Read<readonly BackgroundJob[]>;
  envoyCalls: Read<readonly EnvoyCall[]>;
  /** From the read that gives `envoyCalls`; when that read fails, `envoyCalls` is unread. */
  cutCalls: readonly CutCall[];
  declaredWaits: Read<readonly DeclaredWait[]>;
  pullRequests: Read<ReadonlyMap<number, PullRequestFacts>>;
  legion: Read<LegionRecords> | null;
  lostIntervals: Read<readonly LostInterval[]>;
  /** The spans in which a Dispatch ask that this session opened was open; an open ask ends at +Infinity. */
  asks: Read<readonly Span[]>;
  /** The pipeline's call rows that touch the window, uncut. */
  toolCalls: Read<readonly ToolCall[]>;
};

export type Slice = { member: Member; group: Group; startMs: number; endMs: number; rule: string };

/**
 * `sums` and `groups` hold the milliseconds laid down per member and per group, so both identities
 * hold on them. A member in `unknownMembers` lacks an input; `values` gives it null, never 0. A
 * member in `mayInclude` is known but took seconds that an unread rule would have examined (the
 * architect's decision on N7, R8); each member is listed once, and never in both lists.
 */
export type TimeSplit = {
  slices: Slice[];
  sums: Record<Member, number>;
  values: Record<Member, number | null>;
  groups: Record<Group, number>;
  /** Null, or why every group is unknown: the span or the set was not read, there is no `ok` set,
   * or its classifier is not one the module knows. */
  groupsUnknown: string | null;
  /** The transcript span's milliseconds in the window; null when the span was not read, and then
   * `groupsUnknown` gives the reason. */
  openMs: number | null;
  unknownMembers: { member: Member; reason: string }[];
  mayInclude: readonly { member: Member; reason: string }[];
  /** The known `idle` and `cause_unknown` milliseconds that a cut call's note covers. */
  cutCallMs: number;
  /** The known `agent_wait` milliseconds from a read subscription that a cut call's note covers. */
  cutAgentWaitMs: number;
  /** Each call class with time in the window, sorted by class (plan decision 11). */
  tools: readonly ToolTime[];
  /** Null, or the reason the calls were not read: then `tools` is empty. */
  toolsUnknown: string | null;
  /** Null, or the reason each `workMs` is null. */
  toolsWorkUnknown: string | null;
};

/** An assistant error row that is not a failed request (README "Failed requests"). */
type Excepted = "process_exit" | "abort" | "no_stop_reason" | "refusal" | "no_request";
/** A failed request's class, by the capture's names (README "Failed requests"). */
type FailedClass =
  | "loop_detected"
  | "quota"
  | "rate_limit"
  | "overloaded"
  | "stalled_stream"
  | "connection"
  | "bad_request"
  | "other"
  | "unknown";
export type ErrorKind = Excepted | FailedClass;

const excepted: ReadonlySet<ErrorKind> = new Set<Excepted>([
  "process_exit",
  "abort",
  "no_stop_reason",
  "refusal",
  "no_request",
]);
const processExitText = /Previous OMP process exited before completing the turn/;
// The patterns below are the capture's (inputs.py:88-120 at 5b5bf0e3). ClickHouse's `match` lets
// `.` cross a newline, so each has the `s` flag; `^` and `$` hold only at the text's ends there and
// here.
/** omp's prefix before the provider's text when it stops retrying. */
const retryPrefix = /^Retry budget exhausted after [0-9]+ retries: /s;
/** A provider's refusal: the texts that `events.session_lost_intervals` reads as one. */
const refusalText =
  /refusal|cyber_policy|invalid_prompt|content was flagged|flagged as potentially violating/is;
/** Providers' safety blocks, whole or by their code, which that view does not read as refusals. */
const safetyBlock =
  /^(?:misalignment_policy_violation:|Provider finish_reason: content_filter$|invalid_request_error: Request blocked\.$)/s;
/** omp's notices that it sent no request: a cooling route, an API key command that gave no key. */
const noRequestText = /no request goes to|^The apiKey command .* produced no key/is;
/** Claude Code's own notice, with stop reason `stop_sequence`: no provider failed a request. */
const creditNotice = /^Claude stopped here because .* now requires usage credits/s;
/** A failed request's class: the first that fits. */
const errorClasses: readonly [FailedClass, RegExp][] = [
  ["loop_detected", /^Thinking loop detected/s],
  [
    "quota",
    /insufficient_quota|quota exceeded|requires usage credits|your credit balance is too low to access the Anthropic API/is,
  ],
  ["rate_limit", /rate.?limit|too many requests|\b429\b|\bTPM\b/is],
  ["overloaded", /overloaded|at capacity|flex processing is temporarily unavailable|\b503\b/is],
  ["stalled_stream", /stream (?:stalled|timed out)/is],
  [
    "connection",
    /ECONN(?:RESET|REFUSED|ABORTED)|APIConnectionError|socket (?:connection )?(?:was |is )?closed|socket hang up|connection (?:error|closed|reset|refused)|closed the connection|stream disconnected|TLS certificate verification failed/is,
  ],
  ["bad_request", /^400\b|BadRequestError|invalid_request_error/s],
];

/** The daemon's first turn to a relaunched worker. */
export const relaunchPattern = /^Your previous process ended because/;

/** The capture's exceptions: a row that is no failed request, by its stop reason and its text. */
function exception(stop: string, detail: string): Excepted | undefined {
  if (stop === "") return "no_stop_reason";
  if (stop === "aborted") return "abort";
  if (stop.startsWith("refusal") || refusalText.test(detail) || safetyBlock.test(detail))
    return "refusal";
  if (noRequestText.test(detail) || (stop === "stop_sequence" && creditNotice.test(detail)))
    return "no_request";
  return undefined;
}

/**
 * The capture's rule for an assistant error row, applied to every R6 version. It matches the
 * classifier `r6-2026-12-28.1`: agent-infra pull request 23497 at 5b5bf0e3,
 * `transcript_store/intervals/README.md` "Failed requests" (with its exception for this port) and
 * `inputs.py` `failure_note_sql`, on the row's whole text. The first line gives the stop reason;
 * the rest, with its edge spaces taken off as ClickHouse's `trimBoth` does (spaces only) and
 * without omp's retry prefix, is the provider's text. omp's exit text decides only where the
 * capture's rule gives no failed request (the capture lead's decision 2 and answer of 28
 * December): such a row, with stop reason `aborted` or one that starts with `refusal`, or with no
 * stop reason, is named a process exit; with a stop reason the rule does not except, it is a
 * failed request of its class.
 */
export function errorKind(text: string): ErrorKind {
  const stop = /^stopReason: ([^\n]*)/.exec(text)?.[1] ?? "";
  const detail = text
    .replace(/^[^\n]*\n?/, "")
    .replace(/^ +| +$/g, "")
    .replace(retryPrefix, "");
  const exempt = exception(stop, detail);
  if (exempt !== undefined) return processExitText.test(text) ? "process_exit" : exempt;
  if (detail === "") return "unknown";
  for (const [kind, pattern] of errorClasses) if (pattern.test(detail)) return kind;
  return "other";
}

const phaseOfRole: Readonly<Record<string, string>> = {
  planner: "planning",
  implementer: "implementing",
  tester: "testing",
  reviewer: "reviewing",
  merger: "merging",
};
const parentRoles: ReadonlySet<string> = new Set(["user", "user:agent", "custom:irc:incoming"]);
const ruleStates: ReadonlySet<string> = new Set([
  "message_wait",
  "parked",
  "poll_loop",
  "interrupted",
]);
const passThrough: Readonly<Record<string, Member>> = {
  model: "model_work",
  tool_work: "tool_work",
  stalled: "stalled",
};
const kindMember: Readonly<Record<string, Member>> = {
  build: "build_wait",
  sleep: "command_wait",
  lock: "command_wait",
  ci: "ci_wait",
  merge_queue: "merge_queue_wait",
  person: "person_wait",
  subagent: "agent_wait",
  reply: "agent_wait",
};
// Among causes that hold at once, the earlier one names the piece.
const precedence: readonly Member[] = [
  "merge_queue_wait",
  "ci_wait",
  "build_wait",
  "command_wait",
  "agent_wait",
  "cause_unknown",
];

type Cause = { member: Member; rule: string };
/**
 * An input that a rule needed and could not read, on a piece that passed that rule: the member
 * that takes the piece may include what the rule gives (N7). `rank` is the rule's place;
 * `members`, when given, are the only members the note goes to.
 */
type Note = { rank: number; text: string; members?: ReadonlySet<Member> };
/**
 * The architect's option 3: an Envoy call that a cut call may hold could make the seconds after
 * it a wait on agents. The note goes to the idle and cause_unknown seconds that pass rule 7.
 */
const cutMembers: ReadonlySet<Member> = new Set(["idle", "cause_unknown"]);
const cutNote: Readonly<Record<CutCall["tool"], Note>> = {
  eval: {
    rank: 7,
    text: "waits on agents (an eval cell cut at 4,000 characters may hold an Envoy call)",
    members: cutMembers,
  },
  write: {
    rank: 7,
    text: "waits on agents (a write cut at 4,000 characters before its path may hold an Envoy call)",
    members: cutMembers,
  },
};
const agentWait: ReadonlySet<Member> = new Set(["agent_wait"]);
const cutEndNote: Readonly<Record<CutCall["tool"], Note>> = {
  eval: {
    rank: 7,
    text: "idle time (an eval cell cut at 4,000 characters may have ended an Envoy subscription)",
    members: agentWait,
  },
  write: {
    rank: 7,
    text: "idle time (a write cut at 4,000 characters before its path may have ended an Envoy subscription)",
    members: agentWait,
  },
};
type Named = Cause & { notes: readonly Note[] };
/** Where a second the time rules name lies: in a wait interval, or outside R6's classified span. */
type Place = { interval: StateInterval } | { afterLast: boolean };
/** A slice while the split is built, with the notes of the rules its seconds passed. */
type Draft = Slice & { notes: readonly Note[] };
type UnreadRule =
  | "lost"
  | "edge"
  | "callClasses"
  | "jobs"
  | "pullRequests"
  | "envoy"
  | "declared"
  | "legion"
  | "subagent"
  | "lastMessage"
  | "asks";

function missing<T>(value: Read<T>): value is Missing {
  return typeof value === "object" && value !== null && "missing" in value;
}

function within(spans: readonly Span[], x: number) {
  return spans.some((s) => s.from <= x && x < s.to);
}

/** The value of the newest change at or before `x`. */
function stateAt<T extends { at: number }>(changes: readonly T[], x: number): T | undefined {
  let found: T | undefined;
  for (const change of changes)
    if (change.at <= x && (found === undefined || change.at >= found.at)) found = change;
  return found;
}

function strongest(causes: Cause[]): Cause | null {
  let best: Cause | null = null;
  for (const cause of causes)
    if (best === null || precedence.indexOf(cause.member) < precedence.indexOf(best.member))
      best = cause;
  return best;
}

class Session {
  readonly unknown = new Map<Member, string>();
  /** True for an `r6Next` set: R6 gives F2, F4 and F5, so the module derives none of them. */
  readonly next: boolean;
  /**
   * The facts of an `r6Next` set whose span no interval has, with the reason: those seconds are
   * unknown, and so is each member that would hold them (decision 3).
   */
  readonly orphans: { fact: SetFact; reason: string }[] = [];
  private readonly factsBySpan = new Map<string, SetFact[]>();
  readonly cuts: number[];
  private readonly byTime = new Map<number, SessionMessage[]>();
  private readonly topicPattern: RegExp;
  private readonly prTextPattern: RegExp;
  /** The note of each rule whose input was not read. */
  private readonly unread: Readonly<Partial<Record<UnreadRule, Note>>>;
  /** B10: the note of each pull request that a wait names and of which no fact was read. */
  private readonly noFacts = new Map<number, Note>();
  /** The note of each call that a command wait names and of which the class read holds no class. */
  private readonly noClass = new Map<string, Note>();
  private readonly cutSpans: readonly (Span & { note: Note; endNote: Note })[];

  constructor(
    readonly input: SessionInput,
    set: StateSet
  ) {
    const [owner = "", name = ""] = input.repository.split("/");
    const quote = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    this.topicPattern = new RegExp(
      `^github\\.${quote(owner)}\\.${quote(name)}\\.pr\\.(\\d+)(?:\\.|$)`
    );
    this.prTextPattern = new RegExp(
      `${quote(input.repository)}#(\\d+)|\\b(?:PR|pull request)\\s*#?(\\d+)`,
      "gi"
    );
    const lacks = (value: Read<unknown> | null, members: Member[]) => {
      if (value !== null && missing(value))
        for (const m of members) if (!this.unknown.has(m)) this.unknown.set(m, value.missing);
    };
    this.next = set.classifier === r6Next;
    const { facts } = set;
    if (this.next) {
      // Without its facts, a next set's failed attempts are inside `model`.
      lacks(facts ?? { missing: "no facts were given" }, ["failed_model_request", "model_work"]);
      if (facts !== null && !missing(facts)) {
        // The reader matches a fact against every `whole` interval of its set and drops a fact on
        // an uncounted interval with that interval (decision 3), so a matched fact comes with its
        // counted interval. A failed request matches only a `model` interval (N14), so rule 1
        // keeps every second it takes (B2).
        const states = new Map<string, string[]>();
        for (const i of set.intervals) {
          const key = `${i.from} ${i.to}`;
          states.set(key, [...(states.get(key) ?? []), i.state]);
        }
        for (const f of facts) {
          const key = `${f.from} ${f.to}`;
          const on = f.matched ? (states.get(key) ?? []) : [];
          if (f.kind === "model_request_failed" ? on.includes("model") : on.length > 0) {
            this.factsBySpan.set(key, [...(this.factsBySpan.get(key) ?? []), f]);
            continue;
          }
          const reason = !f.matched
            ? `a ${r6Next} fact ${f.kind} has a span that no whole interval of its set has`
            : on.length === 0
              ? `a ${r6Next} fact ${f.kind} is matched, but the read gave no counted interval with its span`
              : `a ${r6Next} fact ${f.kind} is on a ${on.join(" and ")} interval, not on a model interval`;
          this.orphans.push({ fact: f, reason });
          // The part the fact decides; the members its span takes are nulled where it is cut.
          const member = Object.hasOwn(factMember, f.kind) ? factMember[f.kind] : undefined;
          if (member !== undefined && !this.unknown.has(member)) this.unknown.set(member, reason);
        }
      }
    }
    lacks(input.lostIntervals, ["refused_model_call"]);
    lacks(input.asks, ["person_wait"]);
    // Without the error rows, a prior set's failed attempts that R6 labels model hide in model work.
    // In a next set they decide only a process exit's idle time: an interrupted interval is R3's
    // interrupted_other whatever ends it.
    lacks(
      input.messages,
      this.next ? ["idle"] : ["failed_model_request", "model_work", "idle", "interrupted_other"]
    );
    if (!this.next) {
      lacks(input.callClasses, ["build_wait", "command_wait"]);
      lacks(input.jobs, ["build_wait", "command_wait"]);
    }
    lacks(input.envoyCalls, ["merge_queue_wait", "ci_wait", "agent_wait"]);
    lacks(input.declaredWaits, ["merge_queue_wait", "ci_wait", "agent_wait"]);
    lacks(input.pullRequests, ["merge_queue_wait", "ci_wait", "agent_wait"]);
    const legionRead =
      input.kind === "worker"
        ? (input.legion ?? { missing: "no Legion records were given for this worker" })
        : null;
    lacks(legionRead, ["idle", "agent_wait"]);
    if (input.kind === "subagent") lacks(input.lastMessage, ["idle"]);
    const note = (value: Read<unknown> | null, rank: number, what: string, read: string) =>
      value !== null && missing(value)
        ? { rank, text: `${what} (${read}: ${value.missing})` }
        : undefined;
    const subagent = input.kind === "subagent";
    // Ranked by the rule's place in the method's list: 1 refusal, 2-4 the edges, 6 the target, 7
    // subscriptions, 8 declared waits, 9-11 Legion, 12 a subagent's answer, 13 the ask.
    this.unread = {
      lost: note(input.lostIntervals, 1, "refused model calls", "lost intervals"),
      edge: note(
        input.messages,
        2,
        this.next ? "process exits" : "failed requests or process exits",
        "messages"
      ),
      callClasses: note(
        this.next ? null : input.callClasses,
        6,
        "build or command waits",
        "call classes"
      ),
      jobs: note(this.next ? null : input.jobs, 6, "build or command waits", "jobs"),
      pullRequests: note(input.pullRequests, 6, "waits on a pull request", "pull request facts"),
      envoy: note(input.envoyCalls, 7, "waits on a subscription", "Envoy calls"),
      declared: note(input.declaredWaits, 8, "declared waits", "declare_wait calls"),
      legion: note(legionRead, 9, "Legion's idle time or waits on agents", "Legion records"),
      subagent: note(subagent ? input.messages : null, 12, "a subagent's idle time", "messages"),
      lastMessage: note(
        subagent ? input.lastMessage : null,
        12,
        "a subagent's idle time",
        "last message"
      ),
      asks: note(input.asks, 13, "waits on a person", "asks"),
    };
    const resets = missing(input.envoyCalls)
      ? []
      : input.envoyCalls
          .filter((c) => c.op === "unsubscribe" && c.topics === null)
          .map((c) => c.at);
    this.cutSpans = input.cutCalls.map((c) => ({
      from: c.at,
      to: Math.min(Number.POSITIVE_INFINITY, ...resets.filter((at) => at > c.at)),
      note: cutNote[c.tool],
      endNote: cutEndNote[c.tool],
    }));
    if (!missing(input.messages))
      for (const m of input.messages) {
        const at = this.byTime.get(m.at);
        if (at === undefined) this.byTime.set(m.at, [m]);
        else at.push(m);
      }
    this.cuts = this.changeTimes();
  }

  private get legion(): LegionRecords | undefined {
    const { kind, legion } = this.input;
    return kind === "worker" && legion !== null && !missing(legion) ? legion : undefined;
  }

  private changeTimes() {
    const times: number[] = [];
    const { lostIntervals, envoyCalls, declaredWaits, pullRequests, messages, asks } = this.input;
    if (!missing(lostIntervals)) for (const l of lostIntervals) times.push(l.from, l.to);
    if (!missing(asks)) for (const a of asks) times.push(a.from, a.to);
    if (!missing(envoyCalls)) for (const c of envoyCalls) times.push(c.at);
    for (const c of this.input.cutCalls) times.push(c.at);
    if (!missing(declaredWaits)) for (const d of declaredWaits) times.push(d.at, d.wakeAt);
    if (!missing(pullRequests))
      for (const facts of pullRequests.values()) {
        for (const s of [...facts.queue, ...facts.ci]) times.push(s.from, s.to);
        times.push(...facts.closed);
      }
    if (!missing(messages)) for (const m of messages) if (this.processExit(m)) times.push(m.at);
    const legion = this.legion;
    if (legion !== undefined) {
      for (const e of [...legion.lifecycle, ...legion.claims, ...legion.phases]) times.push(e.at);
      for (const s of legion.admissionWaiting) times.push(s.from, s.to);
    }
    return [...new Set(times)].sort((a, b) => a - b);
  }

  private messagesAt(at: number) {
    return this.byTime.get(at) ?? [];
  }

  private processExit(m: SessionMessage) {
    const text = m.text ?? "";
    if (m.kind === "error") return m.role === "assistant" && errorKind(text) === "process_exit";
    return m.role === "user" && relaunchPattern.test(text);
  }

  // Only an assistant's error row is a failed request: a tool result or a user turn can quote a 429.
  failedAt(at: number) {
    return this.messagesAt(at).some(
      (m) => m.role === "assistant" && m.kind === "error" && !excepted.has(errorKind(m.text ?? ""))
    );
  }

  /**
   * The failed request that an `r6Next` fact names on the `model` interval with its span. Only
   * `model_request_failed` is failed time: the gap after it goes by its own state and rules.
   */
  factCause(interval: StateInterval): Cause | null {
    if (interval.state !== "model") return null;
    const facts = this.factsBySpan.get(`${interval.from} ${interval.to}`) ?? [];
    const failed = facts.find((f) => f.kind === "model_request_failed");
    return failed === undefined
      ? null
      : {
          member: "failed_model_request",
          rule: `fact ${failed.kind} ${failed.class} (${r6Next})`,
        };
  }

  /** The rules that look only at the original interval's edges. */
  edgeCause(interval: StateInterval): Cause | null {
    // An r6Next set gives the failed attempt itself (F4). The time after a failed request is not
    // failed time in either version: it goes by its own state and the rules below.
    if (!this.next && this.failedAt(interval.to))
      return { member: "failed_model_request", rule: "R1 ends at a failed request" };
    // The capture's state before an exit row it excepts (session_timeline.py:1959-1985 at
    // 5b5bf0e3): with a call open, the call's state; after a tool result or a compaction,
    // interrupted; otherwise message_wait or parked. The process was down only in the last.
    if (
      (interval.state === "message_wait" || interval.state === "parked") &&
      this.messagesAt(interval.to).some((m) => this.processExit(m))
    )
      return { member: "idle", rule: "process exit until it runs again" };
    if (interval.state === "interrupted")
      return { member: "interrupted_other", rule: "R3 interrupted" };
    return null;
  }

  /** Notes on this piece that `rule`'s input was not read. */
  private passed(rule: UnreadRule, notes: Note[]) {
    const note = this.unread[rule];
    if (note !== undefined) notes.push(note);
  }

  refusal(x: number, notes: Note[]): Cause | null {
    const { lostIntervals } = this.input;
    this.passed("lost", notes);
    if (missing(lostIntervals)) return null;
    return lostIntervals.some((l) => l.causes.includes("refusal") && l.from <= x && x < l.to)
      ? { member: "refused_model_call", rule: "lost refusal (session_lost_intervals_public)" }
      : null;
  }

  /**
   * A pull request's cause at `x`; a closed one gives none. Unread facts give none either, so the
   * later rules run (B6), with a note for the member that takes the piece.
   */
  private pullRequest(n: number, x: number, rule: string, notes: Note[]): Cause | null {
    const { pullRequests } = this.input;
    this.passed("pullRequests", notes);
    if (missing(pullRequests)) return null;
    const facts = pullRequests.get(n);
    if (facts === undefined) {
      // B10: the read gives no fact of this pull request, so it is not read for this wait; it is
      // never "open" by default.
      const reason = `no fact of pull request ${n} was read`;
      for (const m of ["merge_queue_wait", "ci_wait", "agent_wait"] as const)
        if (!this.unknown.has(m)) this.unknown.set(m, reason);
      const note = this.noFacts.get(n) ?? {
        rank: 6,
        text: `waits on pull request ${n} (pull request facts: ${reason})`,
      };
      this.noFacts.set(n, note);
      notes.push(note);
      return null;
    }
    if (within(facts.queue, x))
      return { member: "merge_queue_wait", rule: `${rule} pull request in merge queue` };
    if (within(facts.ci, x)) return { member: "ci_wait", rule: `${rule} pull request CI run` };
    const lastClose = Math.max(Number.NEGATIVE_INFINITY, ...facts.closed.filter((c) => c <= x));
    const lastActive = Math.max(
      Number.NEGATIVE_INFINITY,
      ...[...facts.queue, ...facts.ci].map((s) => s.from).filter((t) => t <= x)
    );
    if (lastClose > lastActive) return null;
    return { member: "agent_wait", rule: `${rule} pull request open` };
  }

  pullRequestOf(topic: string) {
    const match = this.topicPattern.exec(topic.replace(/^notifications\./, ""));
    return match === null ? undefined : Number(match[1]);
  }

  private topic(topic: string, x: number, rule: string, notes: Note[]): Cause | null {
    const bare = topic.replace(/^notifications\./, "");
    const pr = this.pullRequestOf(bare);
    if (pr !== undefined) return this.pullRequest(pr, x, rule, notes);
    if (/^dispatch\.issue\.[^.]+\.[^.]+/.test(bare))
      return { member: "agent_wait", rule: `${rule} dispatch issue topic` };
    return null;
  }

  namedPullRequests(text: string) {
    const found = new Set<number>();
    for (const match of text.matchAll(this.prTextPattern)) found.add(Number(match[1] ?? match[2]));
    return found;
  }

  /** R4 for the targets of one kind. */
  target(
    kind: string,
    targets: readonly WaitTarget[],
    interval: StateInterval,
    x: number,
    notes: Note[]
  ): Cause | null {
    if (kind === "envoy")
      return strongest(
        targets.flatMap((t) =>
          t.target
            .split(/\s+/)
            .filter((topic) => topic !== "")
            .map((topic) => this.topic(topic, x, "R4 envoy", notes))
            .filter((c): c is Cause => c !== null)
        )
      );
    if (kind === "command" && this.next)
      return { member: "command_wait", rule: `R4 command (${r6Next} classes builds)` };
    if (kind === "command") {
      const { callClasses, jobs } = this.input;
      // The target is a build or a command, so no later rule may take it; the class is unknown.
      this.passed("callClasses", notes);
      this.passed("jobs", notes);
      if (missing(callClasses) || missing(jobs))
        return { member: "cause_unknown", rule: "R4 command call class not read" };
      return strongest(
        targets.map((t) => {
          const launch = stateAt(
            jobs.filter((j) => j.job === t.target),
            interval.from
          );
          const callId = launch?.callId ?? t.callId;
          const callClass = callClasses.get(callId);
          if (callClass === undefined) {
            // An absent class reads as an unread class map does (B10's class), never a command.
            const reason = `the call class read holds no call ${callId}`;
            for (const m of ["build_wait", "command_wait"] as const)
              if (!this.unknown.has(m)) this.unknown.set(m, reason);
            const note = this.noClass.get(callId) ?? {
              rank: 6,
              text: `build or command waits (call classes: ${reason})`,
            };
            this.noClass.set(callId, note);
            notes.push(note);
            return { member: "cause_unknown", rule: "R4 command call class not found" };
          }
          return callClass === "lean build"
            ? { member: "build_wait", rule: "R4 command the pipeline classes lean build" }
            : { member: "command_wait", rule: `R4 command class ${callClass}` };
        })
      );
    }
    const member = Object.hasOwn(kindMember, kind) ? kindMember[kind] : undefined;
    return member === undefined ? null : { member, rule: `R4 ${kind}` };
  }

  subscription(x: number, notes: Note[]): Cause | null {
    const { envoyCalls, declaredWaits, pullRequests } = this.input;
    this.passed("envoy", notes);
    const cut = this.cutSpans.filter((s) => s.from <= x && x < s.to);
    for (const s of cut) notes.push(s.note);
    if (missing(envoyCalls)) return null;
    const live = new Map<string, number>();
    for (const call of [...envoyCalls].sort((a, b) => a.at - b.at)) {
      if (call.at > x) break;
      if (call.op === "subscribe") for (const t of call.topics ?? []) live.set(t, call.at);
      else if (call.topics === null) live.clear();
      else for (const t of call.topics) live.delete(t);
    }
    const found: { cause: Cause; since: number }[] = [];
    for (const [topic, since] of live) {
      const pr = this.pullRequestOf(topic);
      if (pr !== undefined && !missing(pullRequests)) {
        let renewed = since;
        for (const [t, at] of live)
          if (this.pullRequestOf(t) === pr) renewed = Math.max(renewed, at);
        if (!missing(declaredWaits))
          for (const d of declaredWaits)
            if (d.at <= x && this.namedPullRequests(d.text).has(pr))
              renewed = Math.max(renewed, d.at);
        const closed = pullRequests.get(pr)?.closed ?? [];
        if (closed.some((c) => c > renewed && c <= x)) continue;
      }
      const cause = this.topic(topic, x, "R5 subscription", notes);
      if (cause !== null) found.push({ cause, since });
    }
    const cause = strongest(found.map((f) => f.cause));
    if (cause !== null)
      for (const s of cut) {
        const kept = strongest(found.filter((f) => f.since > s.from).map((f) => f.cause));
        if (kept?.member !== cause.member) notes.push(s.endNote);
      }
    return cause;
  }

  declared(x: number, notes: Note[]): Cause | null {
    const { declaredWaits } = this.input;
    this.passed("declared", notes);
    if (missing(declaredWaits)) return null;
    const newest = stateAt(declaredWaits, x);
    if (newest === undefined || newest.wakeAt <= x) return null;
    const named = this.namedPullRequests(newest.text);
    if (named.size === 0) return { member: "agent_wait", rule: "R6 declared wait" };
    return strongest(
      [...named]
        .map((pr) => this.pullRequest(pr, x, "R6 declared wait", notes))
        .filter((c): c is Cause => c !== null)
    );
  }

  /**
   * R8 (method rule 10): a worker other than an architect whose claim is idle while the issue's
   * phase is not its own; a role with no phase of its own finds every phase another role's (F8).
   */
  phaseWorkerIdle(x: number) {
    const legion = this.legion;
    if (legion === undefined || legion.role === "architect") return false;
    const own = Object.hasOwn(phaseOfRole, legion.role) ? phaseOfRole[legion.role] : undefined;
    const claim = stateAt(
      legion.claims.filter((c) => c.role === legion.role),
      x
    );
    const phase = stateAt(legion.phases, x);
    return claim?.claim === "idle" && phase !== undefined && phase.phase !== own;
  }

  legionCause(x: number, notes: Note[]): Cause | null {
    this.passed("legion", notes);
    const legion = this.legion;
    if (legion === undefined) return null;
    if (stateAt(legion.lifecycle, x)?.kind === "end")
      return { member: "idle", rule: "R7 worker between Legion's end and launch" };
    if (this.phaseWorkerIdle(x))
      return { member: "idle", rule: "R8 phase worker idle in another role's phase" };
    if (legion.role === "architect") {
      const claims = new Map<string, string>();
      for (const c of [...legion.claims].sort((a, b) => a.at - b.at))
        if (c.at <= x) claims.set(c.role, c.claim);
      if (
        claims.get("architect") === "idle" &&
        [...claims].some(([role, claim]) => role !== "architect" && claim === "working")
      )
        return { member: "agent_wait", rule: "R9 architect idle while another role works" };
    }
    if (within(legion.admissionWaiting, x))
      return { member: "agent_wait", rule: "R9 issue in the admission line" };
    return null;
  }

  private subagentIdle(interval: StateInterval, notes: Note[]): Cause | null {
    if (this.input.kind !== "subagent") return null;
    this.passed("subagent", notes);
    const answer = this.messagesAt(interval.from).some(
      (m) => m.role === "assistant" && m.kind === "assistant"
    );
    return answer && this.messagesAt(interval.to).some((m) => parentRoles.has(m.role))
      ? { member: "idle", rule: "R10 subagent after its answer until its parent writes" }
      : null;
  }

  /** The rules from rule 1 on, for one piece of one kind of an interval in a rule state. */
  ruleCause(
    interval: StateInterval,
    edge: Cause | null,
    kind: string | undefined,
    targets: readonly WaitTarget[],
    x: number
  ): Named {
    const notes: Note[] = [];
    const cause =
      this.refusal(x, notes) ?? edge ?? this.pieceCause(interval, kind, targets, x, notes);
    return { ...cause, notes: [...new Set(notes)] };
  }

  /** The rules after the edge rules, for one piece of one kind. */
  private pieceCause(
    interval: StateInterval,
    kind: string | undefined,
    targets: readonly WaitTarget[],
    x: number,
    notes: Note[]
  ): Cause {
    // Unread error rows: a failed request or a process exit at the edge would have taken the piece.
    this.passed("edge", notes);
    const fromTarget = kind === undefined ? null : this.target(kind, targets, interval, x, notes);
    return (
      fromTarget ??
      this.timeCause(x, { interval }, notes) ?? {
        member: "cause_unknown",
        rule: "R11 no record gives the cause",
      }
    );
  }

  /**
   * The rules on time, R5 to R10a, in the method's order: the one list for a piece of a wait
   * interval and for outside seconds (reviewer round 2, item 7). Only R10 differs by place: a
   * subagent after its answer until its parent writes, or after its own last answer outside.
   */
  private timeCause(x: number, place: Place, notes: Note[]): Cause | null {
    return (
      this.subscription(x, notes) ??
      this.declared(x, notes) ??
      this.legionCause(x, notes) ??
      ("interval" in place
        ? this.subagentIdle(place.interval, notes)
        : this.answeredOutside(place.afterLast, notes)) ??
      this.openAsk(x, notes)
    );
  }

  /** Design section 3: the session's own open Dispatch ask, when no earlier rule matched. */
  private openAsk(x: number, notes: Note[]): Cause | null {
    const { asks } = this.input;
    this.passed("asks", notes);
    return !missing(asks) && within(asks, x)
      ? { member: "person_wait", rule: "R10a the session's own Dispatch ask is open" }
      : null;
  }

  /** A subagent after its last record, when that record is its own answer. */
  private answeredOutside(afterLast: boolean, notes: Note[]): Cause | null {
    const { kind, lastMessage } = this.input;
    if (!afterLast || kind !== "subagent") return null;
    this.passed("lastMessage", notes);
    return !missing(lastMessage) &&
      lastMessage?.role === "assistant" &&
      lastMessage.kind === "assistant"
      ? { member: "idle", rule: "R10 subagent after its own last answer (outside)" }
      : null;
  }

  /**
   * Outside seconds enter the rule list (T1TimeLead's ruling 1). They have no R6 interval, so the
   * rules on an interval's edges, targets and states (R1-R4, R10's message order) and the lost
   * refusal (only seconds R6 labels) do not apply; the rules on time do, in the list's order.
   */
  outsideCause(x: number, afterLast: boolean): Named {
    const notes: Note[] = [];
    const cause = this.timeCause(x, { afterLast }, notes) ?? {
      member: "cause_unknown",
      rule: afterLast ? "R11 outside after the last record" : "R11 outside before the first record",
    };
    return { ...cause, notes: [...new Set(notes)] };
  }

  /** Cuts [from, to) at every change time and names each piece. */
  pieces(from: number, to: number, name: (x: number) => Named, group: Group, out: Draft[]) {
    let start = from;
    let i = 0;
    for (let hi = this.cuts.length; i < hi; ) {
      const mid = (i + hi) >> 1;
      if ((this.cuts[mid] ?? 0) <= from) i = mid + 1;
      else hi = mid;
    }
    while (start < to) {
      const next = i < this.cuts.length && (this.cuts[i] ?? to) < to ? (this.cuts[i] ?? to) : to;
      const { notes, ...cause } = name(start);
      push(out, { ...cause, group, startMs: start, endMs: next, notes });
      start = next;
      i++;
    }
  }
}

function push(out: Draft[], slice: Draft) {
  if (slice.endMs <= slice.startMs) return;
  const last = out.at(-1);
  if (
    last !== undefined &&
    last.endMs === slice.startMs &&
    last.member === slice.member &&
    last.rule === slice.rule &&
    last.group === slice.group &&
    last.notes.length === slice.notes.length &&
    last.notes.every((n, k) => n === slice.notes[k])
  )
    last.endMs = slice.endMs;
  else out.push(slice);
}

function waitKinds(interval: StateInterval) {
  const kinds: string[] = [];
  for (const t of interval.targets) if (!kinds.includes(t.kind)) kinds.push(t.kind);
  if (
    kinds.length === 0 &&
    interval.waitKind !== "" &&
    interval.waitKind !== "unknown" &&
    interval.waitKind !== "multiple"
  )
    kinds.push(interval.waitKind);
  return kinds;
}

/** Names the seconds [from, to) of one interval, whose level-one group is `group`. */
function place(
  session: Session,
  interval: StateInterval,
  group: Group,
  from: number,
  to: number,
  slices: Draft[]
) {
  if (to <= from) return;
  // An r6Next fact names its interval: a failed request or the gap after it is never model work.
  const fact = session.next ? session.factCause(interval) : null;
  if (fact !== null && group !== "unknown") {
    push(slices, { ...fact, group, startMs: from, endMs: to, notes: [] });
    return;
  }
  // A failed attempt that a prior set labels model stays a failed request, never model work.
  if (
    !session.next &&
    group === "work" &&
    interval.state === "model" &&
    session.failedAt(interval.to)
  ) {
    push(slices, {
      member: "failed_model_request",
      group,
      startMs: from,
      endMs: to,
      rule: "R1 ends at a failed request (R6 model)",
      notes: [],
    });
    return;
  }
  if (group === "unknown" || !ruleStates.has(interval.state)) {
    const member =
      group === "unknown" || !Object.hasOwn(passThrough, interval.state)
        ? "unknown"
        : passThrough[interval.state];
    push(slices, {
      member: member ?? "unknown",
      group,
      startMs: from,
      endMs: to,
      rule: `level1 ${member ?? "unknown"}`,
      notes: [],
    });
    return;
  }
  const edge = session.edgeCause(interval);
  const kinds = interval.state === "interrupted" ? [] : waitKinds(interval);
  const shares: [string | undefined, number, number][] = [];
  if (kinds.length <= 1) shares.push([kinds[0], from, to]);
  else {
    const piece = Math.floor((to - from) / kinds.length);
    for (const [k, kind] of kinds.entries())
      shares.push([kind, from + k * piece, k === kinds.length - 1 ? to : from + (k + 1) * piece]);
  }
  for (const [kind, a, b] of shares) {
    const targets = interval.targets.filter((t) => t.kind === kind);
    session.pieces(a, b, (x) => session.ruleCause(interval, edge, kind, targets, x), group, slices);
  }
}

const noCallOpen = "tool work with no call open in the pipeline's records";

function gcd(a: bigint, b: bigint): bigint {
  return b === 0n ? a : gcd(b, a % b);
}

/**
 * Plan decision 11. Each class's share of R6 `tool_work`: the `tool_work` slices are cut at every
 * call row's edge, and the classes with a call open in a piece share it equally. The shares are
 * kept exact and rounded by largest remainder, ties by class name, so they add up to `toolWork`.
 * `workUnknown`, when given, is why `toolWork` is not known: then every share is null with it. The
 * classes are those with a call open in the window. Their open time and starts are not computed
 * here: the API takes them from the Experiment page's read, `toolHoursSql` (R4, finding 5(b)).
 */
function toolTime(
  calls: Read<readonly ToolCall[]>,
  slices: readonly Slice[],
  window: Span,
  toolWork: number,
  workUnknown: string | null
): Pick<TimeSplit, "tools" | "toolsUnknown" | "toolsWorkUnknown"> {
  if (missing(calls))
    return { tools: [], toolsUnknown: calls.missing, toolsWorkUnknown: calls.missing };
  const present = new Set(
    calls.filter((c) => c.to > window.from && c.from < window.to).map((c) => c.class)
  );
  // For each class, the milliseconds it shared, by the number of classes that shared them.
  const shared = new Map<string, Map<number, number>>();
  const work = slices.filter((s) => s.member === "tool_work").sort((a, b) => a.startMs - b.startMs);
  const edges = calls
    .filter((c) => c.to > c.from)
    .flatMap((c) => [
      { at: c.from, cls: c.class, step: 1 },
      { at: c.to, cls: c.class, step: -1 },
    ])
    .sort((a, b) => a.at - b.at);
  const times = [
    ...new Set([...edges.map((e) => e.at), ...work.flatMap((s) => [s.startMs, s.endMs])]),
  ].sort((a, b) => a - b);
  const openCalls = new Map<string, number>();
  let uncovered = false;
  let e = 0;
  let w = 0;
  for (let i = 0; i + 1 < times.length; i++) {
    const a = times[i] ?? 0;
    const b = times[i + 1] ?? 0;
    for (let edge = edges[e]; edge !== undefined && edge.at <= a; edge = edges[++e])
      openCalls.set(edge.cls, (openCalls.get(edge.cls) ?? 0) + edge.step);
    while ((work[w]?.endMs ?? Number.POSITIVE_INFINITY) <= a) w++;
    if ((work[w]?.startMs ?? Number.POSITIVE_INFINITY) > a) continue;
    const classes = [...openCalls].filter(([, n]) => n > 0).map(([cls]) => cls);
    if (classes.length === 0) uncovered = true;
    for (const cls of classes) {
      const byCount = shared.get(cls) ?? new Map<number, number>();
      byCount.set(classes.length, (byCount.get(classes.length) ?? 0) + b - a);
      shared.set(cls, byCount);
    }
  }
  // Class names are distinct, so no two compare equal.
  const names = [...new Set([...present, ...shared.keys()])].sort((a, b) => (a < b ? -1 : 1));
  let unit = 1n;
  for (const byCount of shared.values())
    for (const count of byCount.keys()) unit = (unit * BigInt(count)) / gcd(unit, BigInt(count));
  const exact = names.map((cls) => {
    let n = 0n;
    for (const [count, ms] of shared.get(cls) ?? []) n += BigInt(ms) * (unit / BigInt(count));
    return { cls, whole: n / unit, rest: n % unit };
  });
  let left = BigInt(toolWork) - exact.reduce((total, x) => total + x.whole, 0n);
  for (const x of [...exact].sort((p, q) =>
    q.rest > p.rest ? 1 : q.rest < p.rest ? -1 : p.cls < q.cls ? -1 : 1
  )) {
    if (left <= 0n) break;
    x.whole += 1n;
    left -= 1n;
  }
  const reason = workUnknown ?? (uncovered ? noCallOpen : null);
  return {
    tools: exact.map((x) => ({
      class: x.cls,
      workMs: reason === null ? Number(x.whole) : null,
    })),
    toolsUnknown: null,
    toolsWorkUnknown: reason,
  };
}

/**
 * B5: the span of a fact that no interval has is unknown wherever it falls, in an interval, a
 * residual gap or outside seconds; each slice keeps its level-one group. `taken` gives each member
 * whose seconds such a span took, with the first fact's reason: that member is unknown too.
 */
function cutUnmatched(
  slices: readonly Draft[],
  orphans: readonly { fact: SetFact; reason: string }[]
) {
  const spans = [...orphans].sort((a, b) => a.fact.from - b.fact.from);
  const out: Draft[] = [];
  const taken = new Map<Member, string>();
  for (const slice of slices) {
    let start = slice.startMs;
    for (const { fact: o, reason } of spans) {
      const a = Math.max(o.from, start);
      const b = Math.min(o.to, slice.endMs);
      if (b <= a) continue;
      push(out, { ...slice, startMs: start, endMs: a });
      push(out, {
        member: "unknown",
        group: slice.group,
        startMs: a,
        endMs: b,
        rule: `unmatched fact ${o.kind} (${r6Next})`,
        notes: [],
      });
      if (!taken.has(slice.member)) taken.set(slice.member, reason);
      start = b;
    }
    push(out, { ...slice, startMs: start, endMs: slice.endMs });
  }
  return { split: out, taken };
}

function sumsOf(slices: readonly Slice[]) {
  const sums = Object.fromEntries(levelTwoMembers.map((m) => [m, 0])) as Record<Member, number>;
  const groups = Object.fromEntries(levelOneGroups.map((g) => [g, 0])) as Record<Group, number>;
  for (const s of slices) {
    sums[s.member] += s.endMs - s.startMs;
    groups[s.group] += s.endMs - s.startMs;
  }
  return { sums, groups, openMs: slices.reduce((total, s) => total + s.endMs - s.startMs, 0) };
}

/**
 * R8 and N10: a session whose transcript span or R6 set was not read, or that has no `ok` set,
 * has every member and group unknown with the reason, never 0 or a shrunken span. With the span
 * read, its seconds in the window are laid down as `unknown`, so `openMs` stays known.
 */
function unreadSplit(input: SessionInput, window: Span, reason: string): TimeSplit {
  const slices: Slice[] = [];
  const { span } = input;
  if (!missing(span)) {
    const from = Math.max(window.from, span.from);
    const to = Math.min(window.to, span.to);
    if (to > from)
      slices.push({ member: "unknown", group: "unknown", startMs: from, endMs: to, rule: reason });
  }
  const { sums, groups, openMs } = sumsOf(slices);
  return {
    slices,
    sums,
    groups,
    openMs: missing(span) ? null : openMs,
    values: Object.fromEntries(levelTwoMembers.map((m) => [m, null])) as Record<Member, null>,
    groupsUnknown: reason,
    unknownMembers: levelTwoMembers.map((member) => ({ member, reason })),
    mayInclude: [],
    cutCallMs: 0,
    cutAgentWaitMs: 0,
    ...toolTime(input.toolCalls, slices, window, 0, reason),
  };
}

/** Splits one session's span inside `window` into level-two members. */
export function splitSession(input: SessionInput, window: Span): TimeSplit {
  const { span, set } = input;
  if (missing(span)) return unreadSplit(input, window, span.missing);
  if (missing(set)) return unreadSplit(input, window, set.missing);
  const session = new Session(input, set);
  const known = set.classifier === r6Prior || session.next;
  const slices: Draft[] = [];
  const intervals = [...set.intervals].sort((a, b) => a.from - b.from || a.to - b.to);
  // N1: each interval is cut once, at the span and the window together, as the outside seconds are.
  const end = Math.min(window.to, span.to);
  let covered = Math.max(window.from, span.from);
  for (const interval of intervals) {
    const from = Math.max(interval.from, covered);
    const to = Math.min(interval.to, end);
    if (to <= from) continue;
    covered = to;
    const { stateToPart } = workTimeClassification;
    const part =
      known && Object.hasOwn(stateToPart, interval.state) ? stateToPart[interval.state] : undefined;
    const group: Group =
      part === "work" || part === "waiting" || part === "stalled" || part === "interrupted"
        ? part
        : "unknown";
    place(session, interval, group, from, to, slices);
  }
  const last = set.classified?.to ?? Number.POSITIVE_INFINITY;
  for (const gap of outsideIntervals(span, set.intervals, set.classified, window.from, window.to)) {
    if (gap.state === "residual_gap") {
      push(slices, {
        member: "residual_gap",
        group: "residual_gap",
        startMs: gap.from,
        endMs: gap.to,
        rule: "level1 residual_gap",
        notes: [],
      });
      continue;
    }
    const afterLast = gap.from >= last;
    session.pieces(
      gap.from,
      gap.to,
      (x) => session.outsideCause(x, afterLast),
      "outside_classifier",
      slices
    );
  }
  slices.sort((a, b) => a.startMs - b.startMs);
  const { split, taken } = cutUnmatched(slices, session.orphans);
  // Decision 3: an unmatched fact's span is unknown, so is each member that would hold it. The
  // seconds it takes from `unknown` were unknown already.
  for (const [member, reason] of taken)
    if (member !== "unknown" && !session.unknown.has(member)) session.unknown.set(member, reason);
  // A classifier the module does not know: its states mean nothing here, so no part is known.
  const groupsUnknown = known ? null : `the module does not know R6 classifier ${set.classifier}`;
  if (groupsUnknown !== null)
    for (const m of levelTwoMembers)
      if (!session.unknown.has(m)) session.unknown.set(m, groupsUnknown);
  const { sums, groups, openMs } = sumsOf(split);
  const values = Object.fromEntries(
    levelTwoMembers.map((m) => [m, session.unknown.has(m) ? null : sums[m]])
  ) as Record<Member, number | null>;
  // N7: each known member that took seconds past an unread rule, once, naming each such input.
  const passed = new Map<Member, Map<string, number>>();
  const cutNotes = new Set(Object.values(cutNote));
  const cutEndNotes = new Set(Object.values(cutEndNote));
  let cutCallMs = 0;
  let cutAgentWaitMs = 0;
  for (const s of split) {
    if (session.unknown.has(s.member)) continue;
    const notes = s.notes.filter((n) => n.members === undefined || n.members.has(s.member));
    if (notes.some((n) => cutNotes.has(n))) cutCallMs += s.endMs - s.startMs;
    if (notes.some((n) => cutEndNotes.has(n))) cutAgentWaitMs += s.endMs - s.startMs;
    for (const n of notes) {
      const texts = passed.get(s.member) ?? new Map<string, number>();
      texts.set(n.text, n.rank);
      passed.set(s.member, texts);
    }
  }
  const mayInclude = levelTwoMembers.flatMap((member) => {
    const texts = [...(passed.get(member) ?? [])].sort(
      ([a, rankA], [b, rankB]) => rankA - rankB || (a < b ? -1 : 1)
    );
    return texts.length === 0
      ? []
      : [{ member, reason: `may include ${texts.map(([text]) => text).join("; ")}` }];
  });
  return {
    slices: split.map(({ notes: _, ...slice }) => slice),
    sums,
    values,
    groups,
    groupsUnknown,
    openMs,
    unknownMembers: [...session.unknown].map(([member, reason]) => ({ member, reason })),
    mayInclude,
    cutCallMs,
    cutAgentWaitMs,
    ...toolTime(
      input.toolCalls,
      split,
      window,
      sums.tool_work,
      taken.get("tool_work") ?? groupsUnknown
    ),
  };
}

/** The API design's parts (`total.parts`, `roles[].parts`, `sessions[].parts`). */
export const apiParts = [
  "work",
  "model_work",
  "failed_request_in_model",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
  ...waitMembers,
] as const;
export type ApiPart = (typeof apiParts)[number];

/**
 * The parts and the reason of each null part, from one place so the two never disagree. `stalled`
 * and `residual_gap` name both a group and an activity: their one part is null, with the reason,
 * when the module calls the activity unknown (reviewer round 3, finding 1).
 */
function apiAnswer(split: TimeSplit) {
  const failedInModel = split.slices
    .filter((s) => s.group === "work" && s.member === "failed_model_request")
    .reduce((total, s) => total + s.endMs - s.startMs, 0);
  const reasons = new Map(split.unknownMembers.map((u) => [u.member, u.reason]));
  const parts = {} as Record<ApiPart, number | null>;
  const unknown: { part: ApiPart; reason: string }[] = [];
  const put = (part: ApiPart, value: number, reason: string | null | undefined) => {
    parts[part] = reason == null ? value : null;
    if (reason != null) unknown.push({ part, reason });
  };
  for (const part of apiParts)
    if ((levelOneGroups as readonly string[]).includes(part))
      put(part, split.groups[part as Group], split.groupsUnknown ?? reasons.get(part as Member));
    else if (part === "failed_request_in_model")
      put(part, failedInModel, reasons.get("failed_model_request"));
    else put(part, split.sums[part as Member], reasons.get(part as Member));
  return { parts, unknown };
}

/**
 * One session's parts as the API sends them: R6's groups; model work, which is R6 `model` less
 * the failed requests that R6 labels `model`; that failed time itself; and the wait activities.
 * A part that lacks an input is null, and `partsUnknownOf` gives its reason.
 */
export function partsOf(split: TimeSplit): Record<ApiPart, number | null> {
  return apiAnswer(split).parts;
}

/** The API's `parts_unknown`: each null part of `partsOf` with its reason, in the parts' order. */
export function partsUnknownOf(split: TimeSplit): { part: ApiPart; reason: string }[] {
  return apiAnswer(split).unknown;
}

/**
 * The module's part of the API's `tools` items: `{class, work_ms}`, sorted by class. The API adds
 * `ms` and `starts` from the Experiment page's read (`toolHoursSql`), joined by class.
 */
export function toolsOf(split: TimeSplit): { class: string; work_ms: number | null }[] {
  return split.tools.map((t) => ({ class: t.class, work_ms: t.workMs }));
}
