import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { hashKey, type Query, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { ApiError, isFinalGitHubProxyError, retryAfterDelayMs } from "./client";

const FIRST_WAIT_MS = 30_000;
const MAX_WAIT_MS = 300_000;
const MAX_REREADS = 6;
const RECENT_HEAD_MS = 180_000;
const RECENT_NOTICE_MS = 15_000;
const NOTICE_LIFETIME_MS = MAX_WAIT_MS * MAX_REREADS;
const NOTICE_LIMIT = 256;

interface PullRef {
  readonly repo: string;
  readonly number: number;
}

interface PullExpectation {
  readonly head?: string;
  readonly state?: string;
}

interface PullNotice {
  readonly at: number;
  readonly expected: PullExpectation;
  readonly expectedAt: number | undefined;
  readonly whole: { head: string; at: number } | undefined;
}

interface GitHubAnswer {
  readonly kept?: boolean;
  readonly head?: { sha?: string };
  readonly state?: string;
  readonly merged?: boolean;
  readonly observedHeadAt?: number;
  readonly updated_at?: string;
  readonly verdict?: string;
  readonly retryAt?: number;
}

const pageNotices = new WeakMap<QueryClient, Map<string, PullNotice>>();
const overdueCheckEvents = new WeakMap<Query, { previousHead: string; expires: number }>();
const missedNotices = new WeakSet<Query>();
const acceptedExpectations = new WeakMap<Query, { at: number | undefined; head?: string; state?: string }>();
const verifiedWhole = new WeakMap<Query, PullNotice["whole"]>();

function pullId(repo: string, number: number): string {
  return `${repo.toLowerCase()}#${number}`;
}

function queryPullId([kind, path]: QueryKey): string | undefined {
  if (typeof path !== "string") return undefined;
  if (kind === "github") {
    const [, repo, number] = /^\/repos\/([^/]+\/[^/]+)\/issues\/(\d+)$/.exec(path) ?? [];
    return repo === undefined ? undefined : pullId(repo, Number(number));
  }
  if (kind !== "github-link" && kind !== "github-link-checks") return undefined;
  const address = parseGitHubAddress(path);
  return address?.kind === "pull" ? pullId(`${address.owner}/${address.name}`, address.number) : undefined;
}

function pullNotice(client: QueryClient, queryKey: QueryKey): PullNotice | undefined {
  const key = queryPullId(queryKey);
  if (key === undefined) return undefined;
  const notices = pageNotices.get(client);
  const notice = notices?.get(key);
  if (notice !== undefined && Date.now() - notice.at >= NOTICE_LIFETIME_MS) {
    notices?.delete(key);
    return undefined;
  }
  return notice;
}

export function recordPullNotice(
  client: QueryClient,
  refs: readonly PullRef[],
  expected: PullExpectation = {},
  wholeHead?: string
): void {
  let notices = pageNotices.get(client);
  if (notices === undefined) {
    notices = new Map();
    pageNotices.set(client, notices);
  }
  const at = Date.now();
  for (const [key, notice] of notices) {
    if (at - notice.at >= NOTICE_LIFETIME_MS) notices.delete(key);
  }
  for (const { repo, number } of refs) {
    if (typeof repo !== "string" || !Number.isSafeInteger(number) || number <= 0) continue;
    const key = pullId(repo, number);
    const prior = notices.get(key);
    notices.delete(key);
    if (notices.size >= NOTICE_LIMIT) {
      const oldest = notices.keys().next();
      if (!oldest.done) notices.delete(oldest.value);
    }
    notices.set(key, {
      at,
      expected: { ...prior?.expected, ...expected },
      expectedAt: expected.head === undefined && expected.state === undefined ? prior?.expectedAt : at,
      whole: wholeHead === undefined ? prior?.whole : { head: wholeHead, at },
    });
  }
}

export function recordCheckEvent(client: QueryClient, query: Query, head: string): void {
  const expected = pullNotice(client, query.queryKey)?.expected.head;
  if (expected !== undefined && expected !== head) return;
  const previousHead = (query.state.data as GitHubAnswer | undefined)?.head?.sha;
  if (previousHead !== undefined && previousHead !== head) {
    overdueCheckEvents.set(query, { previousHead, expires: Date.now() + RECENT_HEAD_MS });
  }
}

export function acceptGitHubPull(client: QueryClient, queryKey: QueryKey, observed: PullExpectation): void {
  const query = client.getQueryCache().find({ queryKey, exact: true });
  const notice = pullNotice(client, queryKey);
  if (query === undefined || notice === undefined) return;
  const prior = acceptedExpectations.get(query);
  const accepted = prior?.at === notice.expectedAt && prior !== undefined ? prior : { at: notice.expectedAt };
  if (observed.head !== undefined && observed.head === notice.expected.head) accepted.head = observed.head;
  if (observed.state !== undefined && observed.state === notice.expected.state) accepted.state = observed.state;
  acceptedExpectations.set(query, accepted);
}

export function recordGitHubGap(query: Query): void {
  missedNotices.add(query);
}

export function takeGitHubGap(client: QueryClient, queryKey: QueryKey): boolean {
  const query = client.getQueryCache().find({ queryKey, exact: true });
  return query !== undefined && missedNotices.delete(query);
}

export function pullAnswerNeedsRevalidation(client: QueryClient, queryKey: QueryKey): boolean {
  const notice = pullNotice(client, queryKey);
  if (notice === undefined) return false;
  return Date.now() - notice.at < RECENT_NOTICE_MS ||
    (client.getQueryState(queryKey)?.dataUpdatedAt ?? 0) < notice.at;
}

export function wholeHeadToVerify(client: QueryClient, query: Query | undefined) {
  if (query === undefined) return undefined;
  const whole = pullNotice(client, query.queryKey)?.whole;
  return whole?.head === query.queryKey[2] && verifiedWhole.get(query) !== whole ? whole : undefined;
}

export function acceptVerifiedWhole(query: Query, whole: NonNullable<PullNotice["whole"]>): void {
  verifiedWhole.set(query, whole);
}

export function githubRetryAt(response: Response): number | undefined {
  const delay = retryAfterDelayMs(response.headers.get("Retry-After"));
  return delay === undefined ? undefined : Date.now() + delay;
}

function recoveryReason(client: QueryClient, query: Query): "pending" | "unsettled" | undefined {
  const state = query.state;
  const data = state.data as GitHubAnswer | undefined;
  if (isFinalGitHubProxyError(state.error)) return undefined;
  const [kind, link, head] = query.queryKey;
  if (kind === "github-link-checks" && data?.verdict === "pending") return "pending";
  if (state.status === "error" || data?.kept === true) return "unsettled";
  const notice = pullNotice(client, query.queryKey);
  if (kind === "github-link-checks") {
    const reference = client.getQueryData<GitHubAnswer>(["github-link", link]);
    const namedAt = notice?.expected.head === head ? notice?.expectedAt ?? 0 : 0;
    const observedAt = reference?.state === "open"
      ? Math.max(reference.observedHeadAt ?? 0, Date.parse(reference.updated_at ?? "") || 0)
      : 0;
    return data?.verdict === "no checks yet" && Date.now() - Math.max(namedAt, observedAt) < RECENT_HEAD_MS
      ? "unsettled"
      : undefined;
  }
  if (data === undefined) return undefined;
  const expected = notice?.expected;
  const accepted = acceptedExpectations.get(query);
  const acceptance = accepted?.at === notice?.expectedAt ? accepted : undefined;
  const observed = data.merged ? "merged" : data.state;
  if ((kind === "github-link" && expected?.head !== undefined && expected.head !== acceptance?.head && expected.head !== data.head?.sha) ||
    (expected?.state !== undefined && expected.state !== acceptance?.state && expected.state !== observed)) return "unsettled";
  const probe = overdueCheckEvents.get(query);
  if (probe !== undefined && probe.expires > Date.now() && probe.previousHead === data.head?.sha) {
    return "unsettled";
  }
  return undefined;
}

function retryNotBefore(query: Query): number {
  const error = query.state.error;
  const errorRetry = error instanceof ApiError && error.retryAfterMs !== undefined
    ? query.state.errorUpdatedAt + error.retryAfterMs : 0;
  const keptRetry = (query.state.data as GitHubAnswer | undefined)?.retryAt ?? 0;
  return Math.max(errorRetry, keptRetry);
}

interface RecoveryWatch {
  users: number;
  stop: () => void;
}

const recoveryWatches = new WeakMap<Query, RecoveryWatch>();

function watchRecovery(client: QueryClient, query: Query): () => void {
  const cache = client.getQueryCache();
  let timer: number | undefined;
  let attempts = 0;
  let recoveryRead = false;
  const clearTimer = () => {
    window.clearTimeout(timer);
    timer = undefined;
  };
  const schedule = (onShow = false) => {
    clearTimer();
    if (document.visibilityState === "hidden" || query.state.fetchStatus !== "idle") return;
    const reason = recoveryReason(client, query);
    if (reason === undefined) {
      attempts = 0;
      return;
    }
    const retryAt = retryNotBefore(query);
    if (reason !== "pending" && attempts >= MAX_REREADS && retryAt === 0) return;
    const wait = onShow ? 0 : Math.min(FIRST_WAIT_MS * 2 ** Math.min(attempts, MAX_REREADS), MAX_WAIT_MS);
    timer = window.setTimeout(() => {
      timer = undefined;
      if (document.visibilityState === "hidden" || query.state.fetchStatus !== "idle" || recoveryReason(client, query) === undefined) return;
      const probe = overdueCheckEvents.get(query);
      if (probe !== undefined) overdueCheckEvents.delete(query);
      recoveryRead = true;
      attempts += 1;
      void client.refetchQueries({ queryKey: query.queryKey, exact: true, type: "active" }, { cancelRefetch: false });
    }, Math.max(wait, retryAt - Date.now()));
  };
  const stop = cache.subscribe((event) => {
    if (event.query !== query || event.type !== "updated") return;
    if (event.action.type === "fetch") {
      if (!recoveryRead) attempts = 0;
      clearTimer();
      return;
    }
    if (event.action.type !== "success" && event.action.type !== "error") return;
    const error = query.state.error;
    const kept = (query.state.data as GitHubAnswer | undefined)?.retryAt;
    if (recoveryRead && ((error instanceof ApiError && error.retryAfterMs !== undefined) ||
      (kept !== undefined && kept > Date.now()))) attempts = Math.max(0, attempts - 1);
    recoveryRead = false;
    schedule();
  });
  const onFocus = () => {
    if (document.visibilityState === "hidden" || query.state.fetchStatus !== "idle") return;
    const now = Date.now();
    if (retryNotBefore(query) > now) return;
    const age = now - query.state.dataUpdatedAt;
    if (pullAnswerNeedsRevalidation(client, query.queryKey) ||
      (query.queryKey[0] !== "github-link-checks" && query.state.dataUpdatedAt > 0 && age >= FIRST_WAIT_MS)) {
      void client.refetchQueries({ queryKey: query.queryKey, exact: true, type: "active" }, { cancelRefetch: false });
    }
  };
  const onVisibility = () => {
    if (document.visibilityState === "hidden" || recoveryReason(client, query) !== undefined) schedule(true);
    else onFocus();
  };
  window.addEventListener("focus", onFocus);
  document.addEventListener("visibilitychange", onVisibility);
  schedule();
  return () => {
    stop();
    clearTimer();
    window.removeEventListener("focus", onFocus);
    document.removeEventListener("visibilitychange", onVisibility);
  };
}

export function useGitHubRecovery(queryKey: QueryKey, enabled: boolean): void {
  const client = useQueryClient();
  const hash = hashKey(queryKey);
  useEffect(() => {
    if (!enabled) return;
    const query = client.getQueryCache().get(hash);
    if (query === undefined) return;
    let watch = recoveryWatches.get(query);
    if (watch === undefined) {
      watch = { users: 0, stop: watchRecovery(client, query) };
      recoveryWatches.set(query, watch);
    }
    watch.users += 1;
    return () => {
      watch.users -= 1;
      if (watch.users !== 0) return;
      watch.stop();
      recoveryWatches.delete(query);
    };
  }, [client, enabled, hash]);
}
