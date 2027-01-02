import {
  type Actor,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  DISPATCH_ASKS_HEADER,
  type DispatchEvent,
  type GatedStep,
  type InboxThreadKind,
} from "@legion/contracts";
import type { paths as HookPaths } from "@legion/contracts/dispatch-api-test-hooks";
import type {
  AskRewriteAnswer,
  IssuePatchAnswerWithWriteAdvice,
  StatusChangeAnswer,
} from "@legion/contracts/dispatch-api-v2";
import { DISPATCH_ASK_QUESTION_MAX_UNITS } from "@legion/contracts/dispatch-tools";
import { type IssueStatus, isIssueStatus } from "@legion/contracts/dispatch-tools-constants";
import { everyRow } from "@legion/contracts/whole-list";
import type { Cookie } from "@playwright/test";
import {
  type Answer,
  type Body,
  type Op,
  type PathParams,
  type PathsOf,
  type paths,
  type Query,
  type QueryParams,
  type RequestBody,
  type Result,
  repoParams,
  routeUrl,
} from "../web/src/api/paths";
import { recordRepositoryIds } from "./fake-github-helpers";
import { baseUrlOf } from "./harness-ports";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import {
  cookieHeader,
  forgetVerifiedSessions,
  verifiedPersonOf,
  verifiedSessionCookies,
} from "./verified-identity";

export const baseUrl = baseUrlOf();
export const dashboardOrigin = new URL(baseUrl).origin;
export const e2eAgentToken = process.env.PLAYWRIGHT_BASE_URL
  ? (process.env.E2E_AGENT_TOKEN ?? "e2e-token")
  : "e2e-token";

interface SessionHeaders {
  Cookie: string;
  Origin: string;
}

const seedActor: Actor = { kind: "session", id: "e2e-seed" };

interface ApiOptions {
  actor?: Actor;
  as?: "agent" | "user";
  baseUrl?: string;
  idempotencyKey?: string;
  login?: string;
  token?: string;
  process?: DispatchProcess;
  session?: SessionHeaders;
  signal?: AbortSignal;
  redirect?: RequestInit["redirect"];
  expectedStatus?: number;
  headers?: Readonly<Record<string, string>>;
}

export const sessionCookieName = "dsession";

