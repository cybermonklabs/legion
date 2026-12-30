import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import {
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import { useEffect } from "react";
import { ApiError, isFinalGitHubProxyError, retryAfterDelayMs } from "./client";

const PULL_READ_INTERVAL_MS = 30_000;
const CHECK_INTERVAL_MS = 300_000;
const ISSUE_READ_INTERVAL_MS = 1_000;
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
  readonly verifyPending?: boolean;
  readonly checkAtFloor?: boolean;
  readonly noticeGeneration?: number | undefined;
  readonly retryAt?: number;
  readonly pull_request?: object;
}

const pageNotices = new WeakMap<QueryClient, Map<string, PullNotice>>();
const overdueCheckEvents = new WeakMap<Query, { previousHead: string; expires: number }>();
const missedNotices = new WeakSet<Query>();
const acceptedExpectations = new WeakMap<
  Query,
  { at: number | undefined; head?: string; state?: string }
>();
const nextCheckAt = new WeakMap<Query, number>();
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
  return address?.kind === "pull"
    ? pullId(`${address.owner}/${address.name}`, address.number)
    : undefined;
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
      expectedAt:
        expected.head === undefined && expected.state === undefined ? prior?.expectedAt : at,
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
  if (expected !== undefined && !satisfied && previousHead !== expected && expected !== head)
    return false;
  if (previousHead !== undefined) {
    overdueCheckEvents.set(query, { previousHead, expires: Date.now() + RECENT_HEAD_MS });
  }
  return true;
}

export function acceptGitHubPull(
  client: QueryClient,
  queryKey: QueryKey,
  observed: PullExpectation
): void {
  const query = client.getQueryCache().find({ queryKey, exact: true });
  const notice = pullNotice(client, queryKey);
  if (query === undefined || notice === undefined) return;
  const prior = acceptedExpectations.get(query);
  const accepted =
    prior?.at === notice.expectedAt && prior !== undefined ? prior : { at: notice.expectedAt };
  if (observed.head !== undefined && observed.head === notice.expected.head)
    accepted.head = observed.head;
  if (observed.state !== undefined && observed.state === notice.expected.state)
    accepted.state = observed.state;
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
  return (
    Date.now() - notice.at < RECENT_NOTICE_MS ||
    (client.getQueryState(queryKey)?.dataUpdatedAt ?? 0) < notice.at
  );
}

export function githubRecordNotice(client: QueryClient, queryKey: QueryKey) {
  const ci = pullNotice(client, queryKey)?.ci;
  return ci?.head === queryKey[2] ? ci : undefined;
}

export function githubRetryAt(response: Response): number | undefined {
  const delay = retryAfterDelayMs(response.headers.get("Retry-After"));
  return delay === undefined ? undefined : Date.now() + delay;
}

function recoveryReason(
  client: QueryClient,
  query: Query
): "checks" | "unsettled" | "floor" | undefined {
  const state = query.state;
  const data = state.data as GitHubAnswer | undefined;
  if (isFinalGitHubProxyError(state.error)) return undefined;
  const [kind] = query.queryKey;
  if (kind === "github-link-checks") {
    const notice = githubRecordNotice(client, query.queryKey);
    if (
      data?.checkAtFloor === true &&
      (notice === undefined || notice.generation === data.noticeGeneration)
    )
      return "floor";
    if (data?.verifyPending === true && state.status !== "error") return "floor";
  }
  if (kind === "github-link-checks" && data?.whole !== true) return "checks";
  if (state.status === "error" || data?.kept === true) return "unsettled";
  if (kind === "github-link-checks") return undefined;
  const notice = pullNotice(client, query.queryKey);
  if (data === undefined) return undefined;
  const expected = notice?.expected;
  const accepted = acceptedExpectations.get(query);
  const acceptance = accepted?.at === notice?.expectedAt ? accepted : undefined;
  const observed = data.merged ? "merged" : data.state;
  if (
    (kind === "github-link" &&
      expected?.head !== undefined &&
      expected.head !== acceptance?.head &&
      expected.head !== data.head?.sha) ||
    (expected?.state !== undefined &&
      expected.state !== acceptance?.state &&
      expected.state !== observed)
  )
    return "unsettled";
  const probe = overdueCheckEvents.get(query);
  if (probe !== undefined && probe.expires > Date.now() && probe.previousHead === data.head?.sha) {
    return "unsettled";
  }
  return undefined;
}

