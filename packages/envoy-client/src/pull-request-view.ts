import {
  GITHUB_TOPIC_PREFIX,
  normalizeSubscriptionTopic,
  publicForm,
  topicForms,
} from "@legion/contracts";
import { parseFrameJSON } from "./frame-json";

export type ChecksResult = "passed" | "failed" | "incomplete" | "unknown";

export type PullRequestView =
  | {
      readonly kind: "show";
      readonly ended?: { readonly topics: readonly string[]; readonly line: string };
    }
  | { readonly kind: "skip" }
  | { readonly kind: "short"; readonly message: Readonly<Record<string, unknown>> };

export interface PullRequestEnvelope {
  readonly event_id?: string | undefined;
  readonly source: string;
  readonly topic?: string | undefined;
  readonly payload?: string | undefined;
  readonly issued_at?: number | undefined;
}

export interface PullRequestViewInput {
  readonly envelope: PullRequestEnvelope;
  readonly subject: string | undefined;
  readonly follows: readonly string[] | undefined;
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

export interface PullRequestMemory {
  readonly views: Map<string, PullRequestView>;
  readonly heads: Map<string, Head>;
  readonly shown: Map<string, ShownResult>;
}

const VIEWS_KEPT = 4096;
const PULL_REQUESTS_KEPT = 1024;
const SESSIONS_KEPT = 64;
const SHOWN_ACTIONS: ReadonlySet<string> = new Set(["closed", "reopened", "dequeued"]);
const PULL_REQUEST_KINDS: ReadonlySet<string> = new Set(["pr", "pr_workflow", "stream"]);
const GITHUB_TOKENS = GITHUB_TOPIC_PREFIX.split(".").length - 1;
const NUMBER = /^[1-9][0-9]*$/;
const GROUPS = ["passed", "failed", "cancelled", "skipped", "running", "queued"] as const;
const DISPOSITIONS: ReadonlySet<string> = new Set(["current", "unresolved"]);

const sessionMemories = new Map<string, PullRequestMemory>();

export function createPullRequestMemory(): PullRequestMemory {
  return { views: new Map(), heads: new Map(), shown: new Map() };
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
  while (map.size > kept) {
    const oldest = map.keys().next();
    if (oldest.done === true) return;
    map.delete(oldest.value);
  }
}

interface PullRequestTopic {
  readonly owner: string;
  readonly repo: string;
  readonly kind: string;
  readonly number: string;
  readonly rest: readonly string[];
}

function pullRequestTopic(topic: string): PullRequestTopic | undefined {
  const name = normalizeSubscriptionTopic(publicForm(topic));
  if (!name.startsWith(GITHUB_TOPIC_PREFIX)) return undefined;
  const [owner, repo, kind, number, ...rest] = name.split(".").slice(GITHUB_TOKENS);
  if (owner === undefined || repo === undefined || kind === undefined || number === undefined) {
    return undefined;
  }
  if (!PULL_REQUEST_KINDS.has(kind) || !NUMBER.test(number)) return undefined;
  if ([owner, repo].some((token) => token === "" || token === "*" || token === ">")) {
    return undefined;
  }
  return { owner, repo, kind, number, rest };
}

export function namesPullRequestTopic(topic: string): boolean {
  return pullRequestTopic(topic) !== undefined;
}

export function pullRequestFollowBase(topic: string): string | undefined {
  const at = pullRequestTopic(topic);
  if (at === undefined || at.kind === "stream" || at.rest.length === 0) return undefined;
  if (at.rest.some((token) => token === "")) return undefined;
  return `${GITHUB_TOPIC_PREFIX}${at.owner}.${at.repo}.pr.${at.number}`;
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

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

export function checksResult(details: unknown): ChecksResult {
  if (!Array.isArray(details) || details.length === 0) return "unknown";
  const groups = new Set<string>();
  let unresolved = false;
  for (const detail of details) {
    if (!isObject(detail)) return "unknown";
    const { name, id, group, disposition } = detail;
    if (typeof name !== "string" || name === "") return "unknown";
    if (typeof id !== "number" || typeof group !== "string" || typeof disposition !== "string") {
      return "unknown";
    }
    if (!DISPOSITIONS.has(disposition)) return "unknown";
    if (disposition === "unresolved") unresolved = true;
    else groups.add(group);
  }
  if (groups.has("failed") || groups.has("cancelled")) return "failed";
  if (unresolved || groups.has("running") || groups.has("queued")) return "incomplete";
  if (!groups.has("passed")) return "unknown";
  return [...groups].every((group) => group === "passed" || group === "skipped")
    ? "passed"
    : "unknown";
}

function failingNames(value: unknown): readonly string[] {
  if (!Array.isArray(value)) return [];
  return value
    .map((check) => (isObject(check) ? text(check["name"]) : undefined))
    .filter((name) => name !== undefined)
    .sort();
}

function failingChecks(value: unknown): readonly unknown[] {
  return Array.isArray(value)
    ? value.filter((check) => isObject(check) && text(check["name"]) !== undefined)
    : [];
}

function countsOf(payload: Readonly<Record<string, unknown>>): Readonly<Record<string, unknown>> {
  const runCounts = payload["run_counts"];
  if (isObject(runCounts)) return runCounts;
  return Object.fromEntries(
    GROUPS.map((group) => {
      const counted = payload[group];
      return [group, isObject(counted) ? (counted["count"] ?? 0) : 0];
    })
  );
}

function lifecycleView(
  payload: Readonly<Record<string, unknown>>,
  at: PullRequestTopic,
  { follows, skipNothing }: PullRequestViewInput
): PullRequestView {
  const action = text(payload["action"]);
  if (action !== "closed") {
    return skipNothing || (action !== undefined && SHOWN_ACTIONS.has(action))
      ? { kind: "show" }
      : { kind: "skip" };
  }
  const ended = (follows ?? []).filter((follow) => {
    const named = pullRequestTopic(follow);
    return named?.owner === at.owner && named.repo === at.repo && named.number === at.number;
  });
  if (ended.length === 0) return { kind: "show" };
  const again = ended.map((topic) => normalizeSubscriptionTopic(topic)).join(" ");
  const pullRequest = `${text(payload["repo"]) ?? `${at.owner}/${at.repo}`}#${at.number}`;
  return {
    kind: "show",
    ended: {
      topics: ended,
      line: `this session no longer follows pull request ${pullRequest}; to follow it again: envoy_subscribe ${again}`,
    },
  };
}

function settlementView(
  payload: Readonly<Record<string, unknown>>,
  subject: string,
  key: string,
  { follows, memory, skipNothing }: PullRequestViewInput
): PullRequestView {
  const named = follows?.some((follow) =>
    topicForms(normalizeSubscriptionTopic(publicForm(follow))).includes(subject)
  );
  if (skipNothing || named === true) return { kind: "show" };
  const sha = text(payload["sha"]);
  const head = memory.heads.get(key);
  if (sha !== undefined && head !== undefined && head.sha !== sha) return { kind: "skip" };
  const result = checksResult(payload["check_run_details"]);
  const failing = failingNames(payload["failing_checks"]).join("\n");
  const shownKey = `${key}@${sha ?? ""}`;
  const last = memory.shown.get(shownKey);
  const replaces = payload["superseded_settlement"] === "true";
  if (replaces && last?.result === result && last.failing === failing) return { kind: "skip" };
  remember(memory.shown, shownKey, { result, failing }, PULL_REQUESTS_KEPT);
  const failingList = failingChecks(payload["failing_checks"]);
  return {
    kind: "short",
    message: {
      repo: payload["repo"],
      number: payload["number"],
      sha: payload["sha"],
      result,
      counts: countsOf(payload),
      ...(failingList.length === 0 ? {} : { failing_checks: failingList }),
      ...(replaces
        ? {
            replaces:
              last === undefined
                ? "an earlier result of this commit"
                : `the earlier result of this commit, ${last.result}`,
          }
        : {}),
      every_run: `to see each run of every settlement, envoy_subscribe ${subject}`,
    },
  };
}

function learnHead(
  payload: Readonly<Record<string, unknown>>,
  key: string,
  issuedAt: number | undefined,
  memory: PullRequestMemory
): void {
  const sha = text(payload["head_sha"]);
  if (sha === undefined) return;
  const at = issuedAt ?? 0;
  const known = memory.heads.get(key);
  if (known !== undefined && known.at > at) return;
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
  const name = normalizeSubscriptionTopic(publicForm(topic));
  const id = text(envelope.event_id);
  const eventKey = id === undefined ? undefined : `${id}\n${name}\n${envelope.payload?.length}`;
  const decided = eventKey === undefined ? undefined : memory.views.get(eventKey);
  if (decided !== undefined) return decided;
  const payload = readPayload(envelope.payload);
  if (payload === undefined) return undefined;
  if (payload["kind"] !== (isLifecycle ? "pr" : "checks")) return undefined;
  const key = `${at.owner}.${at.repo}#${at.number}`;
  let view: PullRequestView;
  if (isLifecycle) {
    learnHead(payload, key, envelope.issued_at, memory);
    view = lifecycleView(payload, at, input);
  } else {
    view = settlementView(payload, name, key, input);
  }
  if (eventKey !== undefined) remember(memory.views, eventKey, view, VIEWS_KEPT);
  return view;
}