export function devSignInPath(login: string): string {
  return `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
}

function sessionSetCookie(response: Response): string | undefined {
  return response.headers
    .getSetCookie()
    .find((header) => header.startsWith(`${sessionCookieName}=`));
}

export function sessionCookieFrom(response: Response): string | undefined {
  return sessionSetCookie(response)?.split(";")[0];
}

const sameSiteValues: Record<string, Cookie["sameSite"]> = {
  lax: "Lax",
  none: "None",
  strict: "Strict",
};

function sessionCookieOf(response: Response, from: URL): Cookie | undefined {
  const setCookie = sessionSetCookie(response);
  if (setCookie === undefined) {
    return undefined;
  }
  const [pair, ...attributes] = setCookie.split(";");
  const assigned = pair.indexOf("=");
  const cookie: Cookie = {
    domain: from.hostname,
    expires: -1,
    httpOnly: false,
    name: pair.slice(0, assigned),
    path: "/",
    sameSite: "Lax",
    secure: false,
    value: pair.slice(assigned + 1),
  };
  for (const attribute of attributes) {
    const equals = attribute.indexOf("=");
    const name = (equals === -1 ? attribute : attribute.slice(0, equals)).trim().toLowerCase();
    const value = equals === -1 ? "" : attribute.slice(equals + 1).trim();
    if (name === "domain") cookie.domain = value;
    else if (name === "path") cookie.path = value;
    else if (name === "max-age") cookie.expires = Math.floor(Date.now() / 1000) + Number(value);
    else if (name === "httponly") cookie.httpOnly = true;
    else if (name === "secure") cookie.secure = true;
    else if (name === "samesite") cookie.sameSite = sameSiteValues[value.toLowerCase()] ?? "Lax";
  }
  return cookie;
}

export function devSignInError(login: string, status: number, responseText: string): Error {
  return new Error(`dev sign-in as ${login} failed: ${status} ${responseText}`);
}

export const resetLogins: readonly string[] = ["alice", "bob"];

interface CachedSession {
  cookie: Promise<Cookie>;
  login: string;
  atGenerationZero: boolean;
}

const sessionCookies = new Map<string, CachedSession>();

async function fetchDevSession(login: string, mint: URL, init: RequestInit): Promise<Cookie> {
  const response = await fetch(mint, { ...init, redirect: "manual" });
  const cookie = sessionCookieOf(response, mint);
  if (response.status !== 302 || cookie === undefined) {
    throw devSignInError(login, response.status, await response.text());
  }
  await response.body?.cancel();
  return cookie;
}

export async function devSessionHeaders(
  login: string,
  origin: string,
  signal: AbortSignal
): Promise<SessionHeaders> {
  const cookie = await fetchDevSession(login, new URL(devSignInPath(login), origin), { signal });
  return { Cookie: `${cookie.name}=${cookie.value}`, Origin: origin };
}

export function sessionCookie(login: string, target?: DispatchProcess): Promise<Cookie> {
  const key = `${target ?? ""} ${login}`;
  const cached = sessionCookies.get(key);
  if (cached !== undefined) {
    return cached.cookie;
  }
  const mint = new URL(devSignInPath(login), baseUrl);
  const session: CachedSession = {
    atGenerationZero: false,
    cookie: fetchDevSession(login, mint, {
      headers: target === undefined ? {} : pinnedTo(target),
    }).then((cookie) => {
      session.atGenerationZero = cookie.value.split(".")[2] === "0";
      return cookie;
    }),
    login,
  };
  sessionCookies.set(key, session);
  session.cookie.catch(() => {
    if (sessionCookies.get(key) === session) {
      sessionCookies.delete(key);
    }
  });
  return session.cookie;
}

const reusedSignIns = new Set<string>();

export function reusableSessionCookie(login: string): Promise<Cookie> | undefined {
  if (!resetLogins.includes(login) || reusedSignIns.has(login)) {
    return undefined;
  }
  reusedSignIns.add(login);
  return sessionCookie(login);
}

export function forgetSessions(): void {
  for (const [key, session] of sessionCookies) {
    if (!resetLogins.includes(session.login) || !session.atGenerationZero) {
      sessionCookies.delete(key);
    }
  }
  reusedSignIns.clear();
  forgetVerifiedSessions();
}

export async function userHeaders(
  login = "alice",
  target?: DispatchProcess
): Promise<Record<string, string>> {
  if (harnessSignIn === "oidc") {
    const cookies = await verifiedSessionCookies(verifiedPersonOf(login), target);
    return { Cookie: cookieHeader(cookies), Origin: dashboardOrigin };
  }
  const cookie = await sessionCookie(login, target);
  return { Cookie: `${cookie.name}=${cookie.value}`, Origin: dashboardOrigin };
}

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string
  ) {
    super(message);
  }
}

async function requestResponse(
  path: string,
  method: string,
  body?: object,
  options: ApiOptions = {}
): Promise<Response> {
  const as = options.as ?? "user";
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  const payload =
    body === undefined
      ? undefined
      : as === "agent"
        ? { ...body, actor: options.actor ?? seedActor }
        : body;

  if (as === "agent") {
    headers.Authorization = `Bearer ${options.token ?? e2eAgentToken}`;
  } else {
    const session = options.session ?? (await userHeaders(options.login, options.process));
    Object.assign(headers, session);
  }
  if (options.idempotencyKey !== undefined) {
    headers["Idempotency-Key"] = options.idempotencyKey;
  }
  if (options.process !== undefined) Object.assign(headers, pinnedTo(options.process));
  if (options.headers !== undefined) Object.assign(headers, options.headers);

  const response = await fetch(new URL(path, options.baseUrl ?? baseUrl), {
    body: payload === undefined ? undefined : JSON.stringify(payload),
    headers,
    method,
    signal: options.signal,
    redirect: options.redirect,
  });

  if (
    !response.ok ||
    (options.expectedStatus !== undefined && response.status !== options.expectedStatus)
  ) {
    const text = await response.text();
    let code = "";
    try {
      const answer: unknown = JSON.parse(text);
      if (
        typeof answer === "object" &&
        answer !== null &&
        "code" in answer &&
        typeof answer.code === "string"
      ) {
        code = answer.code;
      }
    } catch {}
    throw new ApiError(
      response.status,
      code,
      `${method} ${path} failed: ${response.status} ${text}`
    );
  }
  return response;
}

async function request<T>(
  path: string,
  method: string,
  body?: object,
  options: ApiOptions = {}
): Promise<T> {
  const response = await requestResponse(path, method, body, options);

  return (response.status === 204 ? undefined : await response.json()) as T;
}

type ArgsOf<O> = {
  body?: RequestBody<O> & object;
  query?: QueryParams<O> & object;
} & ([keyof PathParams<O>] extends [never]
  ? { params?: Record<never, never> }
  : { params: PathParams<O> & object });

type CallArgs<P extends keyof paths, M extends string> = ArgsOf<Op<P, M>>;

function send<T>(
  pattern: string,
  method: string,
  args: { body?: object; params?: object; query?: object },
  options: ApiOptions
): Promise<T> {
  return request<T>(
    routeUrl(pattern, args.params ?? {}, args.query ?? {}),
    method,
    args.body,
    options
  );
}

function get<P extends PathsOf<"get">>(
  pattern: P,
  args: CallArgs<P, "get">,
  options: ApiOptions = {}
): Promise<Result<P, "get">> {
  return send(pattern, "GET", args, options);
}

function getAnswering<T, P extends PathsOf<"get">>(
  pattern: P,
  args: CallArgs<P, "get">,
  options: ApiOptions = {}
): Promise<T> {
  return send(pattern, "GET", args, options);
}

function post<P extends PathsOf<"post">>(
  pattern: P,
  args: CallArgs<P, "post">,
  options: ApiOptions = {}
): Promise<Result<P, "post">> {
  return send(pattern, "POST", args, options);
}

function putAnswering<T, P extends PathsOf<"put">>(
  pattern: P,
  args: CallArgs<P, "put">,
  options: ApiOptions
): Promise<T> {
  return send(pattern, "PUT", args, options);
}

function put<P extends PathsOf<"put">>(
  pattern: P,
  args: CallArgs<P, "put">,
  options: ApiOptions = {}
): Promise<Result<P, "put">> {
  return send(pattern, "PUT", args, options);
}

function patch<P extends PathsOf<"patch">>(
  pattern: P,
  args: CallArgs<P, "patch">,
  options: ApiOptions = {}
): Promise<Result<P, "patch">> {
  return send(pattern, "PATCH", args, options);
}

function patchAnswering<T, P extends PathsOf<"patch">>(
  pattern: P,
  args: CallArgs<P, "patch">,
  options: ApiOptions
): Promise<T> {
  return send(pattern, "PATCH", args, options);
}

function del<P extends PathsOf<"delete">>(
  pattern: P,
  args: CallArgs<P, "delete">,
  options: ApiOptions = {}
): Promise<Result<P, "delete">> {
  return send(pattern, "DELETE", args, options);
}

type HookPathsOf<M extends string> = {
  [P in keyof HookPaths]: HookPaths[P] extends { [K in M]: infer O }
    ? O extends never
      ? never
      : P
    : never;
}[keyof HookPaths];

type HookOp<P extends keyof HookPaths, M extends string> = HookPaths[P] extends {
  [K in M]: infer O;
}
  ? O
  : never;

type HookBody<P extends keyof HookPaths, M extends string> = RequestBody<HookOp<P, M>>;

function postHook<P extends HookPathsOf<"post">>(
  pattern: P,
  args: ArgsOf<HookOp<P, "post">>,
  options: ApiOptions = {}
): Promise<Answer<HookOp<P, "post">>> {
  return send(pattern, "POST", args, options);
}

export function getDashboardBuilds(options: ApiOptions = {}) {
  return get("/api/v2/dashboard-builds", {}, options);
}

export function createProject(input: Body<"/api/v2/projects", "post">, options: ApiOptions = {}) {
  return post("/api/v2/projects", { body: input }, options);
}

export function setGatedSteps(
  project: string,
  steps: GatedStep[],
  options: ApiOptions = { as: "agent" }
): Promise<{ project: string; steps: GatedStep[] }> {
  return request<{ project: string; steps: GatedStep[] }>(
    `/api/v1/projects/${encodeURIComponent(project)}/gated-steps`,
    "PUT",
    { steps },
    options
  );
}

export function putProjectDefaultRepository(
  project: string,
  repo: string | null,
  options: ApiOptions = {}
) {
  return patch(
    "/api/v2/projects/{key}",
    { body: { default_repository: repo }, params: { key: project } },
    options
  );
}

export function putProjectAccessPerson(project: string, email: string, options: ApiOptions = {}) {
  return put(
    "/api/v2/projects/{key}/access/persons/{email}",
    { params: { email, key: project } },
    options
  );
}

export async function mintAgentToken(name: string, login: string): Promise<string> {
  const minted = await post("/api/v2/me/agent-tokens", { body: { name } }, { login });
  return minted.token;
}

const EVERY_ROW = { limit: 200 } as const;

const LIST_KEPT_CHANGING = "This list kept changing while it was read. Try again.";

function counted<Page extends { total: number | null }>(page: Page): Page & { total: number } {
  const total: number | null = page.total;
  if (total === null) throw new Error("the page names no total of its list");
  return { ...page, total };
}

type OpenAsk = NonNullable<Result<"/api/v2/issues/{key}", "get">["open_asks"]>[number];

function openAskOf(ask: OpenAsk) {
  const { multiple, options, question, urgency } = ask;
  if (
    multiple === undefined ||
    options === undefined ||
    question === undefined ||
    urgency === undefined
  ) {
    throw new Error(`the read of ask ${ask.id} lacks its question, options, multiple or urgency`);
  }
  return { ...ask, multiple, options, question, urgency };
}

export async function getIssue(key: string, options: ApiOptions = {}) {
  const { open_asks, progress, reach, ...issue } = await get(
    "/api/v2/issues/{key}",
    {
      params: { key },
      query: {
        include: [
          "approval_gate",
          "blocks",
          "children",
          "comment_count",
          "conversation_nodes",
          "design_gates",
          "open_asks",
          "plan_needs",
          "progress",
          "pull_request",
          "reach",
          "referenced_by_count",
        ],
      },
    },
    options
  );
  if (open_asks === undefined || progress === undefined || reach === undefined) {
    throw new Error(`${key}'s read lacks its open asks, its progress or its reach`);
  }
  return { ...issue, ...reach, open_asks: open_asks.map(openAskOf), progress };
}

export async function getIssueAtCut(key: string, asOf: string, options: ApiOptions = {}) {
  const { progress, ...issue } = await get(
    "/api/v2/issues/{key}",
    { params: { key }, query: { as_of: asOf, include: ["progress"] } },
    options
  );
  if (progress === undefined) throw new Error(`${key}'s read at ${asOf} lacks its progress`);
  return { ...issue, progress };
}

