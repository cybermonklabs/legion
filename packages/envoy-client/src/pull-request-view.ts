import {
  GITHUB_TOPIC_PREFIX,
  normalizeSubscriptionTopic,
  publicForm,
  sanitizeSubjectSegment,
  topicForms,
} from "@legion/contracts";
import { isSubjectToken } from "@legion/contracts/envoy-native";
import { parseFrameJSON } from "./frame-json";
import { shellQuote } from "./shell-quote";

export type ChecksResult = "passed" | "failed" | "incomplete" | "unknown";

export interface PullRequestLifecycle {
  readonly key: string;
  readonly at: number;
  readonly action: "closed" | "reopened";
  readonly eventId: string | undefined;
}

export type PullRequestView =
  | {
      readonly kind: "show";
      readonly lifecycle?: PullRequestLifecycle | undefined;
      readonly closeWhenShown?: (() => boolean) | undefined;
      readonly ended?: {
        readonly topics: readonly string[];
        readonly line: string;
        readonly topicsWhenShown: () => readonly string[] | undefined;
      };
    }
  | { readonly kind: "skip" }
  | {
      readonly kind: "short";
      readonly message: Readonly<Record<string, unknown>>;
      readonly confirm?: () => undefined;
      readonly shouldShow?: () => boolean;
      readonly discard?: () => void;
    };

export interface PullRequestEnvelope {
  readonly event_id?: string | undefined;
  readonly source: string;
  readonly topic?: string | undefined;
  readonly payload?: string | undefined;
  readonly payload_summary?: string | undefined;
  readonly issued_at?: number | undefined;
}

export interface PullRequestViewInput {
  readonly envelope: PullRequestEnvelope;
  readonly subject: string | undefined;
  readonly follows: readonly string[] | undefined;
  readonly askedFollows?: readonly string[] | undefined;
  readonly followsUnknown?: boolean | undefined;
  readonly memory: PullRequestMemory;
  readonly skipNothing: boolean;
}

interface Head {
  readonly sha: string;
  readonly at: number;
}

interface ShownResult {
  readonly result: ChecksResult;
  readonly failing: string;
}

interface LifecyclePosition {
  readonly at: number;
  readonly arrival: number;
}

interface LifecycleMemory {
  readonly events: Map<string, LifecyclePosition>;
  readonly reopened: Map<string, LifecyclePosition>;
  arrival: number;
}

export interface PullRequestMemory {
  readonly views: Map<string, PullRequestView>;
  readonly confirmedCards: Map<string, true>;
  readonly headEvents: Map<string, true>;
  readonly heads: Map<string, Head>;
  readonly replacedHeads: Map<string, number>;
  readonly lifecycle: LifecycleMemory;
  readonly shown: Map<string, ShownResult>;
  readonly offered: Map<string, Map<string, number>>;
  readonly supersededRuns: Map<string, Set<number>>;
  offerOrder: number;
}

const VIEWS_KEPT = 4096;
const PULL_REQUESTS_KEPT = 1024;
const SESSIONS_KEPT = 64;
const FAILING_CHECKS_SHOWN = 20;
const SUPERSEDED_RUNS_KEPT = 1024;
const SHOWN_ACTIONS: ReadonlySet<string> = new Set(["closed", "reopened", "dequeued"]);
const PULL_REQUEST_KINDS: ReadonlySet<string> = new Set(["pr", "pr_workflow", "stream"]);
const GITHUB_TOKENS = GITHUB_TOPIC_PREFIX.split(".").length - 1;
const NUMBER = /^[1-9][0-9]*$/;
const GROUPS = ["passed", "failed", "cancelled", "skipped", "running", "queued"] as const;
const DISPOSITIONS: ReadonlySet<string> = new Set(["current", "unresolved"]);

const sessionMemories = new Map<string, PullRequestMemory>();

export function createPullRequestMemory(): PullRequestMemory {
  return {
    views: new Map(),
    confirmedCards: new Map(),
    headEvents: new Map(),
    heads: new Map(),
    replacedHeads: new Map(),
    lifecycle: { reopened: new Map(), events: new Map(), arrival: 0 },
    shown: new Map(),
    offered: new Map(),
    supersededRuns: new Map(),
    offerOrder: 0,
  };
}

