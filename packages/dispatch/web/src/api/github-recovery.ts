import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { hashKey, type Query, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { ApiError, isFinalGitHubProxyError, retryAfterDelayMs } from "./client";

const FIRST_WAIT_MS = 30_000;
const CHECK_INTERVAL_MS = 300_000;
const PULL_READ_INTERVAL_MS = 1_000;
const MAX_REREADS = 6;
const RECENT_HEAD_MS = 180_000;
const RECENT_NOTICE_MS = 15_000;
const NOTICE_LIFETIME_MS = CHECK_INTERVAL_MS * MAX_REREADS;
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
  readonly ci: { head: string; whole: boolean; generation: number } | undefined;
}

interface GitHubAnswer {
  readonly kept?: boolean;
  readonly head?: { sha?: string };
  readonly state?: string;
  readonly merged?: boolean;
  readonly whole?: boolean;
  readonly retryAt?: number;
}

const pageNotices = new WeakMap<QueryClient, Map<string, PullNotice>>();
const overdueCheckEvents = new WeakMap<Query, { previousHead: string; expires: number }>();
const missedNotices = new WeakSet<Query>();
const acceptedExpectations = new WeakMap<Query, { at: number | undefined; head?: string; state?: string }>();
let ciNoticeGeneration = 0;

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
  ci?: { head: string; whole: boolean }
): void {
  let notices = pageNotices.get(client);
  if (notices === undefined) {
    notices = new Map();
    pageNotices.set(client, notices);
  }
  const at = Date.now();
  const record = ci === undefined ? undefined : { ...ci, generation: ++ciNoticeGeneration };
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
      ci: record ?? prior?.ci,
    });
  }
}