export async function getIssueDecisions(key: string, options: ApiOptions = {}) {
  let read: Result<"/api/v2/issues/{key}/decisions", "get"> | undefined;
  const decisions = await everyRow(
    async (page) => {
      read = await get(
        "/api/v2/issues/{key}/decisions",
        { params: { key }, query: { ...page, include: ["entries", "open_questions"] } },
        options
      );
      return read;
    },
    (decision) => decision.ref,
    LIST_KEPT_CHANGING
  );
  if (read?.entries === undefined) throw new Error(`${key}'s read lacks its decision entries`);
  const { document, entries, index_owed, open_questions } = read;
  return { decisions, document, entries, index_owed, open_questions };
}

export async function getIssueLegion(key: string, options: ApiOptions = {}) {
  const { legion } = await get(
    "/api/v2/issues/{key}",
    { params: { key }, query: { exclude: ["artifacts"], include: ["legion"] } },
    options
  );
  if (legion === undefined) throw new Error(`${key}'s read carries no Legion state`);
  return legion;
}

export async function getIssueEvents(
  key: string,
  {
    after,
    before,
    limit,
    order,
  }: { after?: number; before?: number; limit?: number; order?: "desc" } = {},
  options: ApiOptions = {}
): Promise<DispatchEvent[]> {
  const { items } = await getAnswering<
    { items: DispatchEvent[] | null },
    "/api/v2/issues/{key}/events"
  >(
    "/api/v2/issues/{key}/events",
    {
      params: { key },
      query: {
        after: after?.toString(),
        before: before?.toString(),
        limit,
        sort: order === "desc" ? "-seq" : undefined,
      },
    },
    options
  );
  return items ?? [];
}

function issueStatus(status: string): IssueStatus {
  if (!isIssueStatus(status)) throw new Error(`no issue has the status ${status}`);
  return status;
}

type IssueChanges = Omit<
  Body<"/api/v2/issues/{key}", "patch">,
  | "check_in"
  | "dry_run"
  | "include_children"
  | "include_parent"
  | "milestones"
  | "status"
  | "unlink_children"
>;

export async function patchIssue(
  key: string,
  { status, ...changes }: IssueChanges & { status?: string },
  options: ApiOptions = {}
) {
  const answer = await patchAnswering<IssuePatchAnswerWithWriteAdvice, "/api/v2/issues/{key}">(
    "/api/v2/issues/{key}",
    {
      body: status === undefined ? changes : { ...changes, status: issueStatus(status) },
      params: { key },
    },
    options
  );
  if (typeof changes.repo === "string") await recordRepositoryIds([changes.repo]);
  return answer;
}

const RESUMING_STATUS_CHANGE = { include_parent: true } as const;

export function changeIssueStatus(
  key: string,
  input: {
    dry_run?: boolean;
    include_children?: boolean;
    status: string;
    unlink_children?: boolean;
  },
  options: ApiOptions = {}
) {
  const { dry_run, include_children, status, unlink_children } = input;
  return patchAnswering<StatusChangeAnswer, "/api/v2/issues/{key}">(
    "/api/v2/issues/{key}",
    {
      body: {
        ...RESUMING_STATUS_CHANGE,
        dry_run,
        include_children,
        status: issueStatus(status),
        unlink_children,
      },
      params: { key },
    },
    options
  );
}

export function recordCheckResult(
  issue: string,
  input: Body<"/api/v2/issues/{key}/results", "post">,
  options: ApiOptions = { as: "agent" }
) {
  return post("/api/v2/issues/{key}/results", { body: input, params: { key: issue } }, options);
}

export function recordDeploy(input: Body<"/api/v2/deploys", "post">, options: ApiOptions = {}) {
  return post("/api/v2/deploys", { body: input }, options);
}

export function retractCheckResult(
  id: string,
  { reason }: { reason: string },
  options: ApiOptions = { as: "agent" }
) {
  return put(
    "/api/v2/results/{id}/state",
    { body: { reason, state: "retracted" }, params: { id } },
    options
  );
}

export async function getIssueResults(issue: string, options: ApiOptions = {}) {
  const checks = await everyRow(
    (page) => get("/api/v2/issues/{key}/checks", { params: { key: issue }, query: page }, options),
    (check) => check.block_id,
    LIST_KEPT_CHANGING
  );
  return { checks };
}

export function setNewIssueSettings(
  input: HookBody<"/api/v1/settings/new-issue/_test", "post">,
  options: ApiOptions = {}
) {
  return postHook("/api/v1/settings/new-issue/_test", { body: input }, options);
}

export function getIssueCoverage(issue: string, options: ApiOptions = {}) {
  return get("/api/v2/issues/{key}/coverage", { params: { key: issue } }, options);
}

export function listIssues(project: string, options: ApiOptions = {}) {
  return everyRow(
    async (page) =>
      counted(await get("/api/v2/issues", { query: { project: [project], ...page } }, options)),
    (issue) => issue.key,
    LIST_KEPT_CHANGING
  );
}

export async function listPriorities(options: ApiOptions = {}) {
  return (await get("/api/v2/priorities", { query: EVERY_ROW }, options)).items ?? [];
}

export function createPriority(
  input: Body<"/api/v2/priorities", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/priorities", { body: input }, options);
}

export function patchPriority(
  id: string,
  input: Body<"/api/v2/priorities/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/priorities/{id}", { body: input, params: { id } }, options);
}

export function endPriority(id: string, options: ApiOptions = {}) {
  return del("/api/v2/priorities/{id}", { body: {}, params: { id } }, options);
}

export async function listPriorityActs(id: string, options: ApiOptions = {}) {
  const route = "/api/v2/priorities/{id}/acts";
  return (await get(route, { params: { id }, query: EVERY_ROW }, options)).items ?? [];
}

export async function getInbox(options: ApiOptions = {}) {
  const { items } = await get(
    "/api/v2/me/inbox",
    { query: { type: ["question", "decision", "approval"], waiting_on: "anyone" } },
    options
  );
  return (items ?? []).flatMap(({ ask, kind, type }) => {
    if (kind === "thread") return [];
    if (ask === undefined) throw new Error(`an Inbox ask of type ${type} carries no ask`);
    return [ask];
  });
}

export function search(query: string, options: ApiOptions = {}) {
  return get("/api/v2/search-results", { query: { q: query } }, options);
}

export function listMyAnswers(
  page: Query<"/api/v1/me/answers", "get"> = {},
  options: ApiOptions = {}
) {
  return get("/api/v1/me/answers", { query: page }, options);
}

export async function listMyReplies(
  {
    cursor,
    issue,
    kind,
    limit,
    state,
  }: {
    cursor?: string;
    issue?: string;
    kind?: readonly InboxThreadKind[];
    limit?: number;
    state?: "dismissed" | "inbox" | "unread";
  } = {},
  options: ApiOptions = {}
) {
  const filters = {
    before: cursor,
    issue,
    kind: kind === undefined ? undefined : [...kind],
    state,
  };
  if (state === "dismissed") {
    if (limit !== undefined) throw new Error("a read of dismissed threads takes no limit");
    const { as_of, items } = await get(
      "/api/v2/me/threads",
      { query: { ...filters, ...EVERY_ROW } },
      options
    );
    const rows = items ?? [];
    const last = rows.length === EVERY_ROW.limit ? rows.at(-1) : undefined;
    return {
      as_of,
      next_cursor: last === undefined ? undefined : `${last.dismissed_at},${last.thread_id}`,
      rows,
      total: rows.length,
    };
  }
  if (limit !== undefined) {
    const { as_of, items, total } = counted(
      await get("/api/v2/me/threads", { query: { ...filters, limit } }, options)
    );
    return { as_of, next_cursor: undefined, rows: items ?? [], total };
  }
  let readAt = "";
  const rows = await everyRow(
    async (page) => {
      const read = counted(
        await get("/api/v2/me/threads", { query: { ...filters, ...page } }, options)
      );
      readAt = read.as_of;
      return read;
    },
    (thread) => thread.thread_id,
    LIST_KEPT_CHANGING
  );
  return { as_of: readAt, next_cursor: undefined, rows, total: rows.length };
}

