import { workTimeClassification } from "../../shared/timeline";
import {
  ceilMs,
  type ExactWindow,
  endNs,
  floorDiv,
  floorMs,
  msOfNs,
  msText,
  type Ns,
  nsOfMs,
  startNs,
} from "./time-ns";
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
export type Missing = { readonly missing: string; readonly source?: Source };
export type Read<T> = T | Missing;

export type GapInput =
  | "span"
  | "set"
  | "facts"
  | "messages"
  | "edges"
  | "lastMessage"
  | "callClasses"
  | "jobs"
  | "envoyCalls"
  | "declaredWaits"
  | "pullRequests"
  | "ciRuns"
  | "legion"
  | "admission"
  | "lostIntervals"
  | "asks"
  | "toolCalls"
  | "intervals";
export type GapDefect =
  | "unread"
  | "absent"
  | "corrupt"
  | "conflict"
  | "outcome_unknown"
  | "unrecognized";
export type Source = { input: GapInput; key: string; defect: GapDefect };
export type Gap = { sources: readonly Source[]; members: readonly Member[] };
export type RuleId =
  | "1"
  | "2"
  | "3"
  | "4"
  | "5"
  | "6"
  | "7"
  | "8"
  | "9"
  | "10"
  | "11"
  | "12"
  | "13"
  | "14"
  | "L1"
  | "L1-unknown"
  | "gap"
  | "fact"
  | "residual"
  | "conflict";

export type UnparsedCall = {
  at: number;
  callId: string;
  reason: string;
  input: "envoyCalls" | "declaredWaits";
};

export type WaitTarget = { kind: string; target: string; callId: string };
/** One counted R6 interval with clock `whole`, uncut. */
export type StateInterval = Span & {
  state: string;
  waitKind: string;
  targets: readonly WaitTarget[];
};
/**
 * A transcript row. `text` holds an error row's whole text, or the first 300 characters of a user
 * turn.
 */
export type SessionMessage = { at: number; role: string; kind: string; text?: string };
/** An Envoy subscription change with its recorded topics. `topics` null removes all topics. */
export type EnvoyCall = {
  at: number;
  callId: string;
  outcome: "ok" | "unknown";
  op: "subscribe" | "unsubscribe";
  topics: readonly string[] | null;
};
/**
 * An `eval` cell, or a `write` whose kept text gives no whole path, that the pipeline cut at 4,000
 * characters and whose kept text names no Envoy call: it may hold one past the cut. For a `write`,
 * the kept text is tested for the subscription address (`xd://envoy_subscribe` or
 * `xd://envoy_unsubscribe`), and a `write` cut inside its path also counts as cut. That call may
 * have changed the subscriptions from the cut call on, until a read Envoy call later than the cut
 * call sets the state of every topic (an unsubscribe of all topics), or to the session's end; a
 * read subscribe or unsubscribe of named topics does not end it. Over that span, the `idle` and
 * `cause_unknown` seconds that pass the subscription rule may include waits on agents, and the
 * `agent_wait`, `ci_wait` and `merge_queue_wait` seconds that only subscriptions read at or before
 * the cut call give may include other activities, since the call may have ended them.
 */
