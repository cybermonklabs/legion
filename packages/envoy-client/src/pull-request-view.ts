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
  readonly merged?: true;
}

interface SettlementDelivery {
  readonly confirm: () => undefined;
  readonly shouldShow: () => boolean | Promise<boolean>;
  readonly full: () => boolean;
  readonly release: () => void;
  readonly discard: () => void;
  readonly evidence: (offered?: boolean) => PullRequestChecksEvidence | undefined;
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
        readonly lineWhenShown: () => string | undefined;
      };
    }
  | { readonly kind: "skip" }
  | {
      readonly kind: "checks";
      readonly message: Readonly<Record<string, unknown>>;
      readonly notice?: PullRequestEnvelope | undefined;
      readonly settlement: SettlementDelivery;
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
  readonly currentFollows?: (() => readonly string[] | undefined) | undefined;
  readonly reofferChecks?: (() => void) | undefined;
  readonly askedFollows?: readonly string[] | undefined;
  readonly followedAfter?: ((topic: string, at: number) => boolean) | undefined;
  readonly followsUnknown?: boolean | undefined;
  readonly memory: PullRequestMemory;
  readonly skipNothing: boolean;
}

interface HeadTimes {
  readonly headAt?: number;
  readonly replacedAt?: number;
}

interface ShownResult {
  readonly result: ChecksResult;
  readonly failing: string;
}

export interface PullRequestChecksEvidence {
  readonly key?: string | undefined;
  readonly confirmedAt?: number | undefined;
  readonly fingerprint?: ShownResult | undefined;
  readonly eventId?: string | undefined;
}

interface DisplayedSettlement {
  readonly result: ShownResult | undefined;
  readonly handed: number;
}

interface InFlightSettlement extends DisplayedSettlement {
  readonly key: string | undefined;
  readonly id: string | undefined;
  readonly issuedAt: number | undefined;
  readonly settled: { readonly promise: Promise<void>; readonly resolve: () => void };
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
  readonly commits: Map<string, HeadTimes>;
  readonly confirmedCards: Map<string, true>;
  readonly lifecycle: LifecycleMemory;
  readonly shown: Map<string, DisplayedSettlement>;
  readonly confirmedAt: Map<string, number>;
  readonly queuedCommits: Map<number, string>;
  readonly replacedChecks: Map<
    string,
    { readonly issuedAt: number | undefined; readonly offer: () => void }
  >;
  readonly inFlight: Map<number, InFlightSettlement>;
  offerOrder: number;
}

const VIEWS_KEPT = 4096;
const PULL_REQUESTS_KEPT = 1024;
const SESSIONS_KEPT = 64;
const FAILING_CHECKS_SHOWN = 20;
const SHOWN_ACTIONS: ReadonlySet<string> = new Set(["closed", "reopened", "dequeued"]);
const PULL_REQUEST_KINDS: ReadonlySet<string> = new Set(["pr", "pr_workflow", "stream"]);
const GITHUB_TOKENS = GITHUB_TOPIC_PREFIX.split(".").length - 1;
const NUMBER = /^[1-9][0-9]*$/;
const GROUPS = ["passed", "failed", "cancelled", "skipped", "running", "queued"] as const;
const DISPOSITIONS: ReadonlySet<string> = new Set(["current", "unresolved"]);

const sessionMemories = new Map<string, PullRequestMemory>();