export function markThreadRead(threadId: string, readThrough: string, options: ApiOptions = {}) {
  return patchMark("thread", threadId, { read_through: readThrough }, options);
}

type MarksPatch = Body<"/api/v2/me/marks", "patch">;

type MarkItem = NonNullable<MarksPatch["items"]>[number] & { id: string };

type InboxDismissal =
  | { dismiss_through: string; issue?: string; kind?: InboxThreadKind[] }
  | { restore: true; threads: readonly string[] }
  | {
      seen_replies: Readonly<Record<string, { version?: number }>>;
      threads: readonly string[];
    };

function restoredMark(row: string): MarkItem {
  const id = row.slice(row.indexOf(":") + 1);
  if (row.startsWith("reply:")) return { dismissed: false, id, kind: "thread" };
  if (row.startsWith("agent:")) return { dismissed: false, id, kind: "message" };
  throw new Error(`${row} names no Inbox thread`);
}

function dismissedMark(row: string, version: number | undefined): MarkItem {
  if (!row.startsWith("reply:") || version === undefined) {
    throw new Error(`${row} names no Inbox thread at a version`);
  }
  return { dismissed: true, id: row.slice("reply:".length), kind: "thread", version };
}

function dismissalMarks(input: InboxDismissal): MarksPatch {
  if ("dismiss_through" in input) {
    const { dismiss_through, ...filter } = input;
    return { filter, set: { dismissed_through: dismiss_through } };
  }
  if ("restore" in input) return { items: input.threads.map((row) => restoredMark(row)) };
  return {
    items: input.threads.map((row) => dismissedMark(row, input.seen_replies[row]?.version)),
  };
}

export async function dismissInbox(input: InboxDismissal, options: ApiOptions = {}) {
  const { updated } = await patch("/api/v2/me/marks", { body: dismissalMarks(input) }, options);
  return { dismissed: updated };
}

export function snoozeAsk(id: string, snoozedUntil: string | null, options: ApiOptions = {}) {
  return patch(
    "/api/v2/me/marks/{kind}/{id}",
    { body: { snoozed_until: snoozedUntil }, params: { id, kind: "ask" } },
    options
  );
}

export function listAgents(options: ApiOptions = {}) {
  return everyRow(
    (page) => get("/api/v2/agents", { query: page }, options),
    (agent) => agent.session_id,
    LIST_KEPT_CHANGING
  );
}

export async function listAgentMessages(sessionID: string, options: ApiOptions = {}) {
  const threads = await everyRow(
    (page) =>
      get(
        "/api/v2/agents/{session_id}/messages",
        { params: { session_id: sessionID }, query: page },
        options
      ),
    (thread) => thread.id,
    LIST_KEPT_CHANGING
  );
  return threads.map(({ replies, unread, ...message }) => ({ message, replies, unread }));
}

export async function listAgentComments(sessionID: string, options: ApiOptions = {}) {
  const rows = await everyComment(
    {
      agent: sessionID,
      include: ["replies", "deliveries"],
      reply_to: "none",
      sort: "-last_activity_at",
    },
    options
  );
  return rows.map((row) => ({ ...row, replies: row.replies?.map(withWords) }));
}

export function createDirectPost(sessionID: string, input: NewComment, options: ApiOptions = {}) {
  return postComment({ agent: sessionID }, input, options);
}

export function replyToDirectPost(
  commentID: string,
  input: Body<"/api/v2/deliveries/{id}/replies", "post">,
  actor: Actor,
  { followUp = false }: { followUp?: boolean } = {}
) {
  return replyToCommentDelivery(commentID, input, actor, followUp ? { follow_up: true } : {});
}

export function takeDirectPost(commentID: string, attempt: number, actor: Actor) {
  return patch(
    "/api/v2/deliveries/{id}",
    {
      body: { attempt, state: "accepted" },
      params: { id: deliveryTo(commentID, `session:${actor.id}`) },
    },
    { actor, as: "agent" }
  );
}

export async function listSessionAnswers(sessionID: string, options: ApiOptions = {}) {
  const items = await everyRow(
    (page) =>
      get(
        "/api/v2/agents/{session_id}/answers",
        { params: { session_id: sessionID }, query: page },
        options
      ),
    (item) => `${item.kind}:${item.id}`,
    LIST_KEPT_CHANGING
  );
  return { items };
}

export async function createIssue(input: Body<"/api/v1/issues", "post">, options: ApiOptions = {}) {
  const answer = await post("/api/v1/issues", { body: input }, options);
  if (typeof input.repo === "string") await recordRepositoryIds([input.repo]);
  return answer;
}

export function queueIssue(key: string) {
  return patchIssue(key, { labels: ["legion"], status: "todo" });
}

export async function seedQueued(project: string, title: string) {
  return queueIssue((await createIssue({ project, title })).key);
}

export function createAsk(
  issue: string,
  input: Body<"/api/v1/issues/{key}/asks", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/issues/{key}/asks", { body: input, params: { key: issue } }, options);
}

export async function seedAskWithQuestion(
  issue: string,
  input: Body<"/api/v1/issues/{key}/asks", "post">,
  options: ApiOptions = {},
  opening = "What should this test display?"
) {
  if (input.question.length <= DISPATCH_ASK_QUESTION_MAX_UNITS) {
    return createAsk(issue, input, options);
  }
  const ask = await createAsk(issue, { ...input, question: opening }, options);
  return editAsk(ask.id, { question: input.question }, options);
}

export async function listIssueAsks(issue: string, options: ApiOptions = {}) {
  const answered = await get("/api/v1/issues/{key}/asks", { params: { key: issue } }, options);
  if (!Array.isArray(answered)) {
    throw new Error(
      "GET /api/v1/issues/{key}/asks answered a page where the whole list was asked for"
    );
  }
  return answered;
}

export function createProjectDocument(
  project: string,
  input: Body<"/api/v2/projects/{key}/artifacts", "post">,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/projects/{key}/artifacts",
    { body: input, params: { key: project } },
    options
  );
}

export async function createIssueArtifact(
  issue: string,
  input: Body<"/api/v2/issues/{key}/artifacts", "post">,
  options: ApiOptions = {}
) {
  const { artifact, ...uploaded } = await post(
    "/api/v2/issues/{key}/artifacts",
    { body: input, params: { key: issue } },
    options
  );
  const versions =
    artifact.version_count === 1 ? [uploaded.version] : await versionsOf(artifact.id, options);
  return { ...uploaded, artifact: { ...artifact, versions } };
}

interface FileUpload {
  bytes: Uint8Array<ArrayBuffer>;
  contentType: string;
  name: string;
}

async function postFile<P extends PathsOf<"post">>(
  pattern: P,
  params: PathParams<Op<P, "post">> & object,
  input: FileUpload,
  login: string
): Promise<Result<P, "post">> {
  const address = routeUrl(pattern, params);
  const form = new FormData();
  form.append("name", input.name);
  form.append("file", new Blob([input.bytes], { type: input.contentType }), input.name);
  const response = await fetch(new URL(address, baseUrl), {
    body: form,
    headers: await userHeaders(login),
    method: "POST",
  });
  if (!response.ok) {
    const text = await response.text();
    throw new Error(`upload ${input.name} to ${address} failed: ${response.status} ${text}`);
  }
  return (await response.json()) as Result<P, "post">;
}

export function uploadIssueFile(issue: string, input: FileUpload, login = "alice") {
  return postFile("/api/v2/issues/{key}/artifacts", { key: issue }, input, login);
}