function retryNotBefore(query: Query): number {
  const error = query.state.error;
  const errorRetry =
    error instanceof ApiError && error.retryAfterMs !== undefined
      ? query.state.errorUpdatedAt + error.retryAfterMs
      : 0;
  const keptRetry = (query.state.data as GitHubAnswer | undefined)?.retryAt ?? 0;
  return Math.max(errorRetry, keptRetry);
}

interface MountedRead {
  users: number;
  requestedAt: number | undefined;
  attempts: number;
  isPull: boolean;
}

interface DueRead {
  query: Query;
  read: MountedRead;
  dueAt: number;
}

const readGroups = new WeakMap<QueryClient, Map<string, GitHubReads>>();

function readGroupKey(query: Query): string {
  return queryPullId(query.queryKey) ?? query.queryHash;
}

class GitHubReads {
  readonly members = new Map<Query, MountedRead>();
  private readonly lastReadStarted = new Map<QueryKey[0], number>();
  private retryAt = 0;
  private timer: number | undefined;
  private readyQueued = false;
  private running = false;

  constructor(private readonly client: QueryClient) {}

  canForget(now: number): boolean {
    return (
      this.members.size === 0 &&
      !this.running &&
      this.retryAt <= now &&
      Array.from(this.lastReadStarted.values()).every((at) => at + PULL_READ_INTERVAL_MS <= now)
    );
  }

  mount(query: Query, isPull: boolean): () => void {
    let read = this.members.get(query);
    if (read === undefined) {
      if (this.members.size === 0) {
        window.addEventListener("focus", this.onFocus);
        window.addEventListener("visibilitychange", this.onVisibility);
      }
      const stale = this.client.defaultQueryOptions({ queryKey: query.queryKey }).staleTime;
      const maxAge = typeof stale === "function" ? stale(query) : stale;
      const cachedLists =
        query.queryKey[0] === "github-link-checks" && query.state.data !== undefined;
      const needsRead = cachedLists
        ? query.state.isInvalidated ||
          (pullNotice(this.client, query.queryKey)?.at ?? 0) > query.state.dataUpdatedAt
        : pullAnswerNeedsRevalidation(this.client, query.queryKey) || query.isStaleByTime(maxAge);
      read = {
        users: 0,
        requestedAt:
          !isFinalGitHubProxyError(query.state.error) && needsRead ? Date.now() : undefined,
        attempts: 0,
        isPull,
      };
      this.members.set(query, read);
      this.retryAt = Math.max(this.retryAt, retryNotBefore(query));
    }
    read.isPull ||= isPull;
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
    read.requestedAt ??= Date.now();
    read.attempts = 0;
    this.schedule();
    return true;
  }

  private onFocus = () => {
    if (document.visibilityState === "hidden") return;
    for (const [query, read] of this.members) {
      if (
        query.queryKey[0] !== "github-link-checks" &&
        !isFinalGitHubProxyError(query.state.error)
      ) {
        read.requestedAt ??= Date.now();
        read.attempts = 0;
      }
    }
    this.schedule();
  };

  private onVisibility = () => {
    if (document.visibilityState !== "hidden") {
      for (const [query, read] of this.members) {
        if (
          query.queryKey[0] !== "github-link-checks" &&
          Date.now() - query.state.dataUpdatedAt >= PULL_READ_INTERVAL_MS &&
          !isFinalGitHubProxyError(query.state.error)
        )
          read.requestedAt ??= Date.now();
      }
    }
    this.schedule();
  };