export function createPullRequestMemory(): PullRequestMemory {
  return {
    commits: new Map(),
    confirmedCards: new Map(),
    confirmedAt: new Map(),
    replacedChecks: new Map(),
    queuedCommits: new Map(),
    lifecycle: { reopened: new Map(), events: new Map(), arrival: 0 },
    shown: new Map(),
    inFlight: new Map(),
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

export function pullRequestLabel(topic: string): string | undefined {
  const pull = pullRequestTopic(topic);
  return pull === undefined ? undefined : `${pull.owner}/${pull.repo}#${pull.number}`;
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
  return action === "merged"
    ? { action: "closed", merged: true, repo: `${owner}/${repo}` }
    : { action, repo: `${owner}/${repo}` };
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

const CHECKS_HEADLINE = /^checks settled on ([^/\s]+)\/([^/#\s]+)#([1-9]\d*) @ ([0-9a-f]+): (.*)$/i;

function countsFromHeadline(summary: string | undefined): Readonly<Record<string, number>> {
  const line = CHECKS_HEADLINE.exec(summary ?? "")?.[5];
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
  {
    envelope,
    follows,
    currentFollows,
    askedFollows,
    followedAfter,
    followsUnknown,
    memory,
    skipNothing,
  }: PullRequestViewInput,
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
  const merged =
    action === "closed" && (payload["merged"] === true || payload["merged"] === "true");
  const lifecycleEvent: PullRequestLifecycle = {
    key: at.key,
    at: position.at,
    action,
    eventId: id,
    ...(merged ? { merged: true } : {}),
  } as const;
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
    return reopened === undefined || !reopenedAfterClose(reopened.at, position.at, merged);
  };
  if (!stillClosed()) return { kind: "show", lifecycle: lifecycleEvent };
  const stillFollowed = (follow: string) =>
    pullRequestTopic(follow)?.key === at.key &&
    (envelope.issued_at === undefined || followedAfter?.(follow, envelope.issued_at) !== true);
  const ended = (follows ?? []).filter(stillFollowed);
  if (ended.length === 0) {
    return followsUnknown === true
      ? { kind: "show", lifecycle: lifecycleEvent, closeWhenShown: stillClosed }
      : { kind: "show", lifecycle: lifecycleEvent };
  }
  const requested = new Set(askedFollows?.map(normalizeSubscriptionTopic));
  const lineFor = (topics: readonly string[]) => {
    const names = new Set(topics.map(normalizeSubscriptionTopic));
    const inferredBases = new Set([...names].map(pullRequestFollowBase));
    const again = [...names]
      .filter((topic) => !inferredBases.has(topic) || requested.has(topic))
      .map((topic) => `envoy_subscribe ${shellQuote(topic)}`);
    return [
      `This session will end its follows of pull request ${pullRequest}.`,
      ...(again.length === 0 ? [] : ["To follow it again, run these commands."]),
      ...again,
    ].join("\n");
  };
  const pullRequest = `${text(payload["repo"]) ?? `${at.owner}/${at.repo}`}#${at.number}`;
  const topicsWhenShown = () => {
    if (!stillClosed()) return undefined;
    const current = currentFollows?.();
    const topics = ended.filter(
      (topic) => stillFollowed(topic) && (current?.includes(topic) ?? true)
    );
    return topics.length === 0 ? undefined : topics;
  };
  return {
    kind: "show",
    lifecycle: lifecycleEvent,
    ended: {
      topics: ended,
      topicsWhenShown,
      line: lineFor(ended),
      lineWhenShown: () => {
        const topics = topicsWhenShown();
        return topics === undefined ? undefined : lineFor(topics);
      },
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

function commitKey(
  memory: PullRequestMemory,
  pull: string,
  sha: string | undefined,
  abbreviated: boolean
): string | undefined {
  if (sha === undefined) return undefined;
  const key = `${pull}@${sha}`;
  if (!abbreviated) return key;
  const prefix = key.toLowerCase();
  let match: string | undefined;
  for (const candidate of [
    ...memory.commits.keys(),
    ...memory.shown.keys(),
    ...memory.queuedCommits.values(),
  ]) {
    if (!candidate.toLowerCase().startsWith(prefix)) continue;
    if (match !== undefined && match !== candidate) return undefined;
    match = candidate;
  }
  return match;
}

function isReplaced(times: HeadTimes | undefined): boolean {
  return times?.replacedAt !== undefined && times.replacedAt > (times.headAt ?? -Infinity);
}

function confirmSettlementTime(
  memory: PullRequestMemory,
  key: string,
  issuedAt: number | undefined
): void {
  if (issuedAt === undefined) return;
  const latest = memory.confirmedAt.get(key) ?? -Infinity;
  remember(memory.confirmedAt, key, Math.max(latest, issuedAt), PULL_REQUESTS_KEPT);
}

export function restorePullRequestChecksEvidence(
  memory: PullRequestMemory,
  evidence: PullRequestChecksEvidence
): void {
  const { key, confirmedAt, fingerprint, eventId } = evidence;
  if (key !== undefined) {
    confirmSettlementTime(memory, key, confirmedAt);
    if (fingerprint !== undefined || eventId !== undefined)
      remember(
        memory.shown,
        key,
        {
          result: fingerprint,
          handed: ++memory.offerOrder,
        },
        PULL_REQUESTS_KEPT
      );
  }
  if (eventId !== undefined) remember(memory.confirmedCards, eventId, true, VIEWS_KEPT);
}

function sameResult(a: ShownResult | undefined, b: ShownResult): boolean {
  return a?.result === b.result && a.failing === b.failing;
}

function lastDisplayed(
  memory: PullRequestMemory,
  key: string | undefined
): DisplayedSettlement | undefined {
  if (key === undefined) return undefined;
  let last = memory.shown.get(key);
  for (const active of memory.inFlight.values()) {
    if (active.key === key && (last === undefined || active.handed > last.handed)) last = active;
  }
  return last;
}

const isCutBody = (payload: Readonly<Record<string, unknown>>): boolean =>
  ["payload_omitted", "payload_truncated", "body_truncated"].some(
    (field) => payload[field] === true || payload[field] === "true"
  );

function settlementView(
  payload: Readonly<Record<string, unknown>> | undefined,
  topic: PullRequestTopic,
  { memory, envelope, reofferChecks }: PullRequestViewInput,
  namesChecks: () => boolean,
  eventIdentity: string | undefined
): PullRequestView {
  const { name, key, owner, repo, number } = topic;
  const isCut = payload === undefined || isCutBody(payload);
  const bodySha = text(payload?.["sha"]);
  const headline =
    isCut && bodySha === undefined ? CHECKS_HEADLINE.exec(envelope.payload_summary ?? "") : null;
  const headlineSha =
    headline?.[1] !== undefined &&
    headline[2] !== undefined &&
    sanitizeSubjectSegment(headline[1]) === owner &&
    sanitizeSubjectSegment(headline[2]) === repo &&
    headline[3] === number
      ? headline[4]
      : undefined;
  const sha = bodySha ?? headlineSha;
  const keyOf = () => commitKey(memory, key, sha, bodySha === undefined);
  const shownKey = keyOf();
  if (bodySha !== undefined && shownKey !== undefined && !memory.commits.has(shownKey))
    remember(memory.commits, shownKey, {}, PULL_REQUESTS_KEPT);
  if (eventIdentity !== undefined && memory.confirmedCards.has(eventIdentity))
    return { kind: "skip" };
  const issuedAt = envelope.issued_at;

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
  const shortList = failingList.slice(0, FAILING_CHECKS_SHOWN).map(({ name, url }) => ({
    name: name.length > 120 ? `${name.slice(0, 119)}…` : name,
    ...(typeof url === "string" && url.length <= 256 ? { url } : {}),
  }));
  let showFull = namesChecks() && !isCut;
  const fingerprint = { result, failing: JSON.stringify(shortList.map(({ name }) => name).sort()) };
  const fullFingerprint = isCut
    ? fingerprint
    : { result, failing: JSON.stringify(failingList.map(({ name }) => name).sort()) };
  const order = ++memory.offerOrder;
  if (bodySha !== undefined && shownKey !== undefined) memory.queuedCommits.set(order, shownKey);
  let confirmed = false;
  let discarded = false;
  const cancelled = Promise.withResolvers<void>();
  let evidence: PullRequestChecksEvidence | undefined;
  const recordEvidence = (key: string | undefined, eventId?: string): void => {
    if (key === undefined && eventId === undefined) return;
    evidence = {
      key,
      eventId,
      confirmedAt: key === undefined ? undefined : memory.confirmedAt.get(key),
      fingerprint: key === undefined ? undefined : memory.shown.get(key)?.result,
    };
  };
  const release = () => {
    const active = memory.inFlight.get(order);
    if (active === undefined) return;
    memory.inFlight.delete(order);
    active.settled.resolve();
  };
  const discard = () => {
    discarded = true;
    cancelled.resolve();
    memory.queuedCommits.delete(order);
    release();
  };
  const settle: SettlementDelivery = {
    confirm() {
      if (confirmed) return undefined;
      confirmed = true;
      const active = memory.inFlight.get(order);
      const commit = active === undefined ? keyOf() : active.key;
      const handed = active?.handed ?? ++memory.offerOrder;
      discard();
      if (commit !== undefined) {
        confirmSettlementTime(memory, commit, issuedAt);
        if ((memory.shown.get(commit)?.handed ?? 0) < handed)
          remember(
            memory.shown,
            commit,
            {
              result: active?.result ?? (showFull ? fullFingerprint : fingerprint),
              handed,
            },
            PULL_REQUESTS_KEPT
          );
      }
      if (eventIdentity !== undefined)
        remember(memory.confirmedCards, eventIdentity, true, VIEWS_KEPT);
      recordEvidence(commit, eventIdentity);
      return undefined;
    },
    shouldShow(): boolean | Promise<boolean> {
      if (discarded) return false;
      const named = namesChecks();
      showFull = named && !isCut;
      const shown = showFull ? fullFingerprint : fingerprint;
      const commit = keyOf();
      if (eventIdentity !== undefined && memory.confirmedCards.has(eventIdentity)) {
        discard();
        return false;
      }
      const others = [...memory.inFlight].flatMap(([id, active]) => (id === order ? [] : [active]));
      const sameID = others.find(
        (active) => eventIdentity !== undefined && active.id === eventIdentity
      );
      const waitFor = (active: InFlightSettlement): Promise<boolean> => {
        release();
        return Promise.race([active.settled.promise, cancelled.promise]).then(() =>
          settle.shouldShow()
        );
      };
      if (sameID !== undefined) return waitFor(sameID);
      if (!named && commit !== undefined) {
        if (isReplaced(memory.commits.get(commit))) {
          const previous = memory.replacedChecks.get(commit);
          if (
            reofferChecks !== undefined &&
            (previous === undefined || (issuedAt ?? -Infinity) >= (previous.issuedAt ?? -Infinity))
          ) {
            remember(
              memory.replacedChecks,
              commit,
              { issuedAt, offer: reofferChecks },
              PULL_REQUESTS_KEPT
            );
          }
          discard();
          return false;
        }
        const displayed = memory.shown.get(commit);
        const sameAsDisplayed = sameResult(displayed?.result, fingerprint);
        if (
          !sameAsDisplayed &&
          issuedAt !== undefined &&
          (memory.confirmedAt.get(commit) ?? -Infinity) > issuedAt
        ) {
          discard();
          return false;
        }
        let last = displayed;
        let lastActive: InFlightSettlement | undefined;
        for (const active of others) {
          if (active.key !== commit) continue;
          const sameAsActive = sameResult(active.result, fingerprint);
          if (
            issuedAt !== undefined &&
            active.issuedAt !== undefined &&
            active.issuedAt > issuedAt &&
            (!sameAsDisplayed || !sameAsActive)
          )
            return waitFor(active);
          if (last === undefined || active.handed > last.handed) {
            last = active;
            lastActive = active;
          }
        }
        if (sameResult(last?.result, fingerprint)) {
          if (lastActive !== undefined) return waitFor(lastActive);
          confirmSettlementTime(memory, commit, issuedAt);
          recordEvidence(commit);
          discard();
          return false;
        }
      }
      if (!memory.inFlight.has(order))
        memory.inFlight.set(order, {
          key: commit,
          id: eventIdentity,
          result: shown,
          issuedAt,
          handed: ++memory.offerOrder,
          settled: Promise.withResolvers<void>(),
        });
      return true;
    },
    discard,
    release,
    full: () => showFull,
    evidence: (offered) => {
      const active = offered === true ? memory.inFlight.get(order) : undefined;
      return active === undefined
        ? evidence
        : {
            key: active.key,
            eventId: active.id,
            confirmedAt: active.issuedAt,
            fingerprint: active.result,
          };
    },
  };
  const last = lastDisplayed(memory, shownKey);
  const replaces = payload?.["superseded_settlement"] === "true";
  return {
    kind: "checks",
    settlement: settle,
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
              last?.result === undefined
                ? "an earlier result of this commit"
                : `the earlier result of this commit, ${last.result.result}`,
          }
        : {}),
      every_run: `to see each run of every settlement, envoy_subscribe ${name}`,
    },
  };
}

function learnHead(
  payload: Readonly<Record<string, unknown>>,
  key: string,
  at: number | undefined,
  memory: PullRequestMemory
): void {
  const isPush = payload["action"] === "synchronize";
  const sha = text(payload["head_sha"]) ?? (isPush ? text(payload["after"]) : undefined);
  const before = isPush ? text(payload["before"]) : undefined;
  const record = (commit: string, field: keyof HeadTimes) => {
    const id = `${key}@${commit}`;
    const times = memory.commits.get(id) ?? {};
    const old = times[field] ?? -Infinity;
    remember(
      memory.commits,
      id,
      at === undefined ? times : { ...times, [field]: Math.max(at, old) },
      PULL_REQUESTS_KEPT
    );
  };
  if (sha !== undefined) record(sha, "headAt");
  if (before !== undefined) record(before, "replacedAt");
  if (sha !== undefined) {
    const commit = `${key}@${sha}`;
    const retained = memory.replacedChecks.get(commit);
    if (retained !== undefined && !isReplaced(memory.commits.get(commit))) {
      memory.replacedChecks.delete(commit);
      queueMicrotask(retained.offer);
    }
  }
}

export function reopenedAfterClose(reopenedAt: number, closedAt: number, merged = false): boolean {
  return !merged && reopenedAt >= closedAt;
}

function settlementNotice(envelope: PullRequestEnvelope): PullRequestEnvelope | undefined {
  if (envelope.source !== "envoy") return undefined;
  const notice = readPayload(envelope.payload);
  if (notice?.["reason"] !== "too_large") return undefined;
  const topic = text(notice["original_topic"]);
  const at = topic === undefined ? undefined : pullRequestTopic(topic);
  if (at?.kind !== "pr" || at.rest.length !== 1 || at.rest[0] !== "checks") return undefined;
  return {
    ...envelope,
    source: "github",
    topic,
    event_id: text(notice["event_id"]) ?? envelope.event_id,
    payload_summary: text(notice["payload_summary"]),
    payload: undefined,
    issued_at: undefined,
  };
}

export function pullRequestReopenKey(raw: string, subject: string): string | undefined {
  const at = pullRequestTopic(subject);
  if (at?.kind !== "pr" || at.rest.length !== 0) return undefined;
  try {
    const envelope = parseFrameJSON(raw);
    if (!isObject(envelope) || envelope["source"] !== "github") return undefined;
    const read = readPayload(text(envelope["payload"]));
    const payload =
      read?.["kind"] === "pr" && text(read["action"]) !== undefined
        ? read
        : lifecycleFromSummary(text(envelope["payload_summary"]), at);
    return payload?.["action"] === "reopened" ? at.key : undefined;
  } catch {
    return undefined;
  }
}

export function pullRequestView(input: PullRequestViewInput): PullRequestView | undefined {
  const notice = settlementNotice(input.envelope);
  const { memory } = input;
  const envelope = notice ?? input.envelope;
  if (envelope.source !== "github") return undefined;
  const topic = notice?.topic ?? input.subject ?? envelope.topic;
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
    const atTime = Number.isFinite(updatedAt) ? updatedAt : undefined;
    learnHead(payload, at.key, atTime, memory);
    return lifecycleView(payload, at, input, atTime ?? envelope.issued_at ?? 0);
  }
  const namesChecks = () =>
    input.followsUnknown === true ||
    ((input.currentFollows?.() ?? input.follows)?.some((follow) =>
      topicForms(normalizeSubscriptionTopic(follow)).includes(at.name)
    ) ??
      false);
  const raw = readPayload(envelope.payload);
  const payload =
    raw !== undefined && (raw["kind"] === "checks" || isCutBody(raw)) ? raw : undefined;
  const id = text(envelope.event_id);
  const eventIdentity = id === undefined ? undefined : `${id}\n${at.key}`;
  const view = settlementView(payload, at, { ...input, envelope }, namesChecks, eventIdentity);
  return view.kind === "checks" && notice !== undefined ? { ...view, notice } : view;
}