export function recordCheckEvent(client: QueryClient, query: Query, head: string): boolean {
  const notice = pullNotice(client, query.queryKey);
  const expected = notice?.expected.head;
  const accepted = acceptedExpectations.get(query);
  const satisfied = accepted?.at === notice?.expectedAt && accepted?.head === expected;
  const previousHead = (query.state.data as GitHubAnswer | undefined)?.head?.sha;
  if (previousHead === head) return false;
  if (expected !== undefined && !satisfied && previousHead !== expected && expected !== head) return false;
  if (previousHead !== undefined) {
    overdueCheckEvents.set(query, { previousHead, expires: Date.now() + RECENT_HEAD_MS });
  }
  return true;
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

export function githubRecordNotice(client: QueryClient, queryKey: QueryKey) {
  const ci = pullNotice(client, queryKey)?.ci;
  return ci?.head === queryKey[2] ? ci : undefined;
}

export function githubRetryAt(response: Response): number | undefined {
  const delay = retryAfterDelayMs(response.headers.get("Retry-After"));
  return delay === undefined ? undefined : Date.now() + delay;
}

function recoveryReason(client: QueryClient, query: Query): "checks" | "unsettled" | undefined {
  const state = query.state;
  const data = state.data as GitHubAnswer | undefined;
  if (isFinalGitHubProxyError(state.error)) return undefined;
  const [kind] = query.queryKey;
  if (kind === "github-link-checks" && data?.whole !== true) return "checks";
  if (state.status === "error" || data?.kept === true) return "unsettled";
  if (kind === "github-link-checks") return undefined;
  const notice = pullNotice(client, query.queryKey);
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

interface MountedRead {
  users: number;
  requested: boolean;
  attempts: number;
}

interface DueRead {
  query: Query;
  read: MountedRead;
  firstChecks: boolean;
}

const readGroups = new WeakMap<QueryClient, Map<string, GitHubReads>>();

function readGroupKey(query: Query): string {
  return queryPullId(query.queryKey) ?? query.queryHash;
}

class GitHubReads {
  readonly members = new Map<Query, MountedRead>();
  private retryAt = 0;
  private timer: number | undefined;
  private nextReadAt = Number.NEGATIVE_INFINITY;
  private firstChecksFor: string | undefined;
  private readyQueued = false;
  private running = false;

  constructor(private readonly client: QueryClient) {}

  canForget(now: number): boolean {
    return this.members.size === 0 && !this.running && this.retryAt <= now && this.nextReadAt <= now;
  }

  mount(query: Query): () => void {
    let read = this.members.get(query);
    if (read === undefined) {
      if (this.members.size === 0) {
        window.addEventListener("focus", this.onFocus);
        window.addEventListener("visibilitychange", this.onVisibility);
      }
      const stale = this.client.defaultQueryOptions({ queryKey: query.queryKey }).staleTime;
      const maxAge = typeof stale === "function" ? stale(query) : stale;
      const cachedLists = query.queryKey[0] === "github-link-checks" && query.state.data !== undefined;
      const needsRead = cachedLists
        ? query.state.isInvalidated || (pullNotice(this.client, query.queryKey)?.at ?? 0) > query.state.dataUpdatedAt
        : pullAnswerNeedsRevalidation(this.client, query.queryKey) || query.isStaleByTime(maxAge);
      read = {
        users: 0,
        requested: !isFinalGitHubProxyError(query.state.error) && needsRead,
        attempts: 0,
      };
      this.members.set(query, read);
      this.retryAt = Math.max(this.retryAt, retryNotBefore(query));
    }
    read.users++;
    this.schedule();
    return () => {
      if (--read.users !== 0) return;
      this.members.delete(query);
      if (this.members.size === 0) {
        window.removeEventListener("focus", this.onFocus);
        window.removeEventListener("visibilitychange", this.onVisibility);
      }
      this.schedule();
    };
  }

  request(query: Query): boolean {
    const read = this.members.get(query);
    if (read === undefined) return false;
    read.requested = true;
    read.attempts = 0;
    this.schedule();
    return true;
  }

  private onFocus = () => {
    if (document.visibilityState === "hidden") return;
    for (const [query, read] of this.members) {
      if (query.queryKey[0] !== "github-link-checks" && !isFinalGitHubProxyError(query.state.error)) {
        read.requested = true;
        read.attempts = 0;
      }
    }
    this.schedule();
  };

  private onVisibility = () => {
    if (document.visibilityState !== "hidden") {
      for (const [query, read] of this.members) {
        if (query.queryKey[0] !== "github-link-checks" &&
          Date.now() - query.state.dataUpdatedAt >= FIRST_WAIT_MS &&
          !isFinalGitHubProxyError(query.state.error)) read.requested = true;
      }
    }
    this.schedule();
  };

  private schedule(atDeadline = false): void {
    window.clearTimeout(this.timer);
    this.timer = undefined;
    if (this.running || document.visibilityState === "hidden") return;
    const now = Date.now();
    const nextRound = Math.min(this.nextReadAt, now + PULL_READ_INTERVAL_MS);
    const ready: DueRead[] = [];
    let wake = Number.POSITIVE_INFINITY;
    for (const [query, read] of this.members) {
      const reason = recoveryReason(this.client, query);
      const last = Math.min(Math.max(query.state.dataUpdatedAt, query.state.errorUpdatedAt), now);
      let at: number;
      if (read.requested) at = now;
      else if (reason === "checks") at = last + CHECK_INTERVAL_MS;
      else if (reason === "unsettled" && (read.attempts < MAX_REREADS || this.retryAt > last)) {
        at = last + Math.min(FIRST_WAIT_MS * 2 ** read.attempts, CHECK_INTERVAL_MS);
      } else continue;
      const firstChecks = query.queryKey[0] === "github-link-checks" && this.firstChecksFor !== undefined &&
        query.queryKey[2] === this.firstChecksFor && read.requested && last === 0;
      const due = Math.max(at, firstChecks ? now : nextRound, this.retryAt);
      wake = Math.min(wake, due);
      if (due <= now) ready.push({ query, read, firstChecks });
    }
    if (wake === Number.POSITIVE_INFINITY) return;
    if (ready.length === 0) {
      this.timer = window.setTimeout(() => this.schedule(true), Math.min(2_147_483_647, wake - now));
      return;
    }
    if (!atDeadline) {
      if (!this.readyQueued) {
        this.readyQueued = true;
        queueMicrotask(() => {
          this.readyQueued = false;
          this.schedule(true);
        });
      }
      return;
    }
    this.running = true;
    void this.read(ready).finally(() => {
      this.running = false;
      this.schedule();
    });
  }

  private async read(ready: readonly DueRead[]): Promise<void> {
    for (const { query, read, firstChecks } of ready) {
      if (document.visibilityState === "hidden" || Date.now() < this.retryAt) return;
      if (this.members.get(query) !== read) continue;
      if (firstChecks) this.firstChecksFor = undefined;
      if (!read.requested) {
        overdueCheckEvents.delete(query);
        read.attempts++;
      }
      read.requested = false;
      this.nextReadAt = Date.now() + PULL_READ_INTERVAL_MS;
      const previousHead = (query.state.data as GitHubAnswer | undefined)?.head?.sha;
      await query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
      const head = (query.state.data as GitHubAnswer | undefined)?.head?.sha;
      if (query.queryKey[0] === "github-link" && head !== undefined && head !== previousHead) {
        this.firstChecksFor = head;
      }
      this.retryAt = Math.max(this.retryAt, retryNotBefore(query));
    }
  }
}

export function isMountedGitHubRead(client: QueryClient, query: Query): boolean {
  return readGroups.get(client)?.get(readGroupKey(query))?.members.has(query) === true;
}

export function refreshMountedGitHubRead(client: QueryClient, query: Query): boolean {
  if (query.meta?.github !== true) return false;
  return readGroups.get(client)?.get(readGroupKey(query))?.request(query) === true;
}

export function useGitHubRecovery(queryKey: QueryKey, enabled: boolean): void {
  const client = useQueryClient();
  const hash = hashKey(queryKey);
  useEffect(() => {
    if (!enabled) return;
    const query = client.getQueryCache().get(hash);
    if (query === undefined) return;
    let groups = readGroups.get(client);
    if (groups === undefined) {
      groups = new Map();
      readGroups.set(client, groups);
    }
    for (const [key, group] of groups) {
      if (group.canForget(Date.now())) groups.delete(key);
    }
    const key = readGroupKey(query);
    let group = groups.get(key);
    if (group === undefined) {
      group = new GitHubReads(client);
      groups.set(key, group);
    }
    return group.mount(query);
  }, [client, enabled, hash]);
}