export function pullRequestMemoryOf(sessionID: string): PullRequestMemory {
  const known = sessionMemories.get(sessionID);
  if (known !== undefined) return known;
  const memory = createPullRequestMemory();
  remember(sessionMemories, sessionID, memory, SESSIONS_KEPT);
  return memory;
}

function remember<Value>(map: Map<string, Value>, key: string, value: Value, kept: number): void {
  map.delete(key);
  map.set(key, value);
  for (const oldest of map.keys()) {
    if (map.size <= kept) return;
    map.delete(oldest);
  }
}

interface PullRequestTopic {
  readonly name: string;
  readonly key: string;
  readonly owner: string;
  readonly repo: string;
  readonly kind: string;
  readonly number: string;
  readonly rest: readonly string[];
}

function pullRequestTopic(topic: string): PullRequestTopic | undefined {
  const name = normalizeSubscriptionTopic(topic);
  const publicName = publicForm(name);
  if (!publicName.startsWith(GITHUB_TOPIC_PREFIX)) return undefined;
  const [owner, repo, kind, number, ...rest] = publicName.split(".").slice(GITHUB_TOKENS);
  if (owner === undefined || repo === undefined || kind === undefined || number === undefined) {
    return undefined;
  }
  if (!PULL_REQUEST_KINDS.has(kind) || !NUMBER.test(number)) return undefined;
  if (!isSubjectToken(owner) || !isSubjectToken(repo)) return undefined;
  if (
    !rest.every(
      (token, index) =>
        isSubjectToken(token) || token === "*" || (token === ">" && index === rest.length - 1)
    )
  )
    return undefined;
  return { name, key: `${owner}.${repo}#${number}`, owner, repo, kind, number, rest };
}

export function namesPullRequestTopic(topic: string): boolean {
  return pullRequestTopic(topic) !== undefined;
}

export function pullRequestFollows(topic: string, follows: readonly string[]): readonly string[] {
  const at = pullRequestTopic(topic);
  if (at === undefined) return [];
  return follows.filter((follow) => pullRequestTopic(follow)?.key === at.key);
}

export function pullRequestFollowBase(topic: string): string | undefined {
  const at = pullRequestTopic(topic);
  if (at === undefined || at.rest.length === 0) return undefined;
  const suffix = [at.kind, at.number, ...at.rest].join(".");
  return `${topic.slice(0, -suffix.length)}pr.${at.number}`;
}

export function pullRequestLifecycleBase(topic: string): string | undefined {
  const name = normalizeSubscriptionTopic(topic);
  const base = name.endsWith(".>") ? name.slice(0, -2) : name;
  const parsed = pullRequestTopic(base);
  return parsed?.kind === "pr" && parsed.rest.length === 0 ? base : undefined;
}

function isObject(value: unknown): value is Readonly<Record<string, unknown>> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function readPayload(payload: string | undefined): Readonly<Record<string, unknown>> | undefined {
  if (payload === undefined) return undefined;
  try {
    const value: unknown = parseFrameJSON(payload);
    return isObject(value) ? value : undefined;
  } catch {
    return undefined;
  }
}