  recordReadStart(queryKey: QueryKey): void {
    this.lastReadStarted.set(queryKey[0], Date.now());
  }

  private readNotBefore(query: Query, read: MountedRead): number {
    const last = this.lastReadStarted.get(query.queryKey[0]) ?? Number.NEGATIVE_INFINITY;
    const isPull =
      read.isPull || Boolean((query.state.data as GitHubAnswer | undefined)?.pull_request);
    return last + (isPull ? PULL_READ_INTERVAL_MS : ISSUE_READ_INTERVAL_MS);
  }

  private matchesCurrentHead([kind, address, head]: QueryKey): boolean {
    return (
      kind !== "github-link-checks" ||
      this.client.getQueryData<GitHubAnswer>(["github-link", address])?.head?.sha === head
    );
  }

  private schedule(atDeadline = false): void {
    window.clearTimeout(this.timer);
    this.timer = undefined;
    if (this.running || document.visibilityState === "hidden") return;
    const now = Date.now();
    const ready: DueRead[] = [];
    let wake = Number.POSITIVE_INFINITY;
    for (const [query, read] of this.members) {
      if (!this.matchesCurrentHead(query.queryKey)) continue;
      const reason = recoveryReason(this.client, query);
      const last = Math.min(Math.max(query.state.dataUpdatedAt, query.state.errorUpdatedAt), now);
      let dueAt = read.requestedAt ?? Number.POSITIVE_INFINITY;
      if (reason === "floor") {
        dueAt = Math.min(dueAt, last);
      } else if (reason === "checks" && last > 0) {
        dueAt = Math.min(dueAt, nextCheckAt.get(query) ?? last + CHECK_INTERVAL_MS);
      } else if (
        read.requestedAt === undefined &&
        reason === "unsettled" &&
        (read.attempts < MAX_REREADS || this.retryAt > last)
      ) {
        dueAt = last + Math.min(PULL_READ_INTERVAL_MS * 2 ** read.attempts, CHECK_INTERVAL_MS);
      }
      const readAt = Math.max(dueAt, this.readNotBefore(query, read), this.retryAt);
      wake = Math.min(wake, readAt);
      if (readAt <= now) ready.push({ query, read, dueAt });
    }
    if (wake === Number.POSITIVE_INFINITY) return;
    if (ready.length === 0) {
      this.timer = window.setTimeout(
        () => this.schedule(true),
        Math.min(2_147_483_647, wake - now)
      );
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
    for (const { query, read, dueAt } of ready) {
      if (document.visibilityState === "hidden" || Date.now() < this.retryAt) return;
      if (this.members.get(query) !== read || !this.matchesCurrentHead(query.queryKey)) continue;
      if (Date.now() < this.readNotBefore(query, read)) continue;
      const atFloor = recoveryReason(this.client, query) === "floor";
      if (read.requestedAt === undefined) {
        overdueCheckEvents.delete(query);
        read.attempts++;
      }
      read.requestedAt = undefined;
      this.recordReadStart(query.queryKey);
      await query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
      if (query.queryKey[0] === "github-link-checks" && !atFloor) {
        const skippedSlots = Math.floor(Math.max(0, Date.now() - dueAt) / CHECK_INTERVAL_MS);
        nextCheckAt.set(query, dueAt + (skippedSlots + 1) * CHECK_INTERVAL_MS);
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

export function recordGitHubCheckListRead(client: QueryClient, queryKey: QueryKey): void {
  const key = queryPullId(queryKey);
  if (key !== undefined) readGroups.get(client)?.get(key)?.recordReadStart(queryKey);
}

export function useGitHubRecovery(queryKey: QueryKey, enabled: boolean, isPull: boolean): void {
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
    return group.mount(query, isPull);
  }, [client, enabled, hash, isPull]);
}