export function uploadAgentFile(sessionID: string, input: FileUpload, login = "alice") {
  return postFile("/api/v2/agents/{session_id}/artifacts", { session_id: sessionID }, input, login);
}

export async function uploadAgentPicture(sessionID: string, name: string): Promise<string> {
  const uploaded = await uploadAgentFile(sessionID, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name,
  });
  return uploaded.artifact.slug;
}

function versionsOf(artifactID: string, options: ApiOptions) {
  return everyRow(
    (page) =>
      get("/api/v2/artifacts/{id}/versions", { params: { id: artifactID }, query: page }, options),
    (version) => String(version.number),
    LIST_KEPT_CHANGING
  );
}

export async function listIssueArtifacts(issue: string, options: ApiOptions = {}) {
  const artifacts = await everyRow(
    (page) =>
      get("/api/v2/issues/{key}/artifacts", { params: { key: issue }, query: page }, options),
    (artifact) => artifact.id,
    LIST_KEPT_CHANGING
  );
  return Promise.all(
    artifacts.map(async (artifact) => ({
      ...artifact,
      versions: await versionsOf(artifact.id, options),
    }))
  );
}

export async function getProjectArtifact(project: string, slug: string, options: ApiOptions = {}) {
  const { items } = await get(
    "/api/v2/projects/{key}/artifacts",
    { params: { key: project }, query: { issue: "none", slug } },
    options
  );
  const artifact = items?.find((item) => item.slug === slug);
  if (artifact === undefined) throw new Error(`${project} holds no artifact ${slug}`);
  return { ...artifact, versions: await versionsOf(artifact.id, options) };
}

export function createArtifactAsk(
  artifactID: string,
  input: Body<"/api/v1/artifacts/{id}/asks", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/artifacts/{id}/asks", { body: input, params: { id: artifactID } }, options);
}

export function createArtifactComment(
  artifactID: string,
  input: NewComment,
  options: ApiOptions = {}
) {
  return postComment({ artifact: artifactID }, input, options);
}

export function listArtifactComments(artifactID: string, options: ApiOptions = {}) {
  return everyComment({ artifact: artifactID, include: ["deliveries"] }, options);
}

export function editAsk(
  id: string,
  input: Body<"/api/v1/asks/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v1/asks/{id}", { body: input, params: { id } }, options);
}

export function answerAsk(
  id: string,
  input: Body<"/api/v1/asks/{id}/answer", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/asks/{id}/answer", { body: input, params: { id } }, options);
}

export async function handAskOn(
  id: string,
  login: string,
  options: ApiOptions = {}
): Promise<void> {
  await userHeaders(login);
  await put("/api/v1/asks/{id}/asked-of", { body: { asked_of: login }, params: { id } }, options);
}

export function rewriteAsk(id: string, options: ApiOptions = {}) {
  return putAnswering<AskRewriteAnswer, "/api/v2/asks/{id}/rewrite">(
    "/api/v2/asks/{id}/rewrite",
    { params: { id } },
    options
  );
}

export function rewriteAskWithInstructions(
  id: string,
  instructions: string,
  options: ApiOptions = {}
) {
  return putAnswering<AskRewriteAnswer, "/api/v2/asks/{id}/rewrite">(
    "/api/v2/asks/{id}/rewrite",
    { params: { id }, body: { instructions } },
    options
  );
}

export function defineWords(input: Body<"/api/v2/definitions", "post">, options: ApiOptions = {}) {
  return post("/api/v2/definitions", { body: input }, options);
}

export function getDefinition(id: string, options: ApiOptions = {}) {
  return get("/api/v2/definitions/{id}", { params: { id } }, options);
}

export function openModelDraft(subject: "definition" | "rewrite", id: string, options: ApiOptions) {
  const pattern: PathsOf<"get"> =
    subject === "definition" ? "/api/v2/definitions/{id}" : "/api/v2/asks/{id}/rewrite";
  return requestResponse(routeUrl(pattern, { id }), "GET", undefined, {
    ...options,
    expectedStatus: 200,
    headers: { ...options.headers, Accept: "text/event-stream" },
  });
}

export function resolveAsk(
  id: string,
  input: Body<"/api/v1/asks/{id}/resolve", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/asks/{id}/resolve", { body: input, params: { id } }, options);
}

export function declineAsk(
  id: string,
  input: Body<"/api/v1/asks/{id}/decline", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/asks/{id}/decline", { body: input, params: { id } }, options);
}

export async function keepDecision(
  artifact: string,
  block: string,
  textSha256: string,
  options: ApiOptions = {}
) {
  const { issue_key } = await get("/api/v2/artifacts/{id}", { params: { id: artifact } }, options);
  if (issue_key === null) throw new Error(`document ${artifact} belongs to no issue`);
  return put(
    "/api/v2/issues/{key}/decisions/{block_id}/state",
    {
      body: { state: "kept", text_sha256: textSha256 },
      params: { block_id: block, key: issue_key },
    },
    options
  );
}

type CommentInput = Body<"/api/v2/comments", "post">;

type NewComment = Omit<CommentInput, "agent" | "artifact" | "ask" | "issue"> & {
  ask_id?: CommentInput["ask"];
};

function postComment(
  place: Pick<CommentInput, "agent" | "artifact" | "issue">,
  { ask_id: ask, ...input }: NewComment,
  options: ApiOptions
) {
  const answers = ask != null || input.reply_to != null;
  return post("/api/v2/comments", { body: { ...input, ...(answers ? { ask } : place) } }, options);
}

export type PostedComment = Result<"/api/v2/comments", "post">;

export function createComment(issue: string, input: NewComment, options: ApiOptions = {}) {
  return postComment({ issue }, input, options);
}

async function decideSuggestion(
  id: string,
  decision: Body<"/api/v2/comments/{id}/decision", "put">["decision"],
  options: ApiOptions
) {
  const { anchor } = (await getComment(id, options)).comment;
  if (anchor === null) throw new Error(`comment ${id} stands in no document`);
  return put(
    "/api/v2/comments/{id}/decision",
    {
      body: { decision, precondition: await documentBase(anchor.artifact_id, options) },
      params: { id },
    },
    options
  );
}

export function acceptSuggestion(id: string, options: ApiOptions = {}) {
  return decideSuggestion(id, "accepted", options);
}

export function rejectSuggestion(id: string, options: ApiOptions = {}) {
  return decideSuggestion(id, "rejected", options);
}

export function resolveComment(id: string, options: ApiOptions = {}) {
  return patch("/api/v2/comments/{id}", { body: { state: "resolved" }, params: { id } }, options);
}

export function editComment(
  id: string,
  input: Body<"/api/v2/comments/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/comments/{id}", { body: input, params: { id } }, options);
}

export function deleteComment(id: string, options: ApiOptions = {}) {
  return del("/api/v2/comments/{id}", { body: {}, params: { id } }, options);
}

export function deleteArtifact(id: string, options: ApiOptions = {}) {
  return del("/api/v1/artifacts/{id}", { body: {}, params: { id } }, options);
}

export async function getCommentHistory(id: string, options: ApiOptions = {}) {
  const { deleted_at, edits } = await get(
    "/api/v2/comments/{id}",
    { params: { id }, query: { include: ["edits"] } },
    options
  );
  if (edits === undefined) throw new Error(`the read of comment ${id} lacks its edits`);
  return { deleted_at, entries: edits.items };
}

type CommentRow = Result<"/api/v2/comments", "get">["items"][number];

function withWords<Row extends Pick<CommentRow, "body" | "id">>(row: Row): Row & { body: string } {
  if (row.body === undefined) throw new Error(`comment ${row.id} came without its text`);
  return { ...row, body: row.body };
}

const MOST_COMMENTS = 5000;