export type CutCall = { at: number; tool: "eval" | "write" };
export type DeclaredWait = {
  at: number;
  callId: string;
  wakeAtNs: Ns;
  text: string;
  outcome: "ok" | "unknown";
};
export type CiAttempt = Span & { key?: string };
export const ciRunLimitMs = 35 * 86_400_000;
export type PullRequestFacts = {
  queue: readonly Span[];
  active: readonly Span[];
  ci: readonly CiAttempt[];
  ciMissing?: Missing;
  mergedAt: number | null;
  subscriptionCloses: readonly number[];
  closeReceipts: readonly number[];
  stateGap: { at: number; source: Source; reason: string } | null;
};
export type AskSpan = Span & { askId: string };
export type AskGap = { askId: string; at: number; defect: "absent" | "conflict" };
/** A background job and the call that started it. */
export type BackgroundJob = { job: string; callId: string; at: number };
export type UndecodableJob = { undecodable: { callId: string; at: number } };
export type LegionRecords = {
  issue: string;
  role: string;
  lifecycle: readonly { at: number; kind: "launch" | "end" }[];
  claims: readonly { at: number; role: string; claim: string }[];
  phases: readonly { at: number; phase: string }[];
  admissionWaiting: readonly Span[];
  admissionKnownFrom: number | null;
  admissionMissing?: Missing;
  stateMissing?: boolean;
  stateReadMissing?: Missing;
  corrupt: readonly { at: number; seq: number }[];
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
export type ToolTime = { class: string; workMs: number | null; workNs: Ns | null };

/**
 * R6's classifier before Capture's F2, F4 and F5 change: for its sets the module derives F2 and F4.
 * Named here, not taken from the shared timeline, whose version may move on.
 */
export const r6Prior = "r6-2026-12-22.2";
/**
 * The R6 version that gives F2, F4 and F5 itself: a failed request's seconds are state `model`
 * with the fact `model_request_failed`, the gap after it keeps its state with the fact
 * `after_failed_request`, which is not failed time, a gap across an inbound message is `model`
 * (fact `model_across_inbound`), and a build in a literal wrapper is a `build` wait.
 */
export const r6Next = "r6-2026-12-28.1";
/** A fact of an `r6Next` set. `matched` is false when no `whole` interval of the set has its span. */
export type SetFact = Span & { kind: string; class: string; matched: boolean };
const factMember: Readonly<Record<string, Member>> = {
  model_request_failed: "failed_model_request",
  model_across_inbound: "model_work",
};

/** One session's newest `ok` R6 set: its classifier, the span its counted intervals cover, those
 * intervals that touch the window, and its facts. */
export type StateSet = {
  classifier: string;
  /** Null is a recorded coverage row without bounds. Undefined means no coverage metadata. */
  classified: Span | null | undefined;
  intervals: readonly StateInterval[];
  /** The facts of an `r6Next` set that touch the window; null for a set of an earlier version. */
  facts: Read<readonly SetFact[]> | null;
};

/**
 * One session's records. `span` is the transcript's span and `set` its R6 set: when either is not
 * read, or the session has no `ok` set, every part is unknown with the reason, never 0 or a
 * shrunken span (R8). `messages` holds every assistant error row and every user turn the
 * daemon sends on a relaunch, with their text; for a subagent, also its own answers and its
 * parent's messages. `legion` is null for a session that is not a Legion worker.
 */
export type SessionInput = {
  kind: "worker" | "subagent" | "other";
  repository: string;
  span: Read<Span>;
  set: Read<StateSet>;
  messages: Read<readonly SessionMessage[]>;
  edges: Read<readonly SessionMessage[]>;
  lastMessage: Read<SessionMessage | null>;
  callClasses: Read<ReadonlyMap<string, string>>;
  jobs: Read<readonly (BackgroundJob | UndecodableJob)[]>;
  envoyCalls: Read<readonly EnvoyCall[]>;
  /** Original start times from the scoped raw call read, keyed by call ID. */
  callStarts?: ReadonlyMap<string, number>;
  /** From the read that gives `envoyCalls`; when that read fails, `envoyCalls` is unread. */
  cutCalls: readonly CutCall[];
  unparsed: readonly UnparsedCall[];
  declaredWaits: Read<readonly DeclaredWait[]>;
  pullRequests: Read<ReadonlyMap<number, PullRequestFacts>>;
  legion: Read<LegionRecords> | null;
  lostIntervals: Read<readonly LostInterval[]>;
  /** The spans in which a Dispatch ask that this session opened was open; an open ask ends at +Infinity. */
  asks: Read<readonly (AskSpan | AskGap)[]>;
  /** The pipeline's call rows that touch the window, uncut. */
  toolCalls: Read<readonly ToolCall[]>;
  covered: { jobs: Span; admission: Span; callClasses?: ReadonlySet<string> };
};

type SliceFields = { member: Member; group: Group; rule: string };
type EvidenceReason = { reason: string; sources: readonly Source[] };
type InputReason = { reason: string; source: Source };
export type SliceNote = { text: string; cut: "call" | "subscription" | null };
type ExactSlice = SliceFields &
  EvidenceReason & {
    startNs: Ns;
    endNs: Ns;
    ruleId: RuleId;
    unknownMembers: readonly Member[];
    unknownGroups: readonly Group[];
    notes: readonly SliceNote[];
    openClasses: readonly string[];
  };
export type Slice = ExactSlice & { startMs: number; endMs: number };

export type TimeSplit = {
  slices: Slice[];
  sumsNs: Record<Member, Ns>;
  groupsNs: Record<Group, Ns>;
  openNs: Ns | null;
  openUnknown: InputReason | null;
  sums: Record<Member, number>;
  groups: Record<Group, number>;
  values: Record<Member, number | null>;
  groupsUnknown: string | null;
  openMs: number | null;
  unknownMembers: (EvidenceReason & { member: Member })[];
  unknownGroups: (EvidenceReason & { group: Group })[];
  unknownTime: (EvidenceReason & { member: Member; group: Group; ns: Ns })[];
  mayInclude: readonly { member: Member; reason: string }[];
  cutCallNs: Ns;
  cutSubscriptionWaitNs: Ns;
  cutCallMs: number;
  cutSubscriptionWaitMs: number;
  tools: readonly ToolTime[];
  toolsUnknown: InputReason | null;
  toolsWorkUnknown: InputReason | null;
};

type Excepted = "process_exit" | "abort" | "no_stop_reason" | "refusal" | "no_request";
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
const retryPrefix = /^Retry budget exhausted after [0-9]+ retries: /s;
const refusalText =
  /refusal|cyber_policy|invalid_prompt|content was flagged|flagged as potentially violating/is;
const safetyBlock =
  /^(?:misalignment_policy_violation:|Provider finish_reason: content_filter$|invalid_request_error: Request blocked\.$)/s;
const noRequestText = /no request goes to|^The apiKey command .* produced no key/is;
const creditNotice = /^Claude stopped here because .* now requires usage credits/s;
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
 * It ports the capture's failed-request rule as the classifier `r6-2026-12-28.1` gives it,
 * applied to the row's whole text.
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
const passThrough: Readonly<Record<string, Member>> = {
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
const precedence: readonly Member[] = [
  "merge_queue_wait",
  "ci_wait",
  "build_wait",
  "command_wait",
  "agent_wait",
  "cause_unknown",
];

type Cause = { member: Member; ruleId: RuleId; rule: string; sources?: readonly Source[] };
type GapReason = InputReason;
export type Verdict = { cause: Cause } | { gap: Gap; reasons: readonly GapReason[] } | null;
type CutSpan = { from: Ns; to: Ns; note: SliceNote; endNote: SliceNote };
type Place = { interval: StateInterval } | { afterLast: boolean };
type TopicState = {
  since: number;
  callId: string;
  raw: string;
  filter: ReturnType<typeof envoyFilter>;
  doubts: readonly GapReason[];
};

const prMembers = ["merge_queue_wait", "ci_wait", "agent_wait"] as const;
const ciMembers = ["ci_wait", "agent_wait"] as const;
const commandMembers = ["build_wait", "command_wait"] as const;
const legionMembers = ["idle", "agent_wait"] as const;
const modelMembers = ["failed_model_request", "model_work"] as const;
const cutTexts: Record<CutCall["tool"], [string, string]> = {
  eval: [
    "waits on agents (an eval cell cut at 4,000 characters may hold an Envoy call)",
    "other activities (an eval cell cut at 4,000 characters may have ended an Envoy subscription)",
  ],
  write: [
    "waits on agents (a write cut at 4,000 characters before its path may hold an Envoy call)",
    "other activities (a write cut at 4,000 characters before its path may have ended an Envoy subscription)",
  ],
};

function missing<T>(value: Read<T>): value is Missing {
  return typeof value === "object" && value !== null && "missing" in value;
}

function order<T extends string | number | bigint>(a: T, b: T): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function earlier(a: Ns, b: Ns): Ns {
  return a < b ? a : b;
}

function later(a: Ns, b: Ns): Ns {
  return a > b ? a : b;
}

function within(span: Span, x: Ns): boolean {
  return startNs(span.from) <= x && x < endNs(span.to);
}

function stateAt<T extends { at: number }>(changes: readonly T[], x: Ns): T | undefined {
  let found: T | undefined;
  for (const change of changes)
    if (nsOfMs(change.at) <= x && (found === undefined || change.at >= found.at)) found = change;
  return found;
}

function processExit(m: SessionMessage): boolean {
  const text = m.text ?? "";
  if (m.kind === "error") return m.role === "assistant" && errorKind(text) === "process_exit";
  return m.role === "user" && relaunchPattern.test(text);
}

function sourceOrder(a: Source, b: Source): number {
  return order(a.input, b.input) || order(a.key, b.key) || order(a.defect, b.defect);
}

function evidence(reasons: readonly GapReason[]): EvidenceReason {
  const sorted = [...reasons].sort(
    (a, b) => sourceOrder(a.source, b.source) || order(a.reason, b.reason)
  );
  return {
    sources: sorted
      .filter((item, index) => {
        const previous = sorted[index - 1];
        return previous === undefined || sourceOrder(item.source, previous.source) !== 0;
      })
      .map(({ source }) => source),
    reason: [...new Set(sorted.map(({ reason }) => reason))].join("; "),
  };
}

function cause(member: Member, ruleId: RuleId, rule: string): NonNullable<Verdict> {
  return { cause: { member, ruleId, rule } };
}

function reason(input: GapInput, key: string, defect: GapDefect, text: string): GapReason {
  return { source: { input, key, defect }, reason: text };
}

function gap(members: readonly Member[], ...reasons: GapReason[]): NonNullable<Verdict> {
  return {
    gap: { sources: evidence(reasons).sources, members: [...new Set(members)].sort(order) },
    reasons,
  };
}

function unread(input: GapInput, read: Missing, members: readonly Member[]): NonNullable<Verdict> {
  return gap(members, readReason(input, read));
}

function readReason(input: GapInput, read: Missing): InputReason {
  if (read.source !== undefined) return { reason: read.missing, source: read.source };
  if (input === "span" && read.missing === "sessions_latest holds no row for the session")
    return reason(input, "span", "absent", read.missing);
  return reason(input, "read", "unread", read.missing);
}

function fallback(source: Source, unmatched: readonly Source[]): NonNullable<Verdict> {
  const sources = [source, ...unmatched].sort(sourceOrder);
  return {
    cause: {
      member: "cause_unknown",
      ruleId: "14",
      rule: "the records do not identify the cause",
      sources: sources.filter((item, index) => {
        const previous = sources[index - 1];
        return previous === undefined || sourceOrder(previous, item) !== 0;
      }),
    },
  };
}

function rank(member: Member): number {
  const index = precedence.indexOf(member);
  return index < 0 ? precedence.length : index;
}

function strongest(verdicts: readonly Verdict[]): Verdict {
  let best: Extract<NonNullable<Verdict>, { cause: Cause }> | null = null;
  for (const verdict of verdicts)
    if (
      verdict !== null &&
      "cause" in verdict &&
      (best === null || rank(verdict.cause.member) < rank(best.cause.member))
    )
      best = verdict;
  const threshold = best === null ? Infinity : rank(best.cause.member);
  const winning = verdicts.filter(
    (v): v is Extract<NonNullable<Verdict>, { gap: Gap }> =>
      v !== null && "gap" in v && v.gap.members.some((member) => rank(member) < threshold)
  );
  return winning.length > 0
    ? gap(
        winning.flatMap((v) => v.gap.members),
        ...winning.flatMap((v) => v.reasons)
      )
    : best;
}

function either(applied: Verdict, other: Verdict, doubts: readonly GapReason[]): Verdict {
  if (applied === null && other === null) return null;
  if (
    applied &&
    other &&
    "cause" in applied &&
    "cause" in other &&
    applied.cause.member === other.cause.member
  )
    return applied;
  const members: Member[] = [];
  const reasons = [...doubts];
  for (const verdict of [applied, other]) {
    if (verdict === null) continue;
    if ("cause" in verdict) members.push(verdict.cause.member);
    else {
      members.push(...verdict.gap.members);
      reasons.push(...verdict.reasons);
    }
  }
  return gap(members, ...reasons);
}

function compareCalls(
  a: { at: number; callId: string },
  b: { at: number; callId: string }
): number {
  return a.at - b.at || order(a.callId, b.callId);
}

function callDoubt(call: UnparsedCall): GapReason {
  return reason(call.input, call.callId, "corrupt", call.reason);
}

function outcomeDoubt(input: "envoyCalls" | "declaredWaits", callId: string): GapReason {
  return reason(input, callId, "outcome_unknown", `the outcome of call ${callId} is unknown`);
}

const ciRunLimitNs = BigInt(ciRunLimitMs) * 1_000_000n;

function boundedAttemptEnd(attempt: Span): Ns {
  return earlier(endNs(attempt.to), nsOfMs(attempt.from) + ciRunLimitNs);
}

function prKey(pr: number): string {
  return `pull request ${pr}`;
}

function prStateGap(pr: number, facts: PullRequestFacts): PullRequestFacts["stateGap"] {
  let stateGap = facts.stateGap;
  const { mergedAt } = facts;
  if (mergedAt !== null && [...facts.active, ...facts.queue].some((span) => span.to > mergedAt)) {
    const conflict = {
      at: mergedAt,
      source: { input: "pullRequests", key: prKey(pr), defect: "conflict" } as const,
      reason: `an active state contradicts the recorded merge of pull request ${pr}`,
    };
    if (stateGap === null || conflict.at < stateGap.at) stateGap = conflict;
  }
  return stateGap;
}

const maxSubjectBytes = 4032;
const notificationPrefix = "notifications.";
const shortTopicNamespaces = new Set([
  "github",
  "dispatch",
  "agent",
  "role",
  "team",
  "slack",
  "legion",
  "ghostwispr",
  "whatsapp",
  "envoy",
]);

function wireFilter(raw: string): string {
  const namespace = raw.split(".", 1)[0];
  return namespace !== undefined && shortTopicNamespaces.has(namespace)
    ? notificationPrefix + raw
    : raw;
}

type SlotDomain = { minBytes: number; accepts: (token: string) => boolean };
type SubjectSlot = string | SlotDomain;
type PublisherPattern = {
  slots: readonly SubjectSlot[];
  tail?: SlotDomain;
  pr?: "numbered" | "numberless";
  dispatchIssue?: boolean;
  since?: number;
};

function domain(pattern: RegExp, minBytes: number): SlotDomain {
  return { minBytes, accepts: (token) => pattern.test(token) };
}

function oneOf(...options: string[]): SlotDomain {
  return {
    minBytes: Math.min(...options.map((option) => Buffer.byteLength(option))),
    accepts: (token) => options.includes(token),
  };
}

const segment = domain(/^[^. \t\r\n*>]+$/, 1);
const digits = domain(/^[0-9]+$/, 1);
const mergeNumber: SlotDomain = {
  minBytes: 1,
  accepts: (token) => /^[1-9][0-9]{0,9}$/.test(token) && Number(token) <= 2_147_483_647,
};
const streamNumber = domain(/^[1-9][0-9]{0,8}$/, 1);
const projectKey = domain(/^[A-Z][A-Z0-9]{1,9}$/, 2);
const envoyProject: SlotDomain = {
  minBytes: 1,
  accepts: (token) => token === "_" || projectKey.accepts(token),
};
const issueKey = domain(/^[A-Z][A-Z0-9]*-[0-9]+$/, 3);
const artifactSlug = domain(/^[a-z0-9]+(?:-[a-z0-9]+)*$/, 1);
const roleToken = domain(/^[a-z0-9][a-z0-9_-]*$/, 1);
const whatsappGroup = domain(/^[^. \t\r\n*>]+@g$/, 3);

const dispatchDocumentEvents = [
  "artifact.approved",
  "artifact.changes_requested",
  "artifact.created",
  "artifact.human_edited",
  "artifact.removed",
  "artifact.renamed",
  "artifact.version",
  "ask.anchor_refreshed",
  "ask.answered",
  "ask.asked_of",
  "ask.edited",
  "ask.follower_added",
  "ask.follower_removed",
  "ask.handed_back",
  "ask.opened",
  "ask.resolved",
  "ask.rewrite_failed",
  "ask.rewriting",
  "block.invalid",
  "block.repaired",
  "comment.anchor_refreshed",
  "comment.answered",
  "comment.created",
  "comment.deleted",
  "comment.delivery",
  "comment.edited",
  "comment.reopened",
  "comment.resolved",
  "role.undelivered",
  "subscription.remove_requested",
  "subscription.removed",
  "suggestion.accepted",
  "suggestion.rejected",
  "thread.follower_added",
  "thread.follower_removed",
];
const dispatchIssueEvents = [
  ...dispatchDocumentEvents,
  "check.state_changed",
  "child.added",
  "child.removed",
  "child.status",
  "decision.kept",
  "deploy.recorded",
  "document.retired",
  "handoff.recorded",
  "issue.claimed",
  "issue.closed",
  "issue.created",
  "issue.deployed",
  "issue.pull_request_attribution_changed",
  "issue.pull_request_closed",
  "issue.released",
  "issue.role_holders_changed",
  "issue.updated",
  "message.accepted",
  "message.answered",
  "message.created",
  "message.deleted",
  "message.delivery",
  "message.edited",
  "message.withdrawn",
  "result.recorded",
  "result.retracted",
];
const dispatchProjectEvents = [
  "architecture.sync_failed",
  "architecture.synced",
  "deploy.written",
  "merge_bot.group_recorded",
  "merge_window.stack_lending_changed",
  "project.access_changed",
  "project.controller_changed",
  "project.created",
  "project.updated",
  "settings.architecture_source.updated",
  "settings.project_default_assignee.updated",
  "settings.spec_source.updated",
  "user_state.updated",
  "user_thread_state.updated",
];

function issuePatterns(event: string, since?: number): PublisherPattern[] {
  const slots = ["dispatch", "issue"] as const;
  const suffix = event.split(".");
  return [
    { slots: [...slots, issueKey, ...suffix], dispatchIssue: true, since },
    { slots: [...slots, projectKey, issueKey, ...suffix], dispatchIssue: true, since },
  ];
}

const github = ["github", segment, segment] as const;
const pr = [...github, "pr"] as const;
const publishers: readonly PublisherPattern[] = [
  { slots: pr, pr: "numberless" },
  { slots: [...pr, digits], pr: "numbered" },
  { slots: [...pr, digits, oneOf("checks", "comment", "review", "mention")], pr: "numbered" },
  { slots: [...pr, mergeNumber, "merge_state"], pr: "numbered" },
  { slots: [...github, "issue", digits] },
  { slots: [...github, "issue", digits, oneOf("comment", "sub_issue", "mention")] },
  { slots: [...github, oneOf("mention", "merge_group", "repository")] },
  { slots: [...github, "push", oneOf("branch", "tag"), segment] },
  { slots: [...github, "job", digits, "completed"] },
  { slots: [...github, "workflow", segment, segment] },
  { slots: [...github, "default_branch", "workflow", segment, segment, segment] },
  {
    slots: [
      "github",
      "unknown",
      "unknown",
      oneOf("installation", "installation_repositories", "github_app_authorization"),
    ],
  },
  { slots: [...github, "ci", "pull_request", oneOf("enqueued", "dequeued")], pr: "numberless" },
  {
    slots: [
      ...github,
      "ci",
      oneOf("workflow_job", "workflow_run", "check_run", "check_suite", "merge_group", "status"),
      segment,
    ],
  },
  {
    slots: [
      ...github,
      "stream",
      streamNumber,
      oneOf(
        "merge_conflict",
        "head_changed",
        "state_changed",
        "review_submitted",
        "check_suite_status_changed",
        "read",
        "unwatched"
      ),
    ],
    pr: "numbered",
  },
  ...dispatchIssueEvents.flatMap((event) => issuePatterns(event)),
  ...issuePatterns("workflow.report.accepted", Date.parse("2026-12-27T09:16:18Z")),
  ...dispatchDocumentEvents.map((event) => ({
    slots: ["dispatch", "document", projectKey, artifactSlug, ...event.split(".")],
  })),
  { slots: ["dispatch", "record", projectKey, issueKey, oneOf("step", "plan"), "recorded"] },
  ...dispatchProjectEvents.map((event) => ({
    slots: ["dispatch", "project", projectKey, ...event.split(".")],
  })),
  { slots: ["agent", envoyProject, segment] },
  { slots: ["agent", segment] },
  { slots: ["role", envoyProject, roleToken] },
  { slots: ["role", roleToken] },
  { slots: ["team", segment], tail: segment },
  { slots: ["legion", segment, oneOf("controller", "wake", "state", "worker")] },
  { slots: ["legion", segment, "mergebot", "run", segment] },
  { slots: ["legion", "wake"] },
  { slots: ["slack", segment, segment, oneOf("message", "mention")] },
  { slots: ["slack", segment, segment, "thread", segment, oneOf("message", "mention")] },
  { slots: ["ghostwispr", segment, "transcript"] },
  { slots: ["ghostwispr", segment, "summary", "ready"] },
  { slots: ["ghostwispr", segment, "session", "ended"] },
  { slots: ["whatsapp", segment, segment, segment] },
  { slots: ["whatsapp", segment, segment, "whatsapp", "net", segment] },
  { slots: ["whatsapp", segment, whatsappGroup, "us", "message"] },
];
const publisherPatterns: readonly PublisherPattern[] = [
  ...publishers.map((row) => ({ ...row, slots: ["notifications", ...row.slots] })),
  ...publishers.map(({ slots, tail, since }) => ({
    slots: ["notifications", "envoy", "exceptions", "notifications", ...slots],
    tail,
    since,
  })),
];

function intersectsPublisher(tokens: readonly string[], row: PublisherPattern): boolean {
  const prefixLength = tokens.at(-1) === ">" ? tokens.length - 1 : tokens.length;
  const trailing = prefixLength !== tokens.length;
  const length = trailing ? Math.max(row.slots.length, tokens.length) : tokens.length;
  if (length < row.slots.length || (length > row.slots.length && row.tail === undefined))
    return false;
  let bytes = length - 1;
  for (let index = 0; index < length; index++) {
    const slot = row.slots[index] ?? row.tail;
    const token = index < prefixLength ? tokens[index] : "*";
    if (slot === undefined || token === undefined) return false;
    if (token === "*") {
      bytes += typeof slot === "string" ? Buffer.byteLength(slot) : slot.minBytes;
    } else {
      if (typeof slot === "string" ? token !== slot : !slot.accepts(token)) return false;
      bytes += Buffer.byteLength(token);
    }
  }
  return bytes <= maxSubjectBytes;
}

type EnvoyFilter = number | "absent" | "corrupt" | "dispatch" | "agent" | undefined;

function envoyFilter(raw: string, repository: string, at: number | undefined): EnvoyFilter {
  const wire = wireFilter(raw);
  const tokens = wire.split(".");
  if (
    /[ \t\r\n]/.test(wire) ||
    Buffer.byteLength(wire) > maxSubjectBytes ||
    tokens.includes("") ||
    tokens.slice(0, -1).includes(">")
  )
    return "corrupt";
  const matched = publisherPatterns.filter(
    (row) =>
      (row.since === undefined || (at !== undefined && row.since <= at)) &&
      intersectsPublisher(tokens, row)
  );
  if (matched.length === 0) return undefined;
  if (matched.every((row) => row.dispatchIssue)) return "dispatch";
  if (matched.some((row) => row.pr === undefined)) return "agent";

  const [, , owner, name, , number] = tokens;
  const exact = Number(number);
  const [assignedOwner, assignedName, extra] = repository.split("/");
  return owner !== undefined &&
    name !== undefined &&
    owner !== "*" &&
    name !== "*" &&
    !owner.includes("_") &&
    !name.includes("_") &&
    owner === assignedOwner &&
    name === assignedName &&
    extra === undefined &&
    number !== undefined &&
    /^[1-9][0-9]*$/.test(number) &&
    Number.isSafeInteger(exact) &&
    matched.every((row) => row.pr === "numbered")
    ? exact
    : "absent";
}

function unmatchedEnvoy(input: "intervals" | "envoyCalls", callId: string, raw: string): Source {
  return { input, key: JSON.stringify([callId, raw]), defect: "unrecognized" };
}

class Session {
  readonly next: boolean;
  readonly cuts: readonly Ns[];
  readonly orphans: readonly { fact: SetFact; defect: GapReason }[];
  private readonly factsBySpan = new Map<string, SetFact[]>();
  private readonly marks = new Map<number, SessionMessage[]>();
  private readonly edges = new Map<number, SessionMessage[]>();
  private readonly prTextPattern: RegExp;
  private readonly cutSpans: readonly CutSpan[];
  private readonly envoy: readonly (EnvoyCall | UnparsedCall)[];
  private readonly waits: readonly (DeclaredWait | UnparsedCall)[];
  private readonly prGaps = new Map<number, NonNullable<PullRequestFacts["stateGap"]>>();

  constructor(
    readonly input: SessionInput,
    readonly set: StateSet,
    readonly span: Span
  ) {
    const quote = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    this.prTextPattern = new RegExp(
      `${quote(input.repository)}#(\\d+)|\\b(?:PR|pull request)\\s*#?(\\d+)`,
      "gi"
    );
    this.next = set.classifier === r6Next;
    const orphans: { fact: SetFact; defect: GapReason }[] = [];
    if (this.next && set.facts !== null && !missing(set.facts)) {
      const states = new Map<string, string[]>();
      for (const interval of set.intervals) {
        const key = `${interval.from} ${interval.to}`;
        states.set(key, [...(states.get(key) ?? []), interval.state]);
      }
      for (const fact of set.facts) {
        const key = `${fact.from} ${fact.to}`;
        const on = fact.matched ? (states.get(key) ?? []) : [];
        if (fact.kind === "model_request_failed" ? on.includes("model") : on.length > 0) {
          this.factsBySpan.set(key, [...(this.factsBySpan.get(key) ?? []), fact]);
        } else {
          const text = !fact.matched
            ? `a ${r6Next} fact ${fact.kind} has a span that no whole interval of its set has`
            : on.length === 0
              ? `a ${r6Next} fact ${fact.kind} is matched, but the read gave no counted interval with its span`
              : `a ${r6Next} fact ${fact.kind} is on a ${on.join(" and ")} interval, not on a model interval`;
          orphans.push({
            fact,
            defect: reason("facts", `${fact.kind} [${fact.from},${fact.to})`, "corrupt", text),
          });
        }
      }
    }
    this.orphans = orphans;
    for (const [read, byTime] of [
      [input.messages, this.marks],
      [input.edges, this.edges],
    ] as const)
      if (!missing(read))
        for (const message of read) {
          const at = byTime.get(message.at);
          if (at === undefined) byTime.set(message.at, [message]);
          else at.push(message);
        }
    this.envoy = [
      ...(missing(input.envoyCalls) ? [] : input.envoyCalls),
      ...input.unparsed.filter((call) => call.input === "envoyCalls"),
    ].sort(compareCalls);
    this.waits = [
      ...(missing(input.declaredWaits) ? [] : input.declaredWaits),
      ...input.unparsed.filter((call) => call.input === "declaredWaits"),
    ].sort(compareCalls);
    const resets = this.envoy.flatMap((call) =>
      "op" in call && call.outcome === "ok" && call.op === "unsubscribe" && call.topics === null
        ? [call.at]
        : []
    );
    this.cutSpans = input.cutCalls.map((call) => ({
      from: nsOfMs(call.at),
      to: endNs(resets.find((at) => at > call.at) ?? Infinity),
      note: { text: cutTexts[call.tool][0], cut: "call" },
      endNote: { text: cutTexts[call.tool][1], cut: "subscription" },
    }));
    if (!missing(input.pullRequests))
      for (const [pr, facts] of input.pullRequests) {
        const defect = prStateGap(pr, facts);
        if (defect !== null) this.prGaps.set(pr, defect);
      }
    this.cuts = this.changeTimes();
  }

  private changeTimes(): readonly Ns[] {
    const { lostIntervals, pullRequests, lastMessage, asks, legion, covered } = this.input;
    const times: Ns[] = [];
    const spanTimes = (span: Span) => times.push(startNs(span.from), endNs(span.to));
    if (!missing(lostIntervals)) for (const lost of lostIntervals) spanTimes(lost);
    if (!missing(asks))
      for (const ask of asks) {
        if ("at" in ask) times.push(nsOfMs(ask.at));
        else spanTimes(ask);
      }
    for (const call of this.envoy) times.push(nsOfMs(call.at));
    for (const call of this.waits) {
      times.push(nsOfMs(call.at));
      if ("wakeAtNs" in call) times.push(call.wakeAtNs);
    }
    for (const cut of this.cutSpans) times.push(cut.from, cut.to);
    if (!missing(pullRequests))
      for (const [pr, facts] of pullRequests) {
        for (const span of [...facts.queue, ...facts.active]) spanTimes(span);
        for (const attempt of facts.ci) {
          const from = nsOfMs(attempt.from);
          const to = attempt.to < attempt.from ? from + ciRunLimitNs : boundedAttemptEnd(attempt);
          times.push(from, to);
        }
        for (const at of facts.subscriptionCloses) times.push(nsOfMs(at));
        if (facts.mergedAt !== null) times.push(nsOfMs(facts.mergedAt));
        const defect = this.prGaps.get(pr);
        if (defect !== undefined) times.push(startNs(defect.at));
      }
    if (!missing(lastMessage) && lastMessage !== null) times.push(nsOfMs(lastMessage.at));
    if (legion !== null && !missing(legion)) {
      for (const event of [
        ...legion.lifecycle,
        ...legion.claims,
        ...legion.phases,
        ...legion.corrupt,
      ])
        times.push(nsOfMs(event.at));
      for (const span of legion.admissionWaiting) spanTimes(span);
      if (legion.admissionKnownFrom !== null) times.push(nsOfMs(legion.admissionKnownFrom));
      times.push(endNs(covered.admission.to));
    }
    return [...new Set(times)].sort(order);
  }

  private failedAt(at: number): boolean {
    return (this.marks.get(at) ?? []).some(
      (message) =>
        message.role === "assistant" &&
        message.kind === "error" &&
        !excepted.has(errorKind(message.text ?? ""))
    );
  }

  model(interval: StateInterval): NonNullable<Verdict> {
    if (this.next) {
      const facts = this.set.facts ?? { missing: "no facts were given" };
      if (missing(facts)) return unread("facts", facts, modelMembers);
      const failed = this.factsBySpan
        .get(`${interval.from} ${interval.to}`)
        ?.find((fact) => fact.kind === "model_request_failed");
      if (failed !== undefined)
        return cause(
          "failed_model_request",
          "fact",
          `fact ${failed.kind} ${failed.class} (${r6Next})`
        );
    } else {
      if (missing(this.input.messages))
        return unread("messages", this.input.messages, modelMembers);
      if (this.failedAt(interval.to))
        return cause("failed_model_request", "2", "ends at a failed request (R6 model)");
    }
    return cause("model_work", "L1", "level1 model_work");
  }

  private refusal(x: Ns): Verdict {
    const { lostIntervals } = this.input;
    if (missing(lostIntervals))
      return unread("lostIntervals", lostIntervals, ["refused_model_call"]);
    return lostIntervals.some((lost) => lost.causes.includes("refusal") && within(lost, x))
      ? cause("refused_model_call", "1", "lost refusal (session_lost_intervals_public)")
      : null;
  }

  private edgeCause(interval: StateInterval): Verdict {
    const exitRelevant = interval.state === "message_wait" || interval.state === "parked";
    const { messages } = this.input;
    if (missing(messages) && (!this.next || exitRelevant))
      return unread(
        "messages",
        messages,
        this.next ? ["idle"] : [...modelMembers, "idle", "interrupted_other"]
      );
    if (!this.next && this.failedAt(interval.to))
      return cause("failed_model_request", "2", "ends at a failed request");
    if (exitRelevant && (this.marks.get(interval.to) ?? []).some(processExit))
      return cause("idle", "4", "process exit until it runs again");
    return interval.state === "interrupted"
      ? cause("interrupted_other", "5", "R6 interrupted")
      : null;
  }

  private pullRequest(pr: number, x: Ns, rule: "6" | "7" | "8"): Verdict {
    const { pullRequests } = this.input;
    if (missing(pullRequests)) return unread("pullRequests", pullRequests, prMembers);
    const facts = pullRequests.get(pr);
    const key = prKey(pr);
    const stateAbsent = () =>
      gap(
        prMembers,
        reason("pullRequests", key, "absent", `no witnessed state of ${key} covers this time`)
      );
    if (facts === undefined) return stateAbsent();
    const disputed = this.prGaps.get(pr);
    if (disputed !== undefined && startNs(disputed.at) <= x) return gap(prMembers, disputed);
    if (facts.mergedAt !== null && nsOfMs(facts.mergedAt) <= x) return null;
    if (facts.queue.some((span) => within(span, x)))
      return cause("merge_queue_wait", rule, "pull request in merge queue");
    if (!facts.active.some((span) => within(span, x))) return stateAbsent();
    if (facts.ciMissing !== undefined) return unread("ciRuns", facts.ciMissing, ciMembers);
    if (facts.ci.some((attempt) => nsOfMs(attempt.from) <= x && x < boundedAttemptEnd(attempt)))
      return cause("ci_wait", rule, "pull request CI run");
    const corrupt = facts.ci.filter(
      (attempt) =>
        attempt.to < attempt.from &&
        nsOfMs(attempt.from) <= x &&
        x < nsOfMs(attempt.from) + ciRunLimitNs
    );
    if (corrupt.length > 0)
      return gap(
        ciMembers,
        ...corrupt.map((attempt) =>
          reason(
            "ciRuns",
            attempt.key ?? `${key} at ${attempt.from}`,
            "corrupt",
            `CI attempt for ${key} ends before it began`
          )
        )
      );
    return gap(
      ciMembers,
      reason("ciRuns", key, "absent", `no CI attempt or completeness witness covers ${key}`)
    );
  }

  private topic(key: string, x: Ns, rule: "6" | "7", filter: EnvoyFilter): Verdict {
    if (typeof filter === "number") return this.pullRequest(filter, x, rule);
    if (filter === "dispatch") return cause("agent_wait", rule, "Dispatch issue topic");
    if (filter === "agent") return cause("agent_wait", rule, "Envoy publisher topic");
    if (filter === undefined) return null;
    return gap(
      prMembers,
      reason(
        rule === "6" ? "intervals" : "envoyCalls",
        key,
        filter,
        filter === "absent"
          ? "the topic does not identify one pull request of the assigned repository"
          : rule === "6"
            ? "the recorded Envoy wait field contains an invalid topic"
            : "the recorded Envoy topic is invalid"
      )
    );
  }

  private namedPullRequests(text: string): Set<number> {
    const found = new Set<number>();
    for (const match of text.matchAll(this.prTextPattern)) found.add(Number(match[1] ?? match[2]));
    return found;
  }

  private command(target: WaitTarget, interval: StateInterval): Verdict {
    const { callClasses, jobs, covered, span } = this.input;
    let callId = target.callId;
    if (/^bg_\d+$/.test(target.target)) {
      const job = target.target;
      if (missing(jobs)) return unread("jobs", jobs, commandMembers);
      const at = nsOfMs(interval.from);
      const launch = stateAt(
        jobs.filter(
          (row): row is BackgroundJob =>
            "job" in row && row.job === job && within(covered.jobs, nsOfMs(row.at))
        ),
        at
      );
      const corrupt = jobs.flatMap((row) =>
        "undecodable" in row &&
        row.undecodable.at <= interval.from &&
        (launch === undefined || row.undecodable.at >= launch.at) &&
        within(covered.jobs, nsOfMs(row.undecodable.at))
          ? [
              reason(
                "jobs",
                row.undecodable.callId,
                "corrupt",
                `call ${row.undecodable.callId} has no readable job name`
              ),
            ]
          : []
      );
      if (corrupt.length > 0) return gap(commandMembers, ...corrupt);
      const startsLate = !missing(span) && covered.jobs.from > span.from;
      if (launch === undefined || startsLate || !within(covered.jobs, at))
        return gap(
          commandMembers,
          reason("jobs", job, "absent", `no covered launch of ${job} at the start of this wait`)
        );
      callId = launch.callId;
    }
    if (missing(callClasses)) return unread("callClasses", callClasses, commandMembers);
    if (covered.callClasses?.has(callId) === false)
      return gap(
        commandMembers,
        reason("callClasses", callId, "unread", `the call class read did not request ${callId}`)
      );
    const cls = callClasses.get(callId);
    if (cls === undefined)
      return gap(
        commandMembers,
        reason("callClasses", callId, "absent", `the call class read holds no call ${callId}`)
      );
    return cause(cls === "lean build" ? "build_wait" : "command_wait", "6", `command class ${cls}`);
  }

  private target(
    kind: string | undefined,
    interval: StateInterval,
    x: Ns,
    unmatched: Source[]
  ): Verdict {
    if (kind === undefined) return null;
    const targets = interval.targets.filter((target) => target.kind === kind);
    if (kind === "envoy")
      return strongest(
        targets.flatMap(({ target, callId }) => {
          const at = this.input.callStarts?.get(callId);
          const topics = target.split(" ").map((raw) => ({
            raw,
            filter: envoyFilter(raw, this.input.repository, at),
          }));
          if (topics.some(({ filter }) => filter === "corrupt"))
            return [this.topic(target, x, "6", "corrupt")];
          return topics.map(({ raw, filter }) => {
            if (filter === undefined) unmatched.push(unmatchedEnvoy("intervals", callId, raw));
            return this.topic(raw, x, "6", filter);
          });
        })
      );
    if (kind === "command") {
      if (this.next) return cause("command_wait", "6", `command (${r6Next} classes builds)`);
      if (targets.length === 0)
        return gap(
          commandMembers,
          reason("callClasses", "target", "absent", "the command wait has no target call")
        );
      return strongest(targets.map((target) => this.command(target, interval)));
    }
    const member = Object.hasOwn(kindMember, kind) ? kindMember[kind] : undefined;
    return member === undefined ? null : cause(member, "6", `wait target ${kind}`);
  }

  private subscription(x: Ns, notes: SliceNote[], unmatched: Source[]): Verdict {
    const { envoyCalls, pullRequests } = this.input;
    if (missing(envoyCalls)) return unread("envoyCalls", envoyCalls, prMembers);
    const live = new Map<string, TopicState[]>();
    const wildcard: GapReason[] = [];
    for (const call of this.envoy) {
      if (nsOfMs(call.at) > x) break;
      if (!("op" in call)) {
        const doubt = callDoubt(call);
        wildcard.push(doubt);
        for (const states of live.values())
          for (const state of states) state.doubts = [...state.doubts, doubt];
      } else if (call.outcome === "ok") {
        if (call.op === "subscribe") {
          for (const raw of call.topics ?? [])
            live.set(wireFilter(raw), [
              {
                since: call.at,
                callId: call.callId,
                raw,
                filter: envoyFilter(raw, this.input.repository, call.at),
                doubts: [],
              },
            ]);
        } else if (call.topics !== null)
          for (const raw of call.topics) live.delete(wireFilter(raw));
        else {
          live.clear();
          wildcard.length = 0;
        }
      } else {
        const doubt = outcomeDoubt("envoyCalls", call.callId);
        if (call.op === "subscribe")
          for (const raw of call.topics ?? []) {
            const key = wireFilter(raw);
            const states = live.get(key) ?? [];
            const state = states.at(-1);
            const filter = envoyFilter(raw, this.input.repository, call.at);
            const attempt = { since: call.at, callId: call.callId, raw, filter, doubts: [doubt] };
            if (state === undefined || (state.filter === undefined && filter !== undefined)) {
              live.set(key, [attempt]);
            } else if (
              typeof filter === "number" &&
              !missing(pullRequests) &&
              pullRequests
                .get(filter)
                ?.subscriptionCloses.some((at) => state.since < at && at <= call.at)
            ) {
              // The retry can be live after the close even when the earlier attempt is no longer live.
              states.push(attempt);
            } else if (state.doubts.length !== 0) state.doubts = [...state.doubts, doubt];
          }
        else
          for (const key of call.topics?.map(wireFilter) ?? live.keys()) {
            for (const state of live.get(key) ?? []) state.doubts = [...state.doubts, doubt];
          }
      }
    }
    const latest = new Map<number, number>();
    const filters = [...live.values()].flatMap((states) =>
      states.map((state) => ({ state, pr: state.filter }))
    );
    for (const { state, pr } of filters) {
      if (typeof pr === "number" && state.doubts.length === 0)
        latest.set(pr, Math.max(latest.get(pr) ?? -Infinity, state.since));
    }
    for (const call of this.waits) {
      if (nsOfMs(call.at) > x) break;
      if ("wakeAtNs" in call && call.outcome === "ok")
        for (const pr of this.namedPullRequests(call.text))
          latest.set(pr, Math.max(latest.get(pr) ?? -Infinity, call.at));
    }
    const activeCuts = this.cutSpans.filter((cut) => cut.from <= x && x < cut.to);
    for (const cut of activeCuts) notes.push(cut.note);
    const found: { verdict: Verdict; since: number }[] = [];
    for (const { state, pr } of filters) {
      if (pr === undefined) {
        unmatched.push(unmatchedEnvoy("envoyCalls", state.callId, state.raw));
        continue;
      }
      const facts =
        typeof pr !== "number" || missing(pullRequests) ? undefined : pullRequests.get(pr);
      const doubts = [...state.doubts];
      if (typeof pr === "number" && facts !== undefined) {
        const renewed = Math.max(state.since, latest.get(pr) ?? -Infinity);
        if (facts.subscriptionCloses.some((at) => at > renewed && nsOfMs(at) <= x)) continue;
        const occurrences = [...facts.subscriptionCloses].sort(order);
        let seen = 0;
        for (const receipt of [...facts.closeReceipts].sort(order)) {
          const at = occurrences[seen];
          if (at !== undefined && at <= receipt) seen++;
          else if (receipt > renewed) {
            doubts.push(
              reason(
                "pullRequests",
                prKey(pr),
                "absent",
                `no close occurrence establishes the order of renewal and the close receipt for ${prKey(pr)}`
              )
            );
            break;
          }
        }
      }
      const verdict = this.topic(state.raw, x, "7", pr);
      found.push({
        verdict: doubts.length === 0 ? verdict : either(verdict, null, doubts),
        since: state.since,
      });
    }
    if (wildcard.length > 0) found.push({ verdict: gap(prMembers, ...wildcard), since: -Infinity });
    const best = strongest(found.map(({ verdict }) => verdict));
    if (best !== null && "cause" in best)
      for (const cut of activeCuts) {
        const kept = strongest(
          found
            .filter(({ since }) => since !== -Infinity && nsOfMs(since) > cut.from)
            .map(({ verdict }) => verdict)
        );
        if (kept === null || !("cause" in kept) || kept.cause.member !== best.cause.member)
          notes.push(cut.endNote);
      }
    return best;
  }

  private declared(x: Ns): Verdict {
    const { declaredWaits } = this.input;
    if (missing(declaredWaits)) return unread("declaredWaits", declaredWaits, prMembers);
    let verdict: Verdict = null;
    for (const call of this.waits) {
      if (nsOfMs(call.at) > x) break;
      if (!("wakeAtNs" in call)) {
        verdict = either(gap(prMembers, callDoubt(call)), verdict, []);
        continue;
      }
      if (call.wakeAtNs <= x) {
        if (call.outcome === "ok") verdict = null;
        continue;
      }
      const prs = this.namedPullRequests(call.text);
      const applied =
        prs.size === 0
          ? cause("agent_wait", "8", "declared wait")
          : strongest([...prs].map((pr) => this.pullRequest(pr, x, "8")));
      verdict =
        call.outcome === "ok"
          ? applied
          : either(applied, verdict, [outcomeDoubt("declaredWaits", call.callId)]);
    }
    return verdict;
  }

  private legionCause(x: Ns): Verdict {
    const { kind, legion, covered } = this.input;
    if (kind !== "worker") return null;
    if (legion === null)
      return unread(
        "legion",
        { missing: "no Legion records were given for this worker" },
        legionMembers
      );
    if (missing(legion)) return unread("legion", legion, legionMembers);
    if (!legion.lifecycle.some((event) => event.kind === "launch"))
      return gap(legionMembers, reason("legion", "launch", "absent", "no worker launch was read"));
    if (stateAt(legion.lifecycle, x)?.kind === "end")
      return cause("idle", "9", "worker between Legion's end and launch");
    if (legion.stateReadMissing !== undefined)
      return unread("legion", legion.stateReadMissing, legionMembers);
    const architect = legion.role === "architect";
    const phase = stateAt(legion.phases, x);
    const claim = stateAt(
      legion.claims.filter((claim) => claim.role === legion.role),
      x
    );
    if (legion.stateMissing === true)
      return gap(
        architect ? ["agent_wait"] : ["idle"],
        reason("legion", legion.issue, "absent", "no issue state change was read")
      );
    const corrupt = legion.corrupt.filter(
      (event) =>
        nsOfMs(event.at) <= x &&
        (architect ||
          claim === undefined ||
          phase === undefined ||
          claim.at <= event.at ||
          phase.at <= event.at)
    );
    if (corrupt.length > 0)
      return gap(
        architect ? ["agent_wait"] : ["idle"],
        ...corrupt.map((event) => {
          const key = `Legion state event at ${event.at} seq ${event.seq}`;
          return reason("legion", key, "corrupt", `${key} could not be decoded`);
        })
      );
    const own = Object.hasOwn(phaseOfRole, legion.role) ? phaseOfRole[legion.role] : undefined;
    if (!architect && claim?.claim === "idle" && phase !== undefined && phase.phase !== own)
      return cause("idle", "10", "phase worker idle in another role's phase");
    if (architect && claim?.claim === "idle") {
      const roles = new Set(legion.claims.map(({ role }) => role));
      roles.delete("architect");
      for (const role of roles)
        if (
          stateAt(
            legion.claims.filter((c) => c.role === role),
            x
          )?.claim === "working"
        )
          return cause("agent_wait", "11", "architect idle while another role works");
    }
    if (legion.admissionMissing !== undefined)
      return unread("admission", legion.admissionMissing, legionMembers);
    if (
      legion.admissionKnownFrom === null ||
      nsOfMs(legion.admissionKnownFrom) > x ||
      x >= endNs(covered.admission.to)
    )
      return gap(
        ["agent_wait"],
        reason("admission", "admission", "absent", "no admission snapshot covers this time")
      );
    return legion.admissionWaiting.some((span) => within(span, x))
      ? cause("agent_wait", "11", "issue in the admission line")
      : null;
  }

  private subagentIdle(interval: StateInterval): Verdict {
    if (this.input.kind !== "subagent") return null;
    const { edges } = this.input;
    if (missing(edges)) return unread("edges", edges, ["idle"]);
    if (edges.length === 0)
      return gap(
        ["idle"],
        reason("edges", "edges", "absent", "no subagent message edges were read")
      );
    const answered = this.edges
      .get(interval.from)
      ?.some((message) => message.role === "assistant" && message.kind === "assistant");
    const parent = this.edges.get(interval.to)?.some((message) => parentRoles.has(message.role));
    return answered && parent
      ? cause("idle", "12", "subagent after its answer until its parent writes")
      : null;
  }

  private answeredOutside(x: Ns, afterLast: boolean): Verdict {
    const { kind, lastMessage } = this.input;
    if (kind !== "subagent" || !afterLast) return null;
    if (missing(lastMessage)) return unread("lastMessage", lastMessage, ["idle"]);
    if (lastMessage === null)
      return gap(
        ["idle"],
        reason("lastMessage", "last message", "absent", "no last message of this subagent was read")
      );
    return lastMessage.role === "assistant" &&
      lastMessage.kind === "assistant" &&
      nsOfMs(lastMessage.at) <= x
      ? cause("idle", "12", "subagent after its own last answer (outside)")
      : null;
  }

  private openAsk(x: Ns): Verdict {
    const { asks } = this.input;
    if (missing(asks)) return unread("asks", asks, ["person_wait"]);
    const gaps: GapReason[] = [];
    let open = false;
    for (const ask of asks) {
      if (!("at" in ask)) {
        if (within(ask, x)) open = true;
      } else if (nsOfMs(ask.at) <= x) {
        const text = ask.defect === "absent" ? "no close row" : "conflicting close rows";
        gaps.push(reason("asks", ask.askId, ask.defect, `ask ${ask.askId} has ${text}`));
      }
    }
    if (gaps.length > 0) return gap(["person_wait"], ...gaps);
    return open ? cause("person_wait", "13", "the session's own Dispatch ask is open") : null;
  }

  decide(
    x: Ns,
    place: Place,
    kind?: string
  ): { verdict: NonNullable<Verdict>; notes: readonly SliceNote[] } {
    const notes: SliceNote[] = [];
    const unmatched: Source[] = [];
    const direct =
      "interval" in place
        ? (this.refusal(x) ??
          this.edgeCause(place.interval) ??
          this.target(kind, place.interval, x, unmatched))
        : null;
    const verdict =
      direct ??
      this.subscription(x, notes, unmatched) ??
      this.declared(x) ??
      this.legionCause(x) ??
      ("interval" in place
        ? this.subagentIdle(place.interval)
        : this.answeredOutside(x, place.afterLast)) ??
      this.openAsk(x) ??
      fallback(this.fallbackSource(place), unmatched);
    if ("gap" in verdict) return { verdict, notes: [] };
    const member = verdict.cause.member;
    return {
      verdict,
      notes: [
        ...new Map(
          notes
            .filter((note) =>
              note.cut === "call"
                ? member === "idle" || member === "cause_unknown"
                : prMembers.some((item) => item === member)
            )
            .map((note) => [note.text, note])
        ).values(),
      ].sort((a, b) => order(a.text, b.text)),
    };
  }

  private fallbackSource(place: Place): Source {
    if ("interval" in place) {
      const { state, from, to } = place.interval;
      return { input: "intervals", key: `${state} [${from},${to})`, defect: "absent" };
    }
    const { classified, classifier } = this.set;
    if (classified === undefined) {
      const { from, to } = this.span;
      return { input: "span", key: `[${from},${to})`, defect: "absent" };
    }
    const bounds = classified === null ? "bounds absent" : `[${classified.from},${classified.to})`;
    return { input: "set", key: `${classifier} coverage ${bounds}`, defect: "absent" };
  }
}

function same<T>(
  a: readonly T[],
  b: readonly T[],
  equal: (a: T, b: T) => boolean = Object.is
): boolean {
  if (a.length !== b.length) return false;
  const right = b.values();
  return a.every((value) => {
    const next = right.next();
    return !next.done && equal(value, next.value);
  });
}

function appendSlice(out: ExactSlice[], slice: ExactSlice) {
  const last = out.at(-1);
  if (
    last !== undefined &&
    last.endNs === slice.startNs &&
    last.member === slice.member &&
    last.group === slice.group &&
    last.ruleId === slice.ruleId &&
    last.rule === slice.rule &&
    last.reason === slice.reason &&
    same(last.sources, slice.sources, (a, b) => sourceOrder(a, b) === 0) &&
    same(last.unknownMembers, slice.unknownMembers) &&
    same(last.unknownGroups, slice.unknownGroups) &&
    same(last.notes, slice.notes, (a, b) => a.cut === b.cut && a.text === b.text) &&
    same(last.openClasses, slice.openClasses)
  )
    last.endNs = slice.endNs;
  else out.push(slice);
}

function makeSlice(
  startNs: Ns,
  endNs: Ns,
  group: Group,
  verdict: NonNullable<Verdict>,
  notes: readonly SliceNote[] = []
): ExactSlice {
  const extent = { startNs, endNs, group, unknownGroups: [], notes, openClasses: [] };
  if ("cause" in verdict)
    return {
      ...extent,
      ...verdict.cause,
      reason: verdict.cause.rule,
      sources: verdict.cause.sources ?? [],
      unknownMembers: [],
    };
  const detail = evidence(verdict.reasons);
  return {
    ...extent,
    ...detail,
    member: "cause_unknown",
    ruleId: "gap",
    rule: detail.reason,
    unknownMembers: verdict.gap.members,
  };
}

function sortedUnique<T extends string>(items: readonly T[]): T[] {
  return [...new Set(items)].sort(order);
}

function intervalGroup(interval: StateInterval): Group {
  const { stateToPart } = workTimeClassification;
  const part = Object.hasOwn(stateToPart, interval.state) ? stateToPart[interval.state] : undefined;
  switch (part) {
    case "work":
    case "waiting":
    case "stalled":
    case "interrupted":
      return part;
    default:
      return "unknown";
  }
}

function waitKinds(interval: StateInterval): (string | undefined)[] {
  if (interval.state === "interrupted") return [undefined];
  const kinds = [...new Set(interval.targets.map(({ kind }) => kind))];
  if (kinds.length > 0) return kinds;
  return [!["", "unknown", "multiple"].includes(interval.waitKind) ? interval.waitKind : undefined];
}

function upperBound(points: readonly Ns[], at: Ns): number {
  let lo = 0;
  let hi = points.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    const point = points[mid];
    if (point !== undefined && point <= at) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}

function pieces(from: Ns, to: Ns, cuts: readonly Ns[], emit: (from: Ns, to: Ns) => void) {
  for (let index = upperBound(cuts, from); from < to; index++) {
    const end = earlier(cuts[index] ?? to, to);
    emit(from, end);
    from = end;
  }
}

function intervalSlices(session: Session, interval: StateInterval): ExactSlice[] {
  const from = startNs(interval.from);
  const to = endNs(interval.to);
  if (to <= from) return [];
  const group = intervalGroup(interval);
  if (group === "unknown") {
    const text = `R6 state ${JSON.stringify(interval.state)} is not one the module knows`;
    const slice = makeSlice(from, to, group, cause("unknown", "L1-unknown", text));
    return [
      { ...slice, sources: [reason("intervals", interval.state, "unrecognized", text).source] },
    ];
  }
  if (interval.state === "model") return [makeSlice(from, to, group, session.model(interval))];
  const member = passThrough[interval.state];
  if (member !== undefined)
    return [makeSlice(from, to, group, cause(member, "L1", `level1 ${member}`))];
  const slices: ExactSlice[] = [];
  const kinds = waitKinds(interval);
  const length = to - from;
  const count = BigInt(kinds.length);
  let a = from;
  for (const [index, kind] of kinds.entries()) {
    const b = from + floorDiv(BigInt(index + 1) * length + count - 1n, count);
    pieces(a, b, session.cuts, (lo, hi) => {
      const { verdict, notes } = session.decide(lo, { interval }, kind);
      appendSlice(slices, makeSlice(lo, hi, group, verdict, notes));
    });
    a = b;
  }
  return slices;
}

type CountedPiece = { interval: StateInterval; slice: ExactSlice };

function conflict(from: Ns, to: Ns, active: readonly CountedPiece[]): ExactSlice {
  const names = active
    .toSorted((a, b) => compareIntervals(a.interval, b.interval))
    .map(({ interval }) => `${interval.state} [${interval.from},${interval.to})`);
  const key = names.join(" and ");
  const detail = reason("intervals", key, "conflict", `R6 intervals ${key} overlap`);
  const members = active.flatMap(({ slice }) =>
    slice.member === "cause_unknown"
      ? slice.unknownMembers
      : [slice.member, ...slice.unknownMembers]
  );
  return {
    ...makeSlice(from, to, "waiting", cause("cause_unknown", "conflict", detail.reason)),
    sources: [detail.source],
    unknownMembers: sortedUnique(members),
    unknownGroups: sortedUnique(["waiting", ...active.map(({ slice }) => slice.group)]),
  };
}

function compareIntervals(a: StateInterval, b: StateInterval): number {
  return a.from - b.from || a.to - b.to || order(a.state, b.state);
}

function countedSlices(
  session: Session,
  intervals: readonly StateInterval[],
  bounds: ExactWindow
): ExactSlice[] {
  const edges: { at: Ns; step: "enter" | "leave"; piece: CountedPiece }[] = [];
  for (const interval of intervals) {
    if (startNs(interval.from) >= bounds.toNs || endNs(interval.to) <= bounds.fromNs) continue;
    for (const slice of intervalSlices(session, interval)) {
      const lo = later(slice.startNs, bounds.fromNs);
      const hi = earlier(slice.endNs, bounds.toNs);
      if (lo >= hi) continue;
      const piece = { interval, slice };
      edges.push({ at: lo, step: "enter", piece }, { at: hi, step: "leave", piece });
    }
  }
  edges.sort((a, b) => order(a.at, b.at));
  const active = new Set<CountedPiece>();
  const out: ExactSlice[] = [];
  let index = 0;
  let edge = edges[index];
  while (edge !== undefined) {
    const from = edge.at;
    while (edge !== undefined && edge.at === from) {
      if (edge.step === "enter") active.add(edge.piece);
      else active.delete(edge.piece);
      edge = edges[++index];
    }
    if (edge === undefined || active.size === 0) continue;
    const to = edge.at;
    const only = active.size === 1 ? active.values().next().value : undefined;
    appendSlice(
      out,
      only === undefined
        ? conflict(from, to, [...active])
        : { ...only.slice, startNs: from, endNs: to }
    );
  }
  return out;
}

function outsideSlices(
  session: Session,
  span: Span,
  set: StateSet,
  window: ExactWindow
): ExactSlice[] {
  const out: ExactSlice[] = [];
  const last = endNs(set.classified?.to ?? Infinity);
  const first = startNs(set.classified?.from ?? -Infinity);
  const lower = floorMs(window.fromNs);
  const upper = ceilMs(window.toNs);
  const coverage = set.classified ?? undefined;
  for (const gap of outsideIntervals(span, set.intervals, coverage, lower, upper)) {
    const lo = gap.from === lower ? window.fromNs : startNs(gap.from);
    const hi = gap.to === upper ? window.toNs : endNs(gap.to);
    const bounds = [...new Set([lo, hi, first, last].filter((x) => lo <= x && x <= hi))].sort(
      order
    );
    let from = lo;
    for (const to of bounds) {
      if (to <= from) continue;
      const residual =
        coverage === undefined ? gap.state === "residual_gap" : first <= from && from < last;
      if (residual)
        appendSlice(
          out,
          makeSlice(
            from,
            to,
            "residual_gap",
            cause("residual_gap", "residual", "level1 residual_gap")
          )
        );
      else
        pieces(from, to, session.cuts, (a, b) => {
          const { verdict, notes } = session.decide(a, { afterLast: a >= last });
          appendSlice(out, makeSlice(a, b, "outside_classifier", verdict, notes));
        });
      from = to;
    }
  }
  return out;
}

function cutUnmatched(
  slices: readonly ExactSlice[],
  orphans: Session["orphans"]
): readonly ExactSlice[] {
  if (orphans.length === 0) return slices;
  const spans = orphans
    .filter(({ fact }) => fact.from < fact.to)
    .map(({ fact, defect }) => ({
      from: startNs(fact.from),
      to: endNs(fact.to),
      kind: fact.kind,
      defect,
    }));
  const cuts = [...new Set(spans.flatMap(({ from, to }) => [from, to]))].sort(order);
  const out: ExactSlice[] = [];
  for (const slice of slices)
    pieces(slice.startNs, slice.endNs, cuts, (startNs, endNs) => {
      const covering = spans.filter(({ from, to }) => from <= startNs && startNs < to);
      if (covering.length === 0 || slice.ruleId === "conflict") {
        appendSlice(out, { ...slice, startNs, endNs });
        return;
      }
      const kinds = sortedUnique(covering.map(({ kind }) => kind));
      const displaced = slice.member === "unknown" ? [] : [slice.member];
      const affected = kinds.flatMap((kind) => {
        const value = Object.hasOwn(factMember, kind) ? factMember[kind] : undefined;
        return value === undefined ? [] : [value];
      });
      const label = `unmatched fact ${kinds.join(", ")} (${r6Next})`;
      appendSlice(out, {
        ...makeSlice(startNs, endNs, slice.group, cause("unknown", "L1-unknown", label)),
        ...evidence([...sliceReasons(slice), ...covering.map(({ defect }) => defect)]),
        unknownMembers: sortedUnique([...slice.unknownMembers, ...displaced, ...affected]),
        unknownGroups: sortedUnique([
          ...slice.unknownGroups,
          ...(slice.member === slice.group ? [slice.group] : []),
        ]),
      });
    });
  return out;
}

function sliceReasons(slice: ExactSlice): InputReason[] {
  return slice.sources.map((source) => ({ source, reason: slice.reason }));
}

function withToolClasses(
  slices: readonly ExactSlice[],
  calls: readonly ToolCall[],
  window: ExactWindow
): { slices: ExactSlice[]; present: Set<string> } {
  const present = new Set<string>();
  const edges: { at: Ns; cls: string; step: number }[] = [];
  for (const row of calls) {
    const from = startNs(row.from);
    const to = endNs(row.to);
    if (from >= to || to <= window.fromNs || from >= window.toNs) continue;
    present.add(row.class);
    edges.push({ at: from, cls: row.class, step: 1 }, { at: to, cls: row.class, step: -1 });
  }
  edges.sort((a, b) => order(a.at, b.at));
  const out: ExactSlice[] = [];
  const open = new Map<string, number>();
  let index = 0;
  for (const slice of slices) {
    if (slice.member !== "tool_work") {
      appendSlice(out, slice);
      continue;
    }
    let at = slice.startNs;
    while (at < slice.endNs) {
      let edge = edges[index];
      while (edge !== undefined && edge.at <= at) {
        const count = (open.get(edge.cls) ?? 0) + edge.step;
        if (count === 0) open.delete(edge.cls);
        else open.set(edge.cls, count);
        edge = edges[++index];
      }
      const next = earlier(slice.endNs, edge?.at ?? slice.endNs);
      appendSlice(out, {
        ...slice,
        startNs: at,
        endNs: next,
        openClasses: [...open.keys()].sort(order),
      });
      at = next;
    }
  }
  return { slices: out, present };
}

function positionCount(rank: number, count: number, from: Ns, to: Ns): Ns {
  const offset = 1n + BigInt(rank);
  return floorDiv(to - offset, BigInt(count)) - floorDiv(from - offset, BigInt(count));
}

function addReasons<K>(byKey: Map<K, InputReason[]>, key: K, reasons: readonly InputReason[]) {
  const values = byKey.get(key);
  if (values === undefined) byKey.set(key, [...reasons]);
  else
    for (const item of reasons)
      if (
        !values.some(
          (value) => sourceOrder(value.source, item.source) === 0 && value.reason === item.reason
        )
      )
        values.push(item);
}

function zeros<K extends string>(keys: readonly K[]): Record<K, Ns> {
  return Object.fromEntries(keys.map((key) => [key, 0n])) as Record<K, Ns>;
}

function summarize(
  input: SessionInput,
  window: ExactWindow,
  pieces: readonly ExactSlice[],
  openNs: Ns | null,
  openUnknown: InputReason | null,
  splitUnknown: InputReason | null
): TimeSplit {
  const toolsUnknown = missing(input.toolCalls) ? readReason("toolCalls", input.toolCalls) : null;
  const { slices, present } = withToolClasses(
    pieces,
    missing(input.toolCalls) ? [] : input.toolCalls,
    window
  );
  const sumsNs = zeros(levelTwoMembers);
  const groupsNs = zeros(levelOneGroups);
  const memberReasons = new Map<Member, InputReason[]>();
  const groupReasons = new Map<Group, InputReason[]>();
  const unknown = new Map<string, TimeSplit["unknownTime"][number]>();
  const noted = new Map<Member, string[]>();
  const allocation = new Map<string, Ns>();
  let toolsWorkUnknown = toolsUnknown ?? splitUnknown;
  let cutCallNs = 0n;
  let cutSubscriptionWaitNs = 0n;
  for (const slice of slices) {
    const { member, group, startNs, endNs, sources, notes, openClasses } = slice;
    const length = endNs - startNs;
    sumsNs[member] += length;
    groupsNs[group] += length;
    const reasons = sliceReasons(slice);
    for (const key of slice.unknownMembers) addReasons(memberReasons, key, reasons);
    for (const key of slice.unknownGroups) addReasons(groupReasons, key, reasons);
    if (member === "unknown" || member === "cause_unknown") {
      const key = JSON.stringify([member, group, sources]);
      const row = unknown.get(key);
      if (row === undefined)
        unknown.set(key, { member, group, sources, reason: slice.reason, ns: length });
      else {
        row.ns += length;
        row.reason = sortedUnique([row.reason, slice.reason]).join("; ");
      }
    }
    if (notes.length > 0) {
      noted.set(
        member,
        sortedUnique([...(noted.get(member) ?? []), ...notes.map(({ text }) => text)])
      );
      if (notes.some(({ cut }) => cut === "call")) cutCallNs += length;
      if (notes.some(({ cut }) => cut === "subscription")) cutSubscriptionWaitNs += length;
    }
    if (slice.unknownMembers.includes("tool_work") && sources[0] !== undefined)
      toolsWorkUnknown ??= { reason: slice.reason, source: sources[0] };
    if (member !== "tool_work") continue;
    if (openClasses.length === 0)
      toolsWorkUnknown ??= reason(
        "toolCalls",
        msText(startNs),
        "absent",
        "tool work with no call open in the pipeline's records"
      );
    for (const [rank, name] of openClasses.entries())
      allocation.set(
        name,
        (allocation.get(name) ?? 0n) + positionCount(rank, openClasses.length, startNs, endNs)
      );
  }
  if (splitUnknown !== null) {
    for (const member of levelTwoMembers) addReasons(memberReasons, member, [splitUnknown]);
    for (const group of levelOneGroups) addReasons(groupReasons, group, [splitUnknown]);
  }
  const sums = Object.fromEntries(
    levelTwoMembers.map((member) => [member, msOfNs(sumsNs[member])])
  ) as TimeSplit["sums"];
  const groups = Object.fromEntries(
    levelOneGroups.map((group) => [group, msOfNs(groupsNs[group])])
  ) as TimeSplit["groups"];
  const values = Object.fromEntries(
    levelTwoMembers.map((member) => [member, memberReasons.has(member) ? null : sums[member]])
  ) as TimeSplit["values"];
  const unknownMembers = [...memberReasons]
    .sort(([a], [b]) => order(a, b))
    .map(([member, reasons]) => ({ member, ...evidence(reasons) }));
  const unknownGroups = [...groupReasons]
    .sort(([a], [b]) => order(a, b))
    .map(([group, reasons]) => ({ group, ...evidence(reasons) }));
  const unknownTime = [...unknown].sort(([a], [b]) => order(a, b)).map(([, row]) => row);
  return {
    slices: slices.map((slice) => ({
      ...slice,
      startMs: msOfNs(slice.startNs),
      endMs: msOfNs(slice.endNs),
    })),
    sumsNs,
    groupsNs,
    openNs,
    openUnknown,
    sums,
    groups,
    values,
    groupsUnknown: splitUnknown?.reason ?? null,
    openMs: openNs === null ? null : msOfNs(openNs),
    unknownMembers,
    unknownGroups,
    unknownTime,
    mayInclude: [...noted]
      .sort(([a], [b]) => order(a, b))
      .map(([member, texts]) => ({ member, reason: `may include ${texts.join("; ")}` })),
    cutCallNs,
    cutSubscriptionWaitNs,
    cutCallMs: msOfNs(cutCallNs),
    cutSubscriptionWaitMs: msOfNs(cutSubscriptionWaitNs),
    toolsUnknown,
    toolsWorkUnknown,
    tools: [...present].sort(order).map((name) => {
      const workNs = toolsWorkUnknown === null ? (allocation.get(name) ?? 0n) : null;
      return { class: name, workNs, workMs: workNs === null ? null : msOfNs(workNs) };
    }),
  };
}

/** Attributes the session's counted intervals and other time, then reports their intersection with the exact window. */
export function splitSession(input: SessionInput, window: ExactWindow): TimeSplit {
  const { span, set } = input;
  if (missing(span)) {
    const defect = readReason("span", span);
    return summarize(input, window, [], null, defect, defect);
  }
  let from: Ns;
  let to: Ns;
  try {
    from = startNs(span.from);
    to = endNs(span.to);
  } catch (error) {
    const defect = reason("span", "span", "corrupt", String(error));
    return summarize(input, window, [], null, defect, defect);
  }
  if (to < from) {
    const defect = reason("span", "span", "corrupt", "the transcript span ends before it starts");
    return summarize(input, window, [], null, defect, defect);
  }
  const bounds = { fromNs: later(from, window.fromNs), toNs: earlier(to, window.toNs) };
  const openNs = later(0n, bounds.toNs - bounds.fromNs);
  if (missing(set)) {
    const defect = readReason("set", set);
    const pieces =
      openNs === 0n
        ? []
        : [
            {
              ...makeSlice(
                bounds.fromNs,
                bounds.toNs,
                "waiting",
                gap(
                  levelTwoMembers.filter((member) => member !== "cause_unknown"),
                  defect
                )
              ),
              unknownGroups: [...levelOneGroups].sort(order),
            },
          ];
    return summarize(input, window, pieces, openNs, null, defect);
  }
  if (set.classifier !== r6Prior && set.classifier !== r6Next) {
    const defect = reason(
      "set",
      set.classifier,
      "unrecognized",
      `the module does not know R6 classifier ${set.classifier}`
    );
    const pieces =
      openNs === 0n
        ? []
        : [
            {
              ...makeSlice(
                bounds.fromNs,
                bounds.toNs,
                "unknown",
                cause("unknown", "L1-unknown", defect.reason)
              ),
              sources: [defect.source],
            },
          ];
    return summarize(input, window, pieces, openNs, null, defect);
  }
  if (openNs === 0n) return summarize(input, window, [], openNs, null, null);
  const session = new Session(input, set, span);
  const classified = countedSlices(session, set.intervals, bounds);
  const outside = outsideSlices(session, span, set, bounds);
  const pieces = [...classified, ...outside].sort((a, b) => order(a.startNs, b.startNs));
  return summarize(input, window, cutUnmatched(pieces, session.orphans), openNs, null, null);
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

function apiAnswer(split: TimeSplit) {
  const failedInModel = split.slices
    .filter((s) => s.group === "work" && s.member === "failed_model_request")
    .reduce((total, s) => total + s.endNs - s.startNs, 0n);
  const reasons = new Map(split.unknownMembers.map((u) => [u.member, u]));
  const groups = new Map(split.unknownGroups.map((u) => [u.group, u]));
  const failedEvidence = split.slices.flatMap((slice) =>
    (slice.group === "work" || slice.unknownGroups.includes("work")) &&
    slice.unknownMembers.includes("failed_model_request")
      ? sliceReasons(slice)
      : []
  );
  const failedUnknown =
    failedEvidence.length > 0
      ? evidence(failedEvidence)
      : split.groupsUnknown !== null
        ? reasons.get("failed_model_request")
        : undefined;
  const parts = {} as Record<ApiPart, number | null>;
  const unknown: (EvidenceReason & { part: ApiPart })[] = [];
  const put = (part: ApiPart, value: number, evidence: EvidenceReason | undefined) => {
    parts[part] = evidence === undefined ? value : null;
    if (evidence !== undefined)
      unknown.push({ part, reason: evidence.reason, sources: evidence.sources });
  };
  for (const part of apiParts)
    if ((levelOneGroups as readonly string[]).includes(part))
      put(part, msOfNs(split.groupsNs[part as Group]), groups.get(part as Group));
    else if (part === "failed_request_in_model") put(part, msOfNs(failedInModel), failedUnknown);
    else put(part, msOfNs(split.sumsNs[part as Member]), reasons.get(part as Member));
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
export function partsUnknownOf(split: TimeSplit): (EvidenceReason & { part: ApiPart })[] {
  return apiAnswer(split).unknown;
}

/**
 * The module's part of the API's `tools` items: `{class, work_ms}`, sorted by class. The API adds
 * `ms` and `starts` from the Experiment page's read (`toolHoursSql`), joined by class.
 */
export function toolsOf(split: TimeSplit): { class: string; work_ms: number | null }[] {
  return split.tools.map((t) => ({ class: t.class, work_ms: t.workMs }));
}