function lifecycleFromSummary(
  summary: string | undefined,
  at: PullRequestTopic
): Readonly<Record<string, unknown>> | undefined {
  const match = /^pr ([a-z_]+): ([^/\s]+)\/([^/#\s]+)#([1-9][0-9]*)(?:\s|$)/.exec(summary ?? "");
  if (match === null) return undefined;
  const [, action, owner, repo, number] = match;
  if (
    owner === undefined ||
    repo === undefined ||
    sanitizeSubjectSegment(owner) !== at.owner ||
    sanitizeSubjectSegment(repo) !== at.repo ||
    number !== at.number
  )
    return undefined;
  return { action: action === "merged" ? "closed" : action, repo: `${owner}/${repo}` };
}

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

type CheckGroup = (typeof GROUPS)[number];
type CheckDetail = {
  readonly name: string;
  readonly id: number;
  readonly group: CheckGroup;
  readonly disposition: string;
};

const STRING_RUN_FIELDS = [
  "status",
  "conclusion",
  "check_suite_id",
  "url",
  "workflow",
  "workflow_path",
  "workflow_run_id",
  "workflow_event",
] as const;

function readCheckDetails(details: unknown): readonly CheckDetail[] | undefined {
  if (!Array.isArray(details) || details.length === 0) return undefined;
  const runs: CheckDetail[] = [];
  const ids = new Set<number>();
  for (const detail of details) {
    if (!isObject(detail)) return undefined;
    const { name, id, group, disposition, app_id, run_attempt } = detail;
    const knownGroup = GROUPS.find((candidate) => candidate === group);
    if (
      typeof name !== "string" ||
      name === "" ||
      typeof id !== "number" ||
      !Number.isSafeInteger(id) ||
      id <= 0 ||
      ids.has(id) ||
      knownGroup === undefined ||
      typeof disposition !== "string" ||
      !DISPOSITIONS.has(disposition) ||
      STRING_RUN_FIELDS.some((key) => key in detail && typeof detail[key] !== "string") ||
      ("app_id" in detail && count(app_id) === undefined) ||
      ("run_attempt" in detail && !Number.isSafeInteger(run_attempt))
    )
      return undefined;
    ids.add(id);
    runs.push({ name, id, group: knownGroup, disposition });
  }
  return runs;
}

export function checksResult(details: unknown): ChecksResult {
  return resultOf(readCheckDetails(details));
}

function resultOf(details: readonly CheckDetail[] | undefined): ChecksResult {
  if (details === undefined) return "unknown";
  const groups = new Set<CheckGroup>();
  for (const detail of details) {
    if (detail.disposition === "unresolved") return "incomplete";
    groups.add(detail.group);
  }
  if (groups.has("failed") || groups.has("cancelled")) return "failed";
  if (groups.has("running") || groups.has("queued")) return "incomplete";
  return groups.has("passed") &&
    [...groups].every((group) => group === "passed" || group === "skipped")
    ? "passed"
    : "unknown";
}

type FailingCheck = Readonly<Record<string, unknown>> & { readonly name: string };

function failingChecks(value: unknown): readonly FailingCheck[] {
  if (!Array.isArray(value)) return [];
  return value.filter(
    (check: unknown): check is FailingCheck => isObject(check) && text(check["name"]) !== undefined
  );
}

function count(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : undefined;
}

function countsOf(payload: Readonly<Record<string, unknown>>): Readonly<Record<string, number>> {
  const runCounts = payload["run_counts"];
  return Object.fromEntries(
    [...GROUPS, "unresolved"].flatMap((group) => {
      const status = payload[group];
      const total = isObject(runCounts)
        ? count(runCounts[group])
        : isObject(status)
          ? count(status["count"])
          : undefined;
      return total === undefined ? [] : [[group, total]];
    })
  );
}

function resultFromCounts(counts: Readonly<Record<string, number>>): ChecksResult {
  const any = (...groups: string[]) => groups.some((group) => (counts[group] ?? 0) > 0);
  if (any("unresolved")) return "incomplete";
  if (any("failed", "cancelled")) return "failed";
  if (any("running", "queued")) return "incomplete";
  return any("passed") ? "passed" : "unknown";
}

function countsFromHeadline(summary: string | undefined): Readonly<Record<string, number>> {
  const line = /^checks settled on \S+#[1-9]\d* @ [0-9a-f]+: (.*)$/i.exec(summary ?? "")?.[1];
  const unresolved = /^incomplete, ([1-9]\d*) unresolved\b/.exec(line ?? "")?.[1];
  if (unresolved !== undefined) return { unresolved: Number(unresolved) };
  const runs = line?.split(";", 1)[0]?.replace(/ \(re-settled\)$/, "");
  const parts =
    /^(\d+) passed, (\d+) failed, (\d+) cancelled, (\d+) skipped(?:, (\d+) running)?(?:, (\d+) queued)?(.*)$/.exec(
      runs ?? ""
    );
  if (parts === null) return {};
  const [, passed, failed, cancelled, skipped, running, queued, tail] = parts;
  const counts = {
    passed: Number(passed),
    failed: Number(failed),
    cancelled: Number(cancelled),
    skipped: Number(skipped),
    running: Number(running ?? 0),
    queued: Number(queued ?? 0),
  };
  return tail === "" || resultFromCounts(counts) !== "passed" ? counts : { ...counts, passed: 0 };
}

function lifecycleView(
  payload: Readonly<Record<string, unknown>>,
  at: PullRequestTopic,
  { envelope, follows, askedFollows, followsUnknown, memory, skipNothing }: PullRequestViewInput,
  atTime: number
): PullRequestView {
  const action = text(payload["action"]);
  if (action !== "closed" && action !== "reopened") {
    return skipNothing || (action !== undefined && SHOWN_ACTIONS.has(action))
      ? { kind: "show" }
      : { kind: "skip" };
  }
  const id = text(envelope.event_id);
  const eventKey = id === undefined ? undefined : `${at.key}\n${id}`;
  const lifecycle = memory.lifecycle;
  const previous = eventKey === undefined ? undefined : lifecycle.events.get(eventKey);
  const position = previous ?? { at: atTime, arrival: ++lifecycle.arrival };
  const lifecycleEvent = { key: at.key, at: position.at, action, eventId: id } as const;
  if (eventKey !== undefined) remember(lifecycle.events, eventKey, position, VIEWS_KEPT);
  const later = (incoming: LifecyclePosition, last: LifecyclePosition): boolean =>
    incoming.at > last.at || (incoming.at === last.at && incoming.arrival > last.arrival);
  if (action === "reopened") {
    const previous = lifecycle.reopened.get(at.key);
    if (previous === undefined || later(position, previous))
      remember(lifecycle.reopened, at.key, position, PULL_REQUESTS_KEPT);
    return { kind: "show", lifecycle: lifecycleEvent };
  }
  const stillClosed = () => {
    const reopened = lifecycle.reopened.get(at.key);
    return reopened === undefined || position.at > reopened.at;
  };
  if (!stillClosed()) return { kind: "show", lifecycle: lifecycleEvent };
  const namesThis = (follow: string) => pullRequestTopic(follow)?.key === at.key;
  const ended = (follows ?? []).filter(namesThis);
  if (ended.length === 0) {
    return followsUnknown === true
      ? { kind: "show", lifecycle: lifecycleEvent, closeWhenShown: stillClosed }
      : { kind: "show", lifecycle: lifecycleEvent };
  }
  const requested = new Set(askedFollows?.map(normalizeSubscriptionTopic));
  const names = new Set(ended.map(normalizeSubscriptionTopic));
  const inferredBases = new Set([...names].map(pullRequestFollowBase));
  const again = [...names]
    .filter((topic) => !inferredBases.has(topic) || requested.has(topic))
    .map((topic) => `envoy_subscribe ${shellQuote(topic)}`);
  const pullRequest = `${text(payload["repo"]) ?? `${at.owner}/${at.repo}`}#${at.number}`;
  return {
    kind: "show",
    lifecycle: lifecycleEvent,
    ended: {
      topics: ended,
      topicsWhenShown: () => (stillClosed() ? ended : undefined),
      line: [
        `This session's follows of pull request ${pullRequest} end now.`,
        ...(again.length === 0 ? [] : ["To follow it again, run these commands."]),
        ...again,
      ].join("\n"),
    },
  };
}

function countsFromDetails(runs: readonly CheckDetail[]): Readonly<Record<string, number>> {
  const counts: Record<CheckGroup | "unresolved", number> = {
    passed: 0,
    failed: 0,
    cancelled: 0,
    skipped: 0,
    running: 0,
    queued: 0,
    unresolved: 0,
  };
  for (const run of runs) counts[run.disposition === "unresolved" ? "unresolved" : run.group]++;
  return counts;
}

function settlementView(
  payload: Readonly<Record<string, unknown>> | undefined,
  { name, key, owner, repo, number }: PullRequestTopic,
  { memory, envelope }: PullRequestViewInput,
  eventIdentity: string | undefined
): PullRequestView {
  const sha = text(payload?.["sha"]);
  const confirmEvent = () => {
    if (eventIdentity !== undefined)
      remember(memory.confirmedCards, eventIdentity, true, VIEWS_KEPT);
    return undefined;
  };
  const isCut =
    payload === undefined ||
    ["payload_omitted", "payload_truncated", "body_truncated"].some(
      (field) => payload[field] === true || payload[field] === "true"
    );
  const details = isCut ? undefined : readCheckDetails(payload["check_run_details"]);
  const fields = countsOf(payload ?? {});
  const fallback = isCut
    ? ([
        fields,
        countsOf({ ...payload, run_counts: undefined }),
        countsFromHeadline(envelope.payload_summary),
      ].find((counts) => resultFromCounts(counts) !== "unknown") ?? fields)
    : fields;
  const result = isCut ? resultFromCounts(fallback) : resultOf(details);
  const failingList = isCut ? [] : failingChecks(payload["failing_checks"]);
  const failing = JSON.stringify(failingList.map((check) => check.name).sort());
  const shownKey = sha === undefined || isCut ? undefined : `${key}@${sha}`;
  if (shownKey !== undefined) {
    const known = memory.supersededRuns.get(shownKey);
    if (details?.some(({ id }) => known?.has(id))) return { kind: "skip" };
    const retired = payload?.["superseded_run_ids"];
    if (Array.isArray(retired)) {
      const runs = known ?? new Set<number>();
      for (const id of retired) {
        if (typeof id === "number" && Number.isSafeInteger(id) && id > 0) runs.add(id);
      }
      for (const id of runs) {
        if (runs.size <= SUPERSEDED_RUNS_KEPT) break;
        runs.delete(id);
      }
      if (runs.size > 0) remember(memory.supersededRuns, shownKey, runs, PULL_REQUESTS_KEPT);
    }
  }
  const last = shownKey === undefined ? undefined : memory.shown.get(shownKey);
  const shown = { result, failing };
  const signature = `${result}:${failing}`;
  const offered = shownKey === undefined ? undefined : memory.offered.get(shownKey);
  const unchanged = last?.result === result && last.failing === failing;
  if (unchanged && (offered === undefined || [...offered.keys()].every((key) => key === signature)))
    return { kind: "skip" };
  let confirm: (() => undefined) | undefined;
  let shouldShow: (() => boolean) | undefined;
  let discard: (() => void) | undefined;
  if (shownKey !== undefined) {
    const order = ++memory.offerOrder;
    const pending = offered ?? new Map();
    pending.set(signature, order);
    remember(memory.offered, shownKey, pending, PULL_REQUESTS_KEPT);
    const headAtOffer = memory.heads.get(key)?.sha;
    discard = () => {
      if (pending.get(signature) === order) pending.delete(signature);
    };
    shouldShow = () => {
      const head = memory.heads.get(key)?.sha;
      const last = memory.shown.get(shownKey);
      const superseded = memory.supersededRuns.get(shownKey);
      const eligible =
        (eventIdentity === undefined || !memory.confirmedCards.has(eventIdentity)) &&
        (head === sha ||
          ((head === undefined || head === headAtOffer) && !memory.replacedHeads.has(shownKey))) &&
        !(last?.result === result && last.failing === failing) &&
        !details?.some(({ id }) => superseded?.has(id));
      if (!eligible) discard?.();
      return eligible;
    };
    let confirmed = false;
    confirm = () => {
      if (confirmed) return undefined;
      confirmed = true;
      for (const [signature, given] of pending) {
        if (given <= order) pending.delete(signature);
      }
      remember(memory.shown, shownKey, shown, PULL_REQUESTS_KEPT);
      return confirmEvent();
    };
  }
  if (shownKey === undefined && eventIdentity !== undefined) {
    confirm = confirmEvent;
    shouldShow = () => !memory.confirmedCards.has(eventIdentity);
  }
  const replaces = payload?.["superseded_settlement"] === "true";
  const shortList = failingList.slice(0, FAILING_CHECKS_SHOWN).map(({ name, url }) => ({
    name: name.length > 120 ? `${name.slice(0, 119)}…` : name,
    ...(typeof url === "string" && url.length <= 256 ? { url } : {}),
  }));
  return {
    kind: "short",
    ...(confirm === undefined ? {} : { confirm }),
    ...(shouldShow === undefined ? {} : { shouldShow }),
    ...(discard === undefined ? {} : { discard }),
    message: {
      repo: (text(payload?.["repo"]) ?? `${owner}/${repo}`).slice(0, 256),
      number,
      ...(sha === undefined ? {} : { sha: sha.slice(0, 64) }),
      result,
      counts: details === undefined ? fallback : countsFromDetails(details),
      ...(isCut
        ? { note: "The settlement text is incomplete. Read the pull request checks on GitHub." }
        : {}),
      ...(shortList.length === 0 ? {} : { failing_checks: shortList }),
      ...(failingList.length <= shortList.length
        ? {}
        : { failing_checks_omitted: failingList.length - shortList.length }),
      ...(replaces
        ? {
            replaces:
              last === undefined
                ? "an earlier result of this commit"
                : `the earlier result of this commit, ${last.result}`,
          }
        : {}),
      every_run: `to see each run of every settlement, envoy_subscribe ${name}`,
    },
  };
}

function learnHead(
  payload: Readonly<Record<string, unknown>>,
  key: string,
  issuedAt: number | undefined,
  memory: PullRequestMemory
): void {
  const at = issuedAt ?? 0;
  const sha = text(payload["head_sha"]);
  const before = payload["action"] === "synchronize" ? text(payload["before"]) : undefined;
  if (before !== undefined && before !== sha) {
    const beforeKey = `${key}@${before}`;
    remember(
      memory.replacedHeads,
      beforeKey,
      Math.max(at, memory.replacedHeads.get(beforeKey) ?? 0),
      PULL_REQUESTS_KEPT
    );
  }
  if (sha === undefined) return;
  const seenKey = `${key}@${sha}`;
  const known = memory.heads.get(key);
  if (known !== undefined && before === known.sha && sha !== before) {
    memory.replacedHeads.delete(seenKey);
    remember(memory.heads, key, { sha, at: Math.max(at, known.at) }, PULL_REQUESTS_KEPT);
    return;
  }
  if (known !== undefined && known.sha === sha && at < known.at) return;
  if (known !== undefined && known.sha !== sha) {
    if (at < known.at) {
      remember(memory.replacedHeads, seenKey, known.at, PULL_REQUESTS_KEPT);
      return;
    }
    if (at === known.at && memory.replacedHeads.has(seenKey)) return;
    if (at > known.at) {
      remember(memory.replacedHeads, `${key}@${known.sha}`, at, PULL_REQUESTS_KEPT);
    }
  }
  if (known === undefined && (memory.replacedHeads.get(seenKey) ?? -Infinity) >= at) return;
  remember(memory.heads, key, { sha, at }, PULL_REQUESTS_KEPT);
}

export function pullRequestView(input: PullRequestViewInput): PullRequestView | undefined {
  const { envelope, subject, memory } = input;
  if (envelope.source !== "github") return undefined;
  const topic = subject ?? envelope.topic;
  if (topic === undefined) return undefined;
  const at = pullRequestTopic(topic);
  if (at === undefined || at.kind !== "pr") return undefined;
  const isLifecycle = at.rest.length === 0;
  const isSettlement = at.rest.length === 1 && at.rest[0] === "checks";
  if (!isLifecycle && !isSettlement) return undefined;
  if (isLifecycle) {
    const read = readPayload(envelope.payload);
    const payload =
      read?.["kind"] === "pr" && text(read["action"]) !== undefined
        ? read
        : lifecycleFromSummary(envelope.payload_summary, at);
    if (payload === undefined) return undefined;
    const updatedAt = Date.parse(text(payload["updated_at"]) ?? "");
    const atTime = Number.isFinite(updatedAt) ? updatedAt : envelope.issued_at;
    const id = text(envelope.event_id);
    const headEvent = id === undefined ? undefined : `${at.key}\n${id}`;
    if (headEvent === undefined || !memory.headEvents.has(headEvent)) {
      learnHead(payload, at.key, atTime, memory);
      if (headEvent !== undefined && text(payload["head_sha"]) !== undefined)
        remember(memory.headEvents, headEvent, true, VIEWS_KEPT);
    }
    return lifecycleView(payload, at, input, atTime ?? 0);
  }
  const named = input.follows?.some((follow) =>
    topicForms(normalizeSubscriptionTopic(follow)).includes(at.name)
  );
  if (input.followsUnknown || named === true) return { kind: "show" };
  const raw = readPayload(envelope.payload);
  const payload = raw?.["kind"] === "checks" ? raw : undefined;
  const sha = text(payload?.["sha"]);
  const head = memory.heads.get(at.key);
  if (sha !== undefined && head?.sha !== sha && memory.replacedHeads.has(`${at.key}@${sha}`))
    return { kind: "skip" };
  const id = text(envelope.event_id);
  const eventIdentity = id === undefined ? undefined : `${id}\n${at.name}`;
  if (eventIdentity !== undefined && memory.confirmedCards.has(eventIdentity))
    return { kind: "skip" };
  const eventKey =
    eventIdentity === undefined ? undefined : `${eventIdentity}\n${envelope.payload?.length}`;
  const decided = eventKey === undefined ? undefined : memory.views.get(eventKey);
  if (decided !== undefined) return decided;
  const view = settlementView(payload, at, input, eventIdentity);
  if (eventKey !== undefined) remember(memory.views, eventKey, view, VIEWS_KEPT);
  return view;
}