async function everyComment(query: Query<"/api/v2/comments", "get">, options: ApiOptions) {
  let page = await get("/api/v2/comments", { query: { ...query, limit: MOST_COMMENTS } }, options);
  const rows = [...page.items];
  while (page.next !== null) {
    page = await request<typeof page>(page.next, "GET", undefined, options);
    rows.push(...page.items);
  }
  return rows.map(withWords);
}

export type ListedComment = Awaited<ReturnType<typeof listComments>>[number];

export function listComments(
  issue: string,
  artifact: string | undefined = undefined,
  options: ApiOptions = {}
) {
  return everyComment({ artifact, include: ["deliveries"], issue }, options);
}

export function attemptsOf(comment: Pick<CommentRow, "deliveries" | "id"> | undefined) {
  if (comment === undefined) return [];
  if (comment.deliveries === undefined) {
    throw new Error(`comment ${comment.id} came without its deliveries`);
  }
  return comment.deliveries.flatMap(({ attempts, target }) =>
    attempts.map((attempt) => ({ ...attempt, target }))
  );
}

function deliveryTo(comment: string, target: string): string {
  return `${comment}:${target}`;
}

export async function getComment(id: string, options: ApiOptions = {}) {
  const { replies, ...comment } = await get("/api/v2/comments/{id}", { params: { id } }, options);
  return { comment, replies };
}

export async function getCommentBlocks(id: string, options: ApiOptions = {}) {
  const { blocks } = await get(
    "/api/v2/comments/{id}",
    { params: { id }, query: { include: ["blocks"] } },
    options
  );
  if (blocks === undefined) throw new Error(`the read of comment ${id} lacks its blocks`);
  return blocks;
}

export function replyToCommentBlock(
  issue: string,
  comment: string,
  block: string,
  input: Omit<NewComment, "reply_to" | "reply_to_block">,
  options: ApiOptions = {}
) {
  return createComment(issue, { ...input, reply_to: comment, reply_to_block: block }, options);
}

export function getAsk(id: string, options: ApiOptions = {}) {
  return get("/api/v1/asks/{id}", { params: { id } }, options);
}

export function listMyDefinitions(
  query: Query<"/api/v2/definitions", "get"> = {},
  options: ApiOptions = {}
) {
  return get("/api/v2/definitions", { query }, options);
}

export function getReaderWords(
  login: string,
  query: Omit<Query<"/api/v2/words", "get">, "reader"> = {},
  options: ApiOptions = {}
) {
  return get("/api/v2/words", { query: { ...query, reader: login } }, { login, ...options });
}

export async function getEventLog(
  { after }: { after?: number } = {},
  options: ApiOptions = {}
): Promise<DispatchEvent[]> {
  const { items } = await getAnswering<{ items: DispatchEvent[] | null }, "/api/v2/events">(
    "/api/v2/events",
    { query: { after: after?.toString() } },
    options
  );
  return items ?? [];
}

export function listAskFollowers(id: string, options: ApiOptions = {}) {
  return get("/api/v1/asks/{id}/followers", { params: { id } }, options);
}

export function followAsk(id: string, sessionID: string, actor: Actor) {
  return put(
    "/api/v1/asks/{id}/followers/{session_id}",
    { body: {}, params: { id, session_id: sessionID } },
    { actor, as: "agent" }
  );
}

export function unfollowAsk(id: string, sessionID: string) {
  return del("/api/v1/asks/{id}/followers/{session_id}", {
    body: {},
    params: { id, session_id: sessionID },
  });
}

function asTheDashboardReadsIt(options: ApiOptions): ApiOptions {
  return { ...options, headers: { ...options.headers, [DISPATCH_ASKS_HEADER]: "1" } };
}

export function getArtifactText(id: string, options: ApiOptions = {}) {
  return get("/api/v1/artifacts/{id}/text", { params: { id } }, asTheDashboardReadsIt(options));
}

export async function documentBase(
  id: string,
  options: ApiOptions = {}
): Promise<{ readonly document: string }> {
  const { token } = await getArtifactText(id, options);
  if (token === undefined) {
    throw new Error(`document ${id} answers no document token`);
  }
  return { document: token };
}

export function markdownRoundTrip(
  input: Body<"/api/v2/markdown-round-trips", "post">,
  options: ApiOptions = { as: "agent" }
) {
  return post("/api/v2/markdown-round-trips", { body: input }, options);
}

export function getArtifactBlocks(id: string, options: ApiOptions = {}) {
  return get("/api/v1/artifacts/{id}/blocks", { params: { id } }, options);
}

export async function getDocumentQuestions(artifactID: string, options: ApiOptions = {}) {
  const rows = await everyRow(
    (page) =>
      get("/api/v2/asks", { query: { source: `artifact:${artifactID}`, ...page } }, options),
    (ask) => `${ask.id}:${ask.question_block_id}`,
    LIST_KEPT_CHANGING
  );
  const questions = rows.map(({ id, question_block_id, ref }) => {
    if (question_block_id === undefined) {
      throw new Error(`the question map of document ${artifactID} names no block for ask ${id}`);
    }
    return { ask: id, block_id: question_block_id, reference: ref };
  });
  return { questions };
}

export async function getIssueArtifactText(issue: string, slug: string, options: ApiOptions = {}) {
  const { items } = await get(
    "/api/v2/issues/{key}/artifacts",
    { params: { key: issue }, query: { include: ["text"], slug } },
    asTheDashboardReadsIt(options)
  );
  const document =
    items?.find((item) => item.slug === slug) ?? items?.find((item) => item.name === slug);
  if (document === undefined) throw new Error(`${issue} holds no artifact ${slug}`);
  const { markdown, token } = document;
  if (markdown === undefined || token === undefined) {
    throw new Error(`the read of ${issue}'s artifact ${slug} lacks its markdown or its token`);
  }
  return { ...document, markdown, token };
}

export function getArtifact(id: string, options: ApiOptions = {}) {
  return get("/api/v1/artifacts/{id}", { params: { id } }, options);
}

export function renameArtifact(
  id: string,
  input: Body<"/api/v1/artifacts/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v1/artifacts/{id}", { body: input, params: { id } }, options);
}

export async function latestVersion(id: string): Promise<number> {
  const artifact = await getArtifact(id);
  return Math.max(...(artifact.versions ?? []).map((version) => version.number));
}

export function requestApproval(
  id: string,
  input: Body<"/api/v1/artifacts/{id}/approval-requests", "post"> = {},
  options: ApiOptions = {}
) {
  return post("/api/v1/artifacts/{id}/approval-requests", { body: input, params: { id } }, options);
}

export type ApprovalRequested = Result<"/api/v1/artifacts/{id}/approval-requests", "post">;

export function withOpenedAsk(
  requested: ApprovalRequested
): ApprovalRequested & { ask: NonNullable<ApprovalRequested["ask"]> } {
  const ask = requested.ask;
  if (ask === null) {
    throw new Error(
      `the approval request on ${requested.artifact_id} version ${requested.version} opened no ask`
    );
  }
  return { ...requested, ask };
}

export function createPlanReview(
  id: string,
  version: number,
  options: ApiOptions = { as: "agent" }
) {
  return post(
    "/api/v1/artifacts/{id}/plan-reviews",
    { body: { version }, params: { id } },
    options
  );
}

export function reviewArtifact(
  id: string,
  input: Body<"/api/v1/artifacts/{id}/reviews", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/artifacts/{id}/reviews", { body: input, params: { id } }, options);
}

export function createNamedVersion(id: string, summary: string, options: ApiOptions = {}) {
  return post("/api/v1/artifacts/{id}/versions", { body: { summary }, params: { id } }, options);
}

export function getArtifactVersion(id: string, version: number, options: ApiOptions = {}) {
  return get(
    "/api/v1/artifacts/{id}/versions/{number}",
    { params: { id, number: String(version) } },
    options
  );
}

export function getArtifactVersionBlocks(id: string, version: number, options: ApiOptions = {}) {
  return get(
    "/api/v1/artifacts/{id}/versions/{number}",
    { params: { id, number: String(version) }, query: { blocks: true } },
    options
  );
}

export function editArtifact(
  id: string,
  input: Body<"/api/v1/artifacts/{id}/edits", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v1/artifacts/{id}/edits", { body: input, params: { id } }, options);
}

export function claimIssue(issue: string, options: ApiOptions = {}) {
  return put("/api/v2/issues/{key}/claim", { body: {}, params: { key: issue } }, options);
}

export function releaseClaim(issue: string, options: ApiOptions = {}) {
  return del("/api/v2/issues/{key}/claim", { body: {}, params: { key: issue } }, options);
}

export function createMessage(
  issue: string,
  input: Body<"/api/v2/issues/{key}/messages", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/issues/{key}/messages", { body: input, params: { key: issue } }, options);
}

export function createAgentMessage(
  sessionID: string,
  input: Body<"/api/v2/agents/{session_id}/messages", "post">,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/agents/{session_id}/messages",
    { body: input, params: { session_id: sessionID } },
    options
  );
}

export function createBroadcast(
  input: Body<"/api/v2/broadcasts", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/broadcasts", { body: input }, options);
}

export async function listBroadcasts(options: ApiOptions = {}) {
  return (await get("/api/v2/broadcasts", {}, options)).items ?? [];
}

export function getBroadcast(id: string, options: ApiOptions = {}) {
  return get("/api/v2/broadcasts/{id}", { params: { id } }, options);
}

export async function getMessage(issue: string, messageID: string, options: ApiOptions = {}) {
  const { replies, ...root } = await get(
    "/api/v2/messages/{id}",
    { params: { id: messageID } },
    options
  );
  if (root.issue_key !== issue) throw new Error(`${issue} holds no message ${messageID}`);
  if (root.id === messageID) return { message: root, replies };
  const message = replies?.find((reply) => reply.id === messageID);
  if (message === undefined) throw new Error(`the thread of message ${messageID} lacks it`);
  const answered = new Set([messageID]);
  const under = (replies ?? []).filter(({ id, in_reply_to }) => {
    if (in_reply_to === null || !answered.has(in_reply_to)) return false;
    answered.add(id);
    return true;
  });
  return { message, replies: under };
}

export function editMessage(
  id: string,
  input: Body<"/api/v2/messages/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/messages/{id}", { body: input, params: { id } }, options);
}

export function deleteMessage(id: string, options: ApiOptions = {}) {
  return del("/api/v2/messages/{id}", { body: {}, params: { id } }, options);
}

export function replyToMessageBlock(
  issue: string,
  message: string,
  block: string,
  input: Omit<Body<"/api/v2/issues/{key}/messages", "post">, "in_reply_to" | "in_reply_to_block">,
  options: ApiOptions = {}
) {
  return createMessage(
    issue,
    { ...input, in_reply_to: message, in_reply_to_block: block },
    options
  );
}

export function replyToMessageDelivery(
  messageID: string,
  input: Body<"/api/v2/messages/{id}/replies", "post">,
  actor: Actor,
  { followUp = false }: { followUp?: boolean } = {}
) {
  return post(
    "/api/v2/messages/{id}/replies",
    { body: input, params: { id: messageID }, query: followUp ? { follow_up: true } : {} },
    { actor, as: "agent" }
  );
}

export function reportHeldMessages(actor: Actor, count: number, reason?: string) {
  return request(
    `/api/v2/agents/${encodeURIComponent(actor.id)}`,
    "PATCH",
    { held_messages: { count, ...(reason === undefined ? {} : { reason }) } },
    { actor, as: "agent", idempotencyKey: crypto.randomUUID() }
  );
}

export function acceptAgentDelivery(messageID: string, attempt: number, actor: Actor) {
  return put(
    "/api/v2/messages/{id}/deliveries/{attempt}/state",
    { body: { state: "accepted" }, params: { attempt: String(attempt), id: messageID } },
    { actor, as: "agent" }
  );
}

export async function replyToCommentDelivery(
  commentID: string,
  input: Body<"/api/v2/deliveries/{id}/replies", "post">,
  actor: Actor,
  query: Query<"/api/v2/deliveries/{id}/replies", "post"> = {}
) {
  const answer = await post(
    "/api/v2/deliveries/{id}/replies",
    { body: input, params: { id: deliveryTo(commentID, `session:${actor.id}`) }, query },
    { actor, as: "agent" }
  );
  if (!("id" in answer)) throw new Error(`the answer stored no reply: ${JSON.stringify(answer)}`);
  return answer;
}

export function createHandoff(
  issue: string,
  phase: string,
  body: object | string,
  actor: Actor = seedActor
) {
  return post(
    "/api/v2/issues/{key}/handoffs",
    {
      body: { body: typeof body === "string" ? body : JSON.stringify(body), phase },
      params: { key: issue },
    },
    { actor, as: "agent" }
  );
}

function legionDaemonOf(issue: string): Actor {
  return { id: `legion-daemon:${issue.slice(0, issue.indexOf("-"))}`, kind: "session" };
}

export function putStep(
  issue: string,
  id: string,
  input: Body<"/api/v2/issues/{key}/steps/{id}", "put">
) {
  return put(
    "/api/v2/issues/{key}/steps/{id}",
    { body: input, params: { id, key: issue } },
    { actor: legionDaemonOf(issue), as: "agent" }
  );
}

export function putIssueRoleHolders(
  key: string,
  holders: NonNullable<Body<"/api/v2/issues/{key}/role-holder-set", "put">["holders"]>
) {
  return put(
    "/api/v2/issues/{key}/role-holder-set",
    { body: { holders }, params: { key } },
    { actor: legionDaemonOf(key), as: "agent" }
  );
}

type MarkKind = "agent" | "document" | "issue" | "thread";

function patchMark(
  kind: MarkKind,
  id: string,
  body: Body<"/api/v2/me/marks/{kind}/{id}", "patch">,
  options: ApiOptions
) {
  return patch("/api/v2/me/marks/{kind}/{id}", { body, params: { id, kind } }, options);
}

function listMarks(kind: MarkKind, options: ApiOptions) {
  return everyRow(
    (page) => get("/api/v2/me/marks", { query: { kind, ...page } }, options),
    (mark) => mark.id,
    LIST_KEPT_CHANGING
  );
}

export function putAgentState(
  sessionID: string,
  input: {
    cleared_before?: string;
    pinned?: boolean;
    read_replies?: string[];
    read_through?: string;
  },
  options: ApiOptions = {}
) {
  return patchMark("agent", sessionID, input, options);
}

export async function getAgentStates(options: ApiOptions = {}) {
  const marks = await listMarks("agent", options);
  return Object.fromEntries(
    marks.map(({ cleared_before, id, pinned_at, read_through, unread_replies }) => {
      if (unread_replies === undefined) {
        throw new Error(`the mark of agent ${id} lacks its count of unread replies`);
      }
      return [id, { cleared_before, pinned_at, read_through, unread_replies }];
    })
  );
}

export function putDocumentRead(id: string, version: number, options: ApiOptions = {}) {
  return patchMark("document", id, { read_version: version }, options);
}

export function putIssueState(
  key: string,
  {
    dismissed,
    ...input
  }: { dismissed?: string[]; last_read_seq?: number; pinned?: boolean; seq?: number },
  options: ApiOptions = {}
) {
  return patchMark("issue", key, { ...input, pinned_items: dismissed }, options);
}

export async function getMyState(login = "alice") {
  const marks = await listMarks("issue", { login });
  return Object.fromEntries(
    marks.map(({ id, last_read_seq, pinned, pinned_items, seq }) => {
      if (
        last_read_seq === undefined ||
        pinned === undefined ||
        pinned_items === undefined ||
        seq === undefined
      ) {
        throw new Error(`the mark of issue ${id} lacks its read position, its pin or its sequence`);
      }
      return [id, { dismissed: pinned_items, last_read_seq, pinned, seq }];
    })
  );
}

export function disconnectLiveSockets(options: ApiOptions = {}) {
  return postHook("/api/v1/live/_test/disconnect", {}, { as: "agent", ...options });
}

export function rotateLiveSockets(options: ApiOptions = {}) {
  return postHook("/api/v1/live/_test/rotate", {}, { as: "agent", ...options });
}

export function quiesceDocuments(options: ApiOptions = {}) {
  return postHook("/api/v1/artifacts/_test/quiesce", {}, { as: "agent", ...options });
}

export function holdRoomLimit(full: boolean, options: ApiOptions = {}) {
  const pattern = "/api/v1/artifacts/_test/room-limit" satisfies HookPathsOf<"put">;
  const body: HookBody<typeof pattern, "put"> = { full };
  return send<Answer<HookOp<typeof pattern, "put">>>(pattern, "PUT", { body }, options);
}

export function listOpenRooms(options: ApiOptions = {}) {
  const pattern = "/api/v1/artifacts/_test/rooms" satisfies HookPathsOf<"get">;
  return send<Answer<HookOp<typeof pattern, "get">>>(pattern, "GET", {}, options);
}

export function forgetDatabase(options: ApiOptions = {}) {
  return postHook("/api/v1/database/_test/forget", {}, { as: "agent", ...options });
}

export function injectEmptiedTask(id: string, options: ApiOptions = {}) {
  return postHook("/api/v1/artifacts/{id}/_test/emptied-task", { params: { id } }, options);
}

export function slowWrites(
  method: "PATCH" | "POST",
  path: string,
  delayMs: number,
  options: ApiOptions = {}
) {
  return postHook(
    "/api/v1/writes/_test/slow",
    { body: { delay_ms: delayMs, method, path } },
    options
  );
}

export function listQueuedMessages(options: ApiOptions = {}) {
  const pattern = "/api/v1/messages/_test/queued" satisfies HookPathsOf<"get">;
  return send<Answer<HookOp<typeof pattern, "get">>>(pattern, "GET", {}, options);
}

export async function queuedEnvelopesOf(messageId: string, options: ApiOptions = {}) {
  return ((await listQueuedMessages(options)).queued ?? []).filter((envelope) =>
    envelope.dedupe_key.includes(messageId)
  );
}

export function putArchitectureSource(
  project: string,
  input: { branch: string; repo: string },
  options: ApiOptions = {}
) {
  return put(
    "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    { body: { branch: input.branch }, params: { key: project, ...repoParams(input.repo) } },
    options
  );
}

export function putProjectDefaultAssignee(
  project: string,
  { assignee }: { assignee: string },
  options: ApiOptions = {}
) {
  return patch(
    "/api/v2/projects/{key}",
    { body: { default_assignee: assignee }, params: { key: project } },
    options
  );
}

export async function listProjectDefaultAssignees(options: ApiOptions = {}) {
  const rows = await everyRow(
    (page) =>
      get("/api/v2/projects", { query: { include: ["default_assignee"], ...page } }, options),
    (row) => row.key,
    "This list kept changing while it was read. Try again."
  );
  return rows.map((row) => ({ assignee: row.default_assignee, project: row.key }));
}

export async function syncArchitectureSource(
  project: string,
  repo: string,
  options: ApiOptions = {}
) {
  const { items } = await post(
    "/api/v2/projects/{key}/architecture-syncs",
    { body: { repos: [repo] }, params: { key: project } },
    options
  );
  const source = items?.[0];
  if (source === undefined) throw new Error(`the sync of ${repo} for ${project} named no source`);
  return source;
}

export function getArchitecture(project: string, options: ApiOptions = {}) {
  return get("/api/v2/projects/{key}/architecture", { params: { key: project } }, options);
}

export function retryCommentDelivery(
  comment: string,
  { target, ...input }: Body<"/api/v2/deliveries/{id}/attempts", "post"> & { target: string },
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/deliveries/{id}/attempts",
    { body: input, params: { id: deliveryTo(comment, target) } },
    options
  );
}

export function setAgentStreamResponder(
  sessionID: string,
  responding: boolean,
  options: ApiOptions = {}
) {
  return publishAgentStream(sessionID, { responding }, { as: "responder" }, options);
}

export function publishAgentStreamFrame(
  sessionID: string,
  frame: Record<string, unknown>,
  as: "frame" | "replay" | "drop" = "frame",
  options: ApiOptions = {}
) {
  return publishAgentStream(sessionID, frame, as === "frame" ? {} : { as }, options);
}

export function publishAgentStreamHistory(
  sessionID: string,
  before: string,
  frames: readonly AgentStreamFrame[],
  earlier?: string,
  options: ApiOptions = {}
) {
  return publishAgentStream(
    sessionID,
    { earlier, frames, kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
    { as: "history", before },
    options
  );
}

export function publishAgentStreamImagePiece(
  sessionID: string,
  before: string,
  data: string,
  next?: string,
  options: ApiOptions = {}
) {
  return publishAgentStream(
    sessionID,
    {
      frames: [],
      image: { data, ...(next === undefined ? {} : { next }) },
      kind: "history",
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
    },
    { as: "history", before },
    options
  );
}

function publishAgentStream(
  sessionID: string,
  body: Record<string, unknown>,
  query: { as?: "drop" | "history" | "replay" | "responder"; before?: string },
  options: ApiOptions
) {
  return postHook(
    "/api/v1/agents/{session_id}/stream/_test/publish",
    { body, params: { session_id: sessionID }, query },
    options
  );
}

export function dropAgentStreamViewers(sessionID: string, options: ApiOptions = {}) {
  return publishAgentStreamFrame(sessionID, {}, "drop", options);
}

export async function rebuildThroughResubscribe(
  sessionID: string,
  next: Record<string, unknown>
): Promise<void> {
  await publishAgentStreamFrame(sessionID, next, "replay");
  await dropAgentStreamViewers(sessionID);
}

const AGENT_STREAM_FRAME_BYTES = 192;

function agentStreamTurnText(index: number, chars: number): string {
  const opening = `Turn ${index}: `;
  const sentence = "the relay carries this turn to the viewer. ";
  const repeats = Math.ceil((chars - opening.length) / sentence.length);
  return (opening + sentence.repeat(repeats)).slice(0, chars);
}

export function agentStreamConversationAtLimit(sessionID: string): Record<string, unknown> {
  const chars =
    Math.floor(AGENT_STREAM_LIMITS.historyBytes / AGENT_STREAM_LIMITS.historyMessages) -
    AGENT_STREAM_FRAME_BYTES;
  const frames = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) => ({
    kind: "message",
    message: {
      at: 1_000 + index * 1_000,
      id: `m${index}`,
      parts: [{ text: agentStreamTurnText(index, chars), type: "text" }],
      role: index % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: index + 1,
    v: 1,
  }));
  return { frames, session_id: sessionID, v: 1 };
}

export async function seedAgentStreamConversations(
  sessionIDs: readonly string[],
  options: ApiOptions = {}
): Promise<void> {
  await Promise.all(
    sessionIDs.map((sessionID) =>
      publishAgentStreamFrame(
        sessionID,
        agentStreamConversationAtLimit(sessionID),
        "replay",
        options
      )
    )
  );
}
