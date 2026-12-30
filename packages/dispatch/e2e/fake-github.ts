import { createHash } from "node:crypto";

import { hashedId, pullRequestIdOf } from "./fake-github-ids";
import {
  accessToken,
  addHold,
  authorizeDecision,
  authorizePage,
  changeUser,
  credentialOf,
  expireAccessTokens,
  fixtureResponse,
  installationRateHeaders,
  listHolds,
  type OAuthSeed,
  oauthState,
  providerFixture,
  type RepositoryArrival,
  recordArrival,
  releaseHold,
  revoke,
  seedOAuth,
  setRate,
  spendInstallationGraphql,
  spendUserCore,
  spendUserGraphql,
  userAnswer,
  userMayRead,
  userOfToken,
  userRateHeaders,
  waitForHolds,
} from "./fake-github-oauth";
import { harnessPorts } from "./harness-ports";
import { serveOnLoopbacks } from "./loopback-listener";

const DISPATCH_DIR = ".dispatch";
const ARCHITECTURE_DIR = ".dispatch/architecture";

const GRAPHQL_TEXT_LIMIT = 512_000;

const publicAnswer = providerFixture("graphql/public-text-at-branch.live.json");
const notVisible = providerFixture("graphql/private-not-visible-to-token.live.json");

interface FakePull {
  readonly head_sha: string;
  readonly merged?: boolean;
  readonly state: string;
  readonly title: string;
  readonly body?: string;
  readonly head_ref?: string;
  readonly head_repo?: string;
  readonly base_repo?: string;
  readonly base_ref?: string;
  readonly base_sha?: string;
  readonly updated_at?: string;
  readonly merge_commit_sha?: string;
  readonly merged_at?: string;
  readonly author?: string;
  readonly created_at?: string;
  readonly labels?: readonly string[];
  readonly messages?: readonly string[];
  readonly history?: FakeHistory;
}

interface FakeHistory {
  readonly base_sha: string;
  readonly commits?: number;
  readonly total_commits?: number;
  readonly status?: string;
  readonly files?: number;
  readonly page_bytes?: readonly number[];
}

interface FakeCheckRun {
  readonly app_id?: number | null;
  readonly check_suite_id: number;
  readonly completed_at?: string | null;
  readonly conclusion: string | null;
  readonly html_url?: string;
  readonly id: number;
  readonly name: string;
  readonly output?: { readonly title: string | null; readonly summary: string | null };
  readonly status: string;
  readonly pull_requests?: readonly number[];
  readonly pull_requests_base?: string;
}

interface FakeCheckSuite {
  readonly id: number;
  readonly status: string;
  readonly conclusion: string | null;
  readonly app_id?: number;
  readonly head_branch?: string | null;
  readonly pull_requests?: readonly number[];
  readonly pull_requests_base?: string;
  readonly latest_check_runs_count?: number;
  readonly updated_at?: string;
}

function listedPulls(
  own: string,
  numbers: readonly number[] | undefined,
  base: string | undefined
) {
  const baseName = base ?? own;
  return (numbers ?? []).map((number) => ({
    base: {
      ref: "main",
      repo: {
        id: repositoryIdOf(baseName),
        name: baseName.split("/")[1] ?? baseName,
        url: `https://api.github.com/repos/${baseName}`,
      },
    },
    head: {
      ref: `topic-${number}`,
      repo: {
        id: repositoryIdOf(own),
        name: own.split("/")[1] ?? own,
        url: `https://api.github.com/repos/${own}`,
      },
    },
    id: pullIdOf(baseName, number),
    number,
    url: `https://api.github.com/repos/${baseName}/pulls/${number}`,
  }));
}

type FakeCheckRunFault = { readonly status: number } | { readonly hold_ms: number };

interface FakeWorkflowRun {
  readonly check_suite_id: number;
  readonly event: string;
  readonly id: number;
  readonly path: string;
}

function pagingOf(url: URL, most = 100): { readonly page: number; readonly perPage: number } {
  return {
    page: Number(url.searchParams.get("page") ?? 1),
    perPage: Math.min(Number(url.searchParams.get("per_page") ?? 30), most),
  };
}

function pageOf<T>(items: readonly T[], url: URL): T[] {
  const { page, perPage } = pagingOf(url);
  return items.slice((page - 1) * perPage, page * perPage);
}

function linkedPageOf<T>(
  items: readonly T[],
  url: URL,
  most = 100
): { readonly page: T[]; readonly headers: Record<string, string> } {
  const { page, perPage } = pagingOf(url, most);
  const headers: Record<string, string> = {};
  if (page * perPage < items.length) {
    const next = new URL(url);
    next.searchParams.set("page", String(page + 1));
    headers.Link = `<${next.href}>; rel="next"`;
  }
  return { headers, page: items.slice((page - 1) * perPage, page * perPage) };
}

function pullResponse(fullName: string, number: number, pull: FakePull) {
  const baseName = pull.base_repo ?? fullName;
  const headName = pull.head_repo ?? fullName;
  return {
    base: {
      ref: pull.base_ref ?? "main",
      repo: { archived: false, full_name: baseName, id: repositoryIdOf(baseName) },
      sha: pull.base_sha ?? pull.history?.base_sha,
    },
    body: pull.body ?? "",
    created_at: pull.created_at ?? "2026-01-01T00:00:00Z",
    head: {
      ref: pull.head_ref ?? `branch-${number}`,
      repo: { full_name: headName, id: repositoryIdOf(headName) },
      sha: pull.head_sha,
    },
    html_url: `https://github.com/${fullName}/pull/${number}`,
    id: pullIdOf(baseName, number),
    labels: (pull.labels ?? []).map((name) => ({ name })),
    merged: pull.merged ?? false,
    merge_commit_sha: pull.merge_commit_sha ?? null,
    merged_at: pull.merged_at ?? null,
    number,
    state: pull.state,
    title: pull.title,
    updated_at: pull.updated_at ?? "2026-01-01T00:00:00Z",
    user: { login: pull.author ?? "octocat" },
  };
}

const pullCommitListCap = 250;

const comparePerPageMost = 250;

interface FakeCommit {
  readonly commit: { readonly author: { readonly date: string }; readonly message: string };
  readonly sha: string;
}

function commitsOf(number: number, pull: FakePull): FakeCommit[] {
  const messages = pull.messages ?? ["Go on with the work"];
  return messages.map((message, index) => ({
    commit: { author: { date: pull.created_at ?? "2026-01-01T00:00:00Z" }, message },
    sha:
      index === messages.length - 1
        ? pull.head_sha
        : `${number.toString(16).padStart(32, "0")}${(index + 1).toString(16).padStart(8, "0")}`,
  }));
}

function filesOf(count: number) {
  return Array.from({ length: count }, (_, index) => {
    const filename = `src/file-${index + 1}.txt`;
    return {
      sha: createHash("sha1").update(filename).digest("hex"),
      filename,
      status: "modified",
      additions: 1,
      deletions: 1,
      changes: 2,
      patch: "@@ -1 +1 @@\n-before\n+after",
    };
  });
}

function sizedJSON(
  answer: Record<string, unknown>,
  commits: readonly FakeCommit[],
  bytes: number | undefined
): string {
  const plain = JSON.stringify(answer);
  if (bytes === undefined || commits.length === 0 || Buffer.byteLength(plain) >= bytes) {
    return plain;
  }
  const signed = (fill: number) =>
    JSON.stringify({
      ...answer,
      commits: commits.map((entry, index) => ({
        ...entry,
        commit: {
          ...entry.commit,
          verification: {
            payload: "x".repeat(
              Math.floor(fill / commits.length) + (index < fill % commits.length ? 1 : 0)
            ),
            reason: "valid",
            signature: null,
            verified: true,
          },
        },
      })),
    });
  return signed(Math.max(bytes - Buffer.byteLength(signed(0)), 0));
}

function historyCompare(
  fullName: string,
  range: string,
  { history, number, pull }: HistoryOfRange,
  url: URL
): Response {
  const commits = commitsOf(number, pull);
  const total = history.total_commits ?? commits.length;
  const { page: asked } = pagingOf(url, comparePerPageMost);
  const { headers, page } = linkedPageOf(commits, url, comparePerPageMost);
  const answer: Record<string, unknown> = {
    url: `https://api.github.com/repos/${fullName}/compare/${range}`,
    html_url: `https://github.com/${fullName}/compare/${range}`,
    base_commit: { sha: history.base_sha },
    merge_base_commit: { sha: history.base_sha },
    status: history.status ?? "ahead",
    ahead_by: total,
    behind_by: 0,
    total_commits: total,
    commits: page,
    ...(asked === 1 ? { files: filesOf(history.files ?? 0) } : {}),
  };
  return new Response(sizedJSON(answer, page, history.page_bytes?.[asked - 1]), {
    headers: { ...headers, "Content-Type": "application/json; charset=utf-8" },
  });
}

type CommitPull = number | string;

function commitPullOf(
  fullName: string,
  entry: CommitPull
): { readonly repo: string; readonly number: number } | undefined {
  if (typeof entry === "number") return { number: entry, repo: fullName };
  const named = /^([^/#]+\/[^/#]+)#(\d+)$/.exec(entry);
  if (named === null) return undefined;
  return { number: Number(named[2]), repo: named[1] ?? "" };
}

interface FakeRepo {
  readonly contents: string;
  readonly actions?: string;
  readonly pull_requests?: string;
  readonly installation_id: number;
  readonly files?: Record<string, string>;
  readonly branches?: readonly string[];
  readonly pulls?: Record<string, FakePull>;
  readonly check_runs?: Record<string, readonly FakeCheckRun[]>;
  readonly check_suites?: Record<string, readonly FakeCheckSuite[]>;
  readonly check_run_faults?: Record<string, FakeCheckRunFault>;
  readonly workflows?: readonly string[];
  readonly workflow_runs?: Record<string, readonly FakeWorkflowRun[]>;
  readonly default_branch?: string;
  readonly commit_pulls?: Record<string, readonly CommitPull[]>;
  readonly commit_pulls_paged?: boolean;
  readonly branch_commits?: Record<string, readonly string[]>;
  readonly commits?: readonly string[];
  readonly gone_commits?: readonly string[];
  readonly fork?: boolean;
  readonly installation_missing?: boolean;
  readonly installation_events?: readonly string[];
  readonly token_lifetime_s?: number;
  readonly source_files?: Record<string, string>;
  readonly binary_files?: readonly string[];
  readonly visibility?: "PUBLIC" | "PRIVATE" | "INTERNAL" | "omit" | "null";
  readonly database_id?: number;
  readonly node_id?: string;
  readonly parent?: string;
}

function databaseIdOf(fullName: string, repo: FakeRepo | undefined): number {
  const renamed = repo === undefined ? renamedTo.get(fullName) : undefined;
  if (renamed !== undefined) return databaseIdOf(renamed, repos.get(renamed));
  return repo?.database_id ?? hashedId(fullName);
}

function repositoryIdOf(fullName: string): number {
  return databaseIdOf(fullName, repos.get(fullName));
}

function pullIdOf(baseName: string, number: number): number {
  return pullRequestIdOf(repositoryIdOf(baseName), number);
}

function currentName(fullName: string): string {
  return repos.has(fullName) ? fullName : (renamedTo.get(fullName) ?? fullName);
}

function answeredPulls(): (readonly [string, number])[] {
  const answered: (readonly [string, number])[] = [];
  for (const [fullName, repo] of repos) {
    for (const [number, pull] of Object.entries(repo.pulls ?? {})) {
      answered.push([pull.base_repo ?? fullName, Number(number)]);
    }
    const checks = [
      ...Object.values(repo.check_runs ?? {}),
      ...Object.values(repo.check_suites ?? {}),
    ].flat();
    for (const check of checks) {
      for (const number of check.pull_requests ?? []) {
        answered.push([check.pull_requests_base ?? fullName, number]);
      }
    }
  }
  return answered;
}

function pullIdFault(): string | undefined {
  const holders = new Map<number, string>();
  for (const [baseName, number] of answeredPulls()) {
    const holder = `${currentName(baseName)}#${number}`;
    const id = pullIdOf(baseName, number);
    const held = holders.get(id);
    if (held !== undefined && held !== holder) {
      return `pulls ${held} and ${holder} would both answer the GitHub id ${id}`;
    }
    holders.set(id, holder);
  }
  return undefined;
}

function changeRepos(change: () => void): Response {
  const before = { renamedTo, repos };
  repos = new Map(repos);
  renamedTo = new Map(renamedTo);
  let refusal: Response | undefined;
  try {
    change();
    const fault = pullIdFault();
    if (fault !== undefined) refusal = Response.json({ error: fault }, { status: 409 });
  } catch (error) {
    refusal = Response.json({ error: String(error) }, { status: 400 });
  }
  if (refusal === undefined) return Response.json({ ok: true });
  repos = before.repos;
  renamedTo = before.renamedTo;
  return refusal;
}

function nodeIdOf(fullName: string, repo: FakeRepo): string {
  return repo.node_id ?? `R_e2e${createHash("sha256").update(fullName).digest("hex").slice(0, 12)}`;
}

function commitFor(repo: FakeRepo): string {
  const hasher = new Bun.CryptoHasher("sha1");
  hasher.update(JSON.stringify(repo.files ?? {}));
  return hasher.digest("hex");
}

function heldCommits(repo: FakeRepo): Set<string> {
  const held = new Set([
    commitFor(repo),
    ...Object.entries(repo.commit_pulls ?? {})
      .filter(([, pulls]) => pulls.length === 0 || pulls.some((pull) => typeof pull === "number"))
      .map(([sha]) => sha),
    ...Object.values(repo.pulls ?? {}).map((pull) => pull.head_sha),
    ...Object.values(repo.branch_commits ?? {}).flat(),
    ...Object.keys(repo.check_runs ?? {}),
    ...Object.keys(repo.check_suites ?? {}),
    ...Object.keys(repo.workflow_runs ?? {}),
    ...(repo.commits ?? []),
  ]);
  for (const gone of repo.gone_commits ?? []) held.delete(gone);
  return held;
}

function permissionsOf(repo: FakeRepo): Record<string, string | undefined> {
  return { actions: repo.actions, contents: repo.contents, pull_requests: repo.pull_requests };
}

function eventsOf(repo: FakeRepo): readonly string[] {
  return repo.installation_events ?? ["repository"];
}

function hiddenFromInstallation(repo: FakeRepo | undefined, request: Request): boolean {
  return (
    repo?.installation_missing === true &&
    repo.visibility !== "PUBLIC" &&
    credentialOf(request.headers.get("Authorization")).token === "installation"
  );
}

let repos = new Map<string, FakeRepo>();
let renamedTo = new Map<string, string>();

interface HistoryOfRange {
  readonly number: number;
  readonly pull: FakePull;
  readonly history: FakeHistory;
}

function historyOfRange(fullName: string, range: string): HistoryOfRange | undefined {
  const [base, head] = range.split("...", 2);
  for (const [number, pull] of Object.entries(repos.get(fullName)?.pulls ?? {})) {
    const history = pull.history;
    if (history !== undefined && history.base_sha === base && pull.head_sha === head) {
      return { history, number: Number(number), pull };
    }
  }
  return undefined;
}

let checkRunReads = new Map<string, Map<string, number>>();
let pathReads: Record<string, number> = {};

function countCheckRunRead(repo: string, sha: string): void {
  const commits = checkRunReads.get(repo) ?? new Map<string, number>();
  commits.set(sha, (commits.get(sha) ?? 0) + 1);
  checkRunReads.set(repo, commits);
}

let snippetReads = new Map<string, Map<string, number>>();

function countSnippetRead(variables: Record<string, string>): void {
  const repo = `${variables.owner}/${variables.name}`;
  const blob = `${variables.e0}/${variables.p0}`;
  const blobs = snippetReads.get(repo) ?? new Map<string, number>();
  blobs.set(blob, (blobs.get(blob) ?? 0) + 1);
  snippetReads.set(repo, blobs);
}

function readsOf(reads: Map<string, Map<string, number>>): Record<string, Record<string, number>> {
  return Object.fromEntries([...reads].map(([repo, counts]) => [repo, Object.fromEntries(counts)]));
}

let previewReads: RepositoryArrival[] = [];

let bootstrap = { installation_lookup: 0, installations_list: 0, token_mint: 0 };

const readThroughURL = readThroughEndpoint(process.env.DISPATCH_E2E_GITHUB_READ_THROUGH_URL);

function readThroughEndpoint(value: string | undefined): string | null {
  if (value === undefined || value === "") return null;
  const port = /^http:\/\/127\.0\.0\.1:(\d{1,5})\/graphql$/.exec(value)?.[1];
  if (port === undefined || Number(port) < 1 || Number(port) > 65_535) {
    const wanted = "http://127.0.0.1:<port>/graphql";
    throw new Error(
      `DISPATCH_E2E_GITHUB_READ_THROUGH_URL must be ${wanted}, got ${JSON.stringify(value)}`
    );
  }
  return value;
}

async function readThrough(endpoint: string, body: string, signal: AbortSignal): Promise<Response> {
  const answer = await fetch(endpoint, {
    body,
    headers: { "Content-Type": "application/json" },
    method: "POST",
    signal,
  });
  return new Response(await answer.arrayBuffer(), {
    headers: { "Content-Type": answer.headers.get("Content-Type") ?? "application/json" },
    status: answer.status,
  });
}

function snippetCommit(repo: FakeRepo, ref: string): string | null {
  if (/^[0-9a-f]{40}$/.test(ref)) return heldCommits(repo).has(ref) ? ref : null;
  return (repo.branches ?? ["main"]).includes(ref) ? commitFor(repo) : null;
}

function selectedFields(query: string): { id: boolean; databaseId: boolean; visibility: boolean } {
  const selection = query.slice(query.indexOf("repository("));
  return {
    databaseId: /\bdatabaseId\b/.test(selection),
    id: /[{\s]id[\s}]/.test(selection),
    visibility: /\bvisibility\b/.test(selection),
  };
}

function notVisibleAnswer(fullName: string, rate: Readonly<Record<string, string>>): Response {
  const body = notVisible.body as { errors: { message: string }[] };
  return fixtureResponse(
    notVisible,
    {
      ...body,
      errors: body.errors.map((error) => ({
        ...error,
        message: `Could not resolve to a Repository with the name '${fullName}'.`,
      })),
    },
    rate
  );
}

function repositoryAnswer(
  fullName: string,
  repo: FakeRepo,
  query: string,
  variables: Record<string, string>,
  rate: Readonly<Record<string, string>>
): Response {
  const fields = selectedFields(query);
  const found: Record<string, unknown> = {};
  if (fields.id) found.id = nodeIdOf(fullName, repo);
  if (fields.databaseId) found.databaseId = databaseIdOf(fullName, repo);
  if (fields.visibility && repo.visibility !== undefined && repo.visibility !== "omit") {
    found.visibility = repo.visibility === "null" ? null : repo.visibility;
  }
  const errors: unknown[] = [];
  for (let index = 0; `e${index}` in variables; index++) {
    const alias = `c${index}`;
    const commit = snippetCommit(repo, variables[`e${index}`] ?? "");
    if (commit === null) {
      found[alias] = null;
      continue;
    }
    const path = variables[`p${index}`] ?? "";
    const text = repo.source_files?.[path];
    if (text === undefined) {
      errors.push({
        message: `Could not resolve file for path '${path}'.`,
        path: ["repository", alias, "file"],
        type: "NOT_FOUND",
      });
    }
    const byteSize = text === undefined ? 0 : Buffer.byteLength(text);
    const binary = repo.binary_files?.includes(path) ?? false;
    found[alias] = {
      file:
        text === undefined
          ? null
          : {
              object: {
                byteSize,
                isBinary: binary,
                isTruncated: !binary && byteSize > GRAPHQL_TEXT_LIMIT,
                text: binary
                  ? null
                  : Buffer.from(text).subarray(0, GRAPHQL_TEXT_LIMIT).toString("utf8"),
              },
            },
      oid: commit,
    };
  }
  const body =
    errors.length === 0 ? { data: { repository: found } } : { data: { repository: found }, errors };
  return fixtureResponse(publicAnswer, body, rate);
}

async function repositoryRead(
  request: Request,
  query: string,
  variables: Record<string, string>,
  body: string,
  server: { timeout(request: Request, seconds: number): void }
): Promise<Response> {
  const fullName = `${variables.owner}/${variables.name}`;
  const fileRead = query.includes("object(expression:");
  const authorization = request.headers.get("Authorization");
  const credential = credentialOf(authorization);
  const arrival = recordArrival({
    ...credential,
    blob: fileRead ? `${variables.e0}/${variables.p0}` : undefined,
    kind: fileRead ? "file" : credential.user_id === undefined ? "visibility" : "proof",
    outcome: "answered",
    repo: fullName,
    transport: "graphql",
  });
  previewReads.push(arrival);
  const snippetQuery = query.startsWith("query GitHubSnippet(");
  if (snippetQuery) countSnippetRead(variables);
  if (snippetQuery && readThroughURL !== null)
    return readThrough(readThroughURL, body, request.signal);
  const answer = repositoryAnswerFor(fullName, query, variables, authorization, arrival);
  server.timeout(request, 0);
  await waitForHolds("repository", { login: credential.login, repo: fullName });
  return answer;
}

function repositoryAnswerFor(
  fullName: string,
  query: string,
  variables: Record<string, string>,
  authorization: string | null,
  arrival: RepositoryArrival
): Response {
  const user = arrival.token === "installation" ? undefined : userOfToken(authorization);
  if (arrival.token !== "installation" && user === undefined) {
    arrival.outcome = "bad_credentials";
    return Response.json(
      { documentation_url: "https://docs.github.com/graphql", message: "Bad credentials" },
      { status: 401 }
    );
  }
  const repo = repos.get(fullName);
  const limited =
    user !== undefined
      ? spendUserGraphql(user.state)
      : repo === undefined
        ? undefined
        : spendInstallationGraphql(repo.installation_id);
  if (limited !== undefined) {
    arrival.outcome = "rate_limited";
    return limited;
  }
  const rate =
    user !== undefined
      ? userRateHeaders(user.state, "graphql")
      : repo === undefined
        ? {}
        : installationRateHeaders(repo.installation_id);
  const readable =
    repo !== undefined &&
    (user === undefined
      ? repo.installation_missing !== true
      : repo.visibility === "PUBLIC" ||
        (repo.installation_missing !== true && userMayRead(user.state, fullName)));
  if (!readable) {
    arrival.outcome = "not_visible";
    return notVisibleAnswer(fullName, rate);
  }
  return repositoryAnswer(fullName, repo, query, variables, rate);
}

function restRepositoryAnswer(
  fullName: string,
  authorization: string | null,
  arrival: RepositoryArrival
): Response {
  if (arrival.token === "unknown" || arrival.token === "none") {
    arrival.outcome = "requires_authentication";
    return Response.json({ message: "Requires authentication" }, { status: 401 });
  }
  const reader = arrival.token === "installation" ? undefined : userOfToken(authorization);
  if (arrival.token !== "installation" && reader === undefined) {
    arrival.outcome = "bad_credentials";
    return Response.json(
      { documentation_url: "https://docs.github.com/rest", message: "Bad credentials" },
      { status: 401 }
    );
  }
  if (reader !== undefined) {
    const limited = spendUserCore(reader.state);
    if (limited !== undefined) {
      arrival.outcome = "rate_limited";
      return limited;
    }
  }
  const repo = repos.get(fullName);
  const rate = reader === undefined ? {} : userRateHeaders(reader.state, "core");
  const readable =
    repo !== undefined &&
    (repo.visibility === "PUBLIC" ||
      (repo.installation_missing !== true &&
        (reader === undefined || userMayRead(reader.state, fullName))));
  if (!readable) {
    arrival.outcome = "not_visible";
    return Response.json({ message: "Not Found" }, { headers: rate, status: 404 });
  }
  const visible =
    repo.visibility !== undefined && repo.visibility !== "omit" && repo.visibility !== "null";
  return Response.json(
    {
      default_branch: repo.default_branch ?? "main",
      fork: repo.parent !== undefined || repo.fork === true,
      full_name: fullName,
      id: databaseIdOf(fullName, repo),
      node_id: nodeIdOf(fullName, repo),
      ...(reader === undefined ? {} : { permissions: { pull: true } }),
      ...(repo.parent === undefined ? {} : { parent: { full_name: repo.parent } }),
      ...(visible
        ? { private: repo.visibility !== "PUBLIC", visibility: repo.visibility?.toLowerCase() }
        : {}),
    },
    { headers: rate }
  );
}

interface RequestKey {
  readonly route: string;
  readonly key: string;
  readonly page: number;
}

function requestKeyOf(method: string, url: URL): RequestKey {
  const path = url.pathname;
  const page = Math.max(1, Number(url.searchParams.get("page") ?? 1) || 1);
  const app = path.match(/^\/app\/installations\/(\d+)(\/access_tokens)?$/);
  if (app !== null) {
    const route = app[2] === undefined ? "installation_grant" : "access_token";
    return { key: app[1] ?? "", page: 1, route };
  }
  if (path === "/app/installations") return { key: "app", page: 1, route: "installations" };
  if (path === "/installation/repositories") {
    return { key: "token", page, route: "installation_repositories" };
  }
  if (method === "POST" && path === "/graphql")
    return { key: "graphql", page: 1, route: "graphql" };
  const repository = path.match(/^\/repos\/([^/]+)\/([^/]+)(\/.*)?$/);
  if (repository === null) return { key: path, page: 1, route: "other" };
  const repo = `${repository[1]}/${repository[2]}`;
  const rest = repository[3] ?? "";
  const compared = rest.match(/^\/compare\/(.+)$/);
  if (compared !== null) {
    const range = decodeURIComponent(compared[1] ?? "");
    const key = `${repo}:${range}`;
    return historyOfRange(repo, range) === undefined
      ? { key, page: 1, route: "compare" }
      : { key, page, route: "compare_history" };
  }
  const rules: readonly [RegExp, string, (match: RegExpMatchArray) => string, boolean][] = [
    [/^\/installation$/, "installation", () => repo, false],
    [/^\/actions\/workflows\/([^/]+)\/runs$/, "workflow_runs", (m) => `${repo}:${m[1]}`, true],
    [
      /^\/actions\/runs$/,
      "commit_workflow_runs",
      () => `${repo}@${url.searchParams.get("head_sha") ?? ""}`,
      true,
    ],
    [/^\/pulls\/(\d+)\/commits$/, "pull_commits", (m) => `${repo}#${m[1]}`, true],
    [/^\/pulls\/(\d+)$/, "pull", (m) => `${repo}#${m[1]}`, false],
    [/^\/issues\/(\d+)$/, "issue", (m) => `${repo}#${m[1]}`, false],
    [/^\/commits\/([^/]+)\/check-runs$/, "check_runs", (m) => `${repo}@${m[1]}`, true],
    [/^\/commits\/([^/]+)\/check-suites$/, "check_suites", (m) => `${repo}@${m[1]}`, true],
    [/^\/commits\/([^/]+)\/statuses$/, "commit_statuses", (m) => `${repo}@${m[1]}`, true],
    [/^\/commits\/([^/]+)\/pulls$/, "commit_pulls", (m) => `${repo}@${m[1]}`, true],
    [
      /^\/git\/ref\/heads\/([^/]+)$/,
      "branch_ref",
      (m) => `${repo}:${decodeURIComponent(m[1] ?? "")}`,
      false,
    ],
    [/^\/commits\/([^/]+)$/, "commit", (m) => `${repo}@${decodeURIComponent(m[1] ?? "")}`, false],
    [/^\/git\/trees\/([^/]+)$/, "tree", (m) => `${repo}:${decodeURIComponent(m[1] ?? "")}`, false],
    [/^\/git\/blobs\/([^/]+)$/, "blob", (m) => `${repo}:${m[1]}`, false],
    [/^$/, "repository", () => repo, false],
  ];
  for (const [pattern, route, keyOf, paged] of rules) {
    const match = rest.match(pattern);
    if (match !== null) return { key: keyOf(match), page: paged ? page : 1, route };
  }
  return { key: `${repo}${rest}`, page: 1, route: "other" };
}

function isHistoryCall(at: RequestKey): boolean {
  if (at.route === "pull_commits" || at.route === "compare_history") return true;
  if (at.route !== "pull") return false;
  const [fullName = "", number = ""] = at.key.split("#");
  return repos.get(fullName)?.pulls?.[number]?.history !== undefined;
}

type GatePhase = "before" | "fired" | "held" | "after_release";

interface AnsweredRequest {
  readonly seq: number;
  readonly method: string;
  readonly route: string;
  readonly key: string;
  readonly page: number;
  readonly attempt: number;
  readonly installation: number | null;
  readonly t0: number;
  readonly delay_ms: number;
  readonly gate: GatePhase | null;
  status: number;
  t1: number;
  fault: boolean;
  aborted: boolean;
}

interface KeyCounts {
  requests: number;
  fetches: number;
  statuses: Record<string, number>;
  pages: Record<string, number>;
  most_attempts: number;
}

interface FakeFault {
  readonly route: string;
  readonly key?: string;
  readonly repo?: string;
  readonly status: number | "never";
  readonly count: number;
  readonly body?: unknown;
  readonly headers?: Record<string, string>;
}

interface FakeGate {
  readonly installation: number;
  readonly route: string;
  readonly status: number;
  readonly body?: unknown;
  readonly headers?: Record<string, string>;
}

const answeredLogLimit = 50_000;
let answeredLog: AnsweredRequest[] = [];
let answeredDropped = 0;
let answeredSeq = 0;
let keyCounts = new Map<string, Map<string, KeyCounts>>();
let lastAnswers = new Map<string, AnsweredRequest>();
const inFlight = new Map<string, number>();
let peakInFlight = new Map<string, number>();

let delays = new Map<string, number>();

interface EveryNth {
  readonly nth: number;
  readonly ms: number;
}

let everyNth = new Map<string, EveryNth>();
let routeOrdinals = new Map<string, number>();
let faults: readonly FakeFault[] = [];
let faultsSpent = new Map<string, number>();
let gate:
  | {
      readonly spec: FakeGate;
      fired: { readonly key: string; readonly at: number } | null;
      released: boolean;
      readonly release: () => void;
      readonly opened: Promise<void>;
    }
  | undefined;

interface CoreRate {
  readonly reset_after_s: number;
  first_read_ms: number | null;
  reset_s: number;
  used: Map<string, number>;
}

let coreRate: CoreRate | undefined;

const coreLimit = 5_000;

function forgetRequests(): void {
  checkRunReads = new Map();
  snippetReads = new Map();
  previewReads = [];
  bootstrap = { installation_lookup: 0, installations_list: 0, token_mint: 0 };
  pathReads = {};
  answeredLog = [];
  answeredDropped = 0;
  keyCounts = new Map();
  lastAnswers = new Map();
  peakInFlight = new Map(inFlight);
  routeOrdinals = new Map();
}

function now(): number {
  return performance.timeOrigin + performance.now();
}

function installationOf(request: Request): number | null {
  const token = request.headers.get("Authorization")?.match(/^Bearer ghs_fake_(\d+)$/)?.[1];
  return token === undefined ? null : Number(token);
}

function chargeCore(rate: CoreRate, installation: number, arrived: number): Record<string, string> {
  if (rate.first_read_ms === null) {
    rate.first_read_ms = arrived;
    rate.reset_s = Math.floor(arrived / 1000) + rate.reset_after_s;
  }
  const second = Math.floor(Date.now() / 1000);
  if (second >= rate.reset_s) {
    rate.reset_s = second + 3600;
    rate.used = new Map();
  }
  const used = bump(rate.used, String(installation), 1);
  return {
    "X-RateLimit-Limit": String(coreLimit),
    "X-RateLimit-Remaining": String(Math.max(coreLimit - used, 0)),
    "X-RateLimit-Reset": String(rate.reset_s),
    "X-RateLimit-Resource": "core",
    "X-RateLimit-Used": String(used),
  };
}

function withHeaders(response: Response, headers: Record<string, string>): Response {
  const merged = new Headers(response.headers);
  for (const [name, value] of Object.entries(headers)) merged.set(name, value);
  return new Response(response.body, {
    headers: merged,
    status: response.status,
    statusText: response.statusText,
  });
}

function rateLimitAnswer(rate: CoreRate, installation: number): Response {
  const second = Math.floor(Date.now() / 1000);
  const live = rate.first_read_ms !== null && second < rate.reset_s;
  const used = live ? (rate.used.get(String(installation)) ?? 0) : 0;
  const core = {
    limit: coreLimit,
    remaining: Math.max(coreLimit - used, 0),
    reset: live ? rate.reset_s : second + 3600,
    used,
  };
  const graphql = installationRateHeaders(installation);
  return Response.json({
    rate: core,
    resources: {
      core,
      graphql: {
        limit: Number(graphql["X-Ratelimit-Limit"]),
        remaining: Number(graphql["X-Ratelimit-Remaining"]),
        reset: Number(graphql["X-Ratelimit-Reset"]),
        used: Number(graphql["X-Ratelimit-Used"]),
      },
    },
  });
}

function coreRateState(): Record<string, unknown> | null {
  if (coreRate === undefined) return null;
  return {
    core_reset: coreRate.first_read_ms === null ? null : coreRate.reset_s,
    core_reset_after_s: coreRate.reset_after_s,
    core_used: Object.fromEntries(coreRate.used),
    first_core_read_ms: coreRate.first_read_ms,
  };
}

function delaySettingOf(
  body: unknown
): { readonly delays: Map<string, number>; readonly everyNth: Map<string, EveryNth> } | string {
  const isObject = (value: unknown): value is Record<string, unknown> =>
    typeof value === "object" && value !== null && !Array.isArray(value);
  const isMs = (value: unknown): value is number =>
    typeof value === "number" && Number.isFinite(value) && value >= 0;
  if (!isObject(body)) return "the delays must be an object";
  const set = { delays: new Map<string, number>(), everyNth: new Map<string, EveryNth>() };
  for (const [name, value] of Object.entries(body)) {
    if (name !== "every_nth") {
      if (!isMs(value)) return `the delay of ${name} must be a number of milliseconds from 0`;
      set.delays.set(name, value);
      continue;
    }
    if (!isObject(value)) return "every_nth must be an object of routes";
    for (const [route, slower] of Object.entries(value)) {
      const nth = isObject(slower) ? slower.nth : undefined;
      const ms = isObject(slower) ? slower.ms : undefined;
      if (typeof nth !== "number" || !Number.isInteger(nth) || nth < 2 || !isMs(ms)) {
        return `every_nth.${route} must be {"nth": <a whole number from 2>, "ms": <milliseconds from 0>}`;
      }
      set.everyNth.set(route, { ms, nth });
    }
  }
  return set;
}

function spendFault(at: RequestKey): FakeFault | undefined {
  for (const [index, fault] of faults.entries()) {
    if (fault.route !== at.route) continue;
    if (fault.key !== undefined && fault.key !== at.key) continue;
    if (
      fault.repo !== undefined &&
      at.key !== fault.repo &&
      !["@", "#", ":"].some((mark) => at.key.startsWith(`${fault.repo}${mark}`))
    ) {
      continue;
    }
    const spent = faultsSpent.get(`${index} ${at.key}`) ?? 0;
    if (spent >= fault.count) continue;
    faultsSpent.set(`${index} ${at.key}`, spent + 1);
    return fault;
  }
  return undefined;
}

function bump(counts: Map<string, number>, name: string, by: number): number {
  const next = (counts.get(name) ?? 0) + by;
  counts.set(name, next);
  return next;
}

async function answerCounted(
  request: Request,
  server: { timeout(request: Request, seconds: number): void },
  answer: () => Promise<Response>
): Promise<Response> {
  const url = new URL(request.url);
  const at = requestKeyOf(request.method, url);
  const installation = installationOf(request);
  const last = lastAnswers.get(`${at.route} ${at.key} ${at.page}`);
  const retried =
    last !== undefined &&
    last.t1 > 0 &&
    (last.status === 502 || last.status === 504 || last.aborted);
  const historyDelay = delays.get("history") ?? 0;
  const slower = everyNth.get(at.route);
  const ordinal = bump(routeOrdinals, at.route, 1);
  const delay = Math.max(
    delays.get(at.route) ?? 0,
    historyDelay > 0 && isHistoryCall(at) ? historyDelay : 0,
    slower !== undefined && ordinal % slower.nth === 0 ? slower.ms : 0
  );
  let phase: GatePhase | null = null;
  if (gate !== undefined && installation === gate.spec.installation) {
    if (gate.released) phase = "after_release";
    else if (gate.fired !== null) phase = "held";
    else if (at.route === gate.spec.route) phase = "fired";
    else phase = "before";
    if (phase === "fired") gate.fired = { at: now(), key: at.key };
  }
  const record: AnsweredRequest = {
    aborted: false,
    attempt: retried && last !== undefined ? last.attempt + 1 : 1,
    delay_ms: delay,
    fault: false,
    gate: phase,
    installation,
    key: at.key,
    method: request.method,
    page: at.page,
    route: at.route,
    seq: ++answeredSeq,
    status: 0,
    t0: now(),
    t1: 0,
  };
  lastAnswers.set(`${at.route} ${at.key} ${at.page}`, record);
  if (answeredLog.length < answeredLogLimit) answeredLog.push(record);
  else answeredDropped++;
  const routes = keyCounts.get(at.route) ?? new Map<string, KeyCounts>();
  keyCounts.set(at.route, routes);
  const counts = routes.get(at.key) ?? {
    fetches: 0,
    most_attempts: 0,
    pages: {},
    requests: 0,
    statuses: {},
  };
  routes.set(at.key, counts);
  counts.requests++;
  if (at.page === 1 && record.attempt === 1) counts.fetches++;
  counts.pages[String(at.page)] = (counts.pages[String(at.page)] ?? 0) + 1;
  counts.most_attempts = Math.max(counts.most_attempts, record.attempt);
  for (const name of ["*", at.route]) {
    const open = bump(inFlight, name, 1);
    peakInFlight.set(name, Math.max(peakInFlight.get(name) ?? 0, open));
  }
  let response: Response | null;
  try {
    if (delay > 0 || phase === "held") server.timeout(request, 0);
    if (delay > 0) await Bun.sleep(delay);
    const faulted = phase === "fired" ? gate?.spec : spendFault(at);
    if (faulted?.status === "never") {
      record.fault = true;
      response = await untilGone(request, server);
    } else if (faulted !== undefined) {
      record.fault = true;
      response = Response.json(faulted.body ?? { message: "Server Error" }, {
        headers: faulted.headers,
        status: faulted.status,
      });
    } else {
      if (phase === "held" && gate !== undefined) await gate.opened;
      response = await answer();
      if (
        coreRate !== undefined &&
        installation !== null &&
        url.pathname !== "/rate_limit" &&
        !(request.method === "POST" && url.pathname === "/graphql")
      ) {
        response = withHeaders(response, chargeCore(coreRate, installation, record.t0));
      }
    }
  } finally {
    for (const name of ["*", at.route]) bump(inFlight, name, -1);
  }
  record.status = response?.status ?? 0;
  record.aborted = request.signal.aborted;
  record.t1 = now();
  counts.statuses[String(record.status)] = (counts.statuses[String(record.status)] ?? 0) + 1;
  return response ?? new Response(null, { status: 499 });
}

async function untilGone(
  request: Request,
  server: { timeout(request: Request, seconds: number): void }
): Promise<null> {
  server.timeout(request, 0);
  const { signal } = request;
  if (!signal.aborted) {
    const gone = Promise.withResolvers<void>();
    signal.addEventListener("abort", () => gone.resolve(), { once: true });
    await gone.promise;
  }
  return null;
}

function answeredRequests(): Record<string, unknown> {
  const routes: Record<string, Record<string, KeyCounts>> = {};
  const totals: Record<string, { requests: number; fetches: number; keys: number }> = {};
  let requests = 0;
  let fetches = 0;
  for (const [route, keys] of keyCounts) {
    routes[route] = Object.fromEntries(keys);
    const total = { fetches: 0, keys: keys.size, requests: 0 };
    for (const counts of keys.values()) {
      total.requests += counts.requests;
      total.fetches += counts.fetches;
    }
    totals[route] = total;
    requests += total.requests;
    fetches += total.fetches;
  }
  return {
    delays_ms: Object.fromEntries(delays),
    every_nth: Object.fromEntries(everyNth),
    faults,
    gate: gate === undefined ? null : { ...gate.spec, fired: gate.fired, released: gate.released },
    log: answeredLog,
    log_dropped: answeredDropped,
    peak_in_flight: Object.fromEntries(peakInFlight),
    rate_limit: coreRateState(),
    routes,
    totals: { fetches, requests, routes: totals },
  };
}

const fake = {
  async answer(
    request: Request,
    server: { timeout(request: Request, seconds: number): void }
  ): Promise<Response> {
    const url = new URL(request.url);
    if (request.method === "PUT" && url.pathname === "/__fixture/repos") {
      const seeded = (await request.json()) as Record<string, FakeRepo>;
      const answer = changeRepos(() => {
        repos = new Map(Object.entries(seeded));
        renamedTo = new Map();
      });
      if (answer.ok) forgetRequests();
      return answer;
    }

    const changed = url.pathname.match(/^\/__fixture\/repos\/([^/]+)\/([^/]+)$/);
    if ((request.method === "PATCH" || request.method === "DELETE") && changed !== null) {
      const fullName = `${changed[1]}/${changed[2]}`;
      const patch =
        request.method === "PATCH" ? ((await request.json()) as Partial<FakeRepo>) : undefined;
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ error: `no seeded repository ${fullName}` }, { status: 404 });
      }
      return changeRepos(() => {
        if (patch === undefined) repos.delete(fullName);
        else repos.set(fullName, { ...repo, ...patch });
      });
    }

    if (request.method === "POST" && url.pathname === "/__fixture/repos/rename") {
      const { from, to } = (await request.json()) as { from: string; to: string };
      const repo = repos.get(from);
      if (repo === undefined)
        return Response.json({ error: `no seeded repository ${from}` }, { status: 404 });
      return changeRepos(() => {
        repos.delete(from);
        repos.set(to, {
          ...repo,
          database_id: databaseIdOf(from, repo),
          node_id: nodeIdOf(from, repo),
        });
        for (const [old, current] of renamedTo) if (current === from) renamedTo.set(old, to);
        renamedTo.set(from, to);
        renamedTo.delete(to);
      });
    }

    if (request.method === "GET" && url.pathname === "/__fixture/requests") {
      return Response.json({
        bootstrap,
        check_runs: readsOf(checkRunReads),
        previews: previewReads,
        repositories: Object.fromEntries(
          [...repos].map(([fullName, repo]) => [
            fullName,
            {
              app_readable: repo.installation_missing !== true,
              database_id: databaseIdOf(fullName, repo),
              node_id: nodeIdOf(fullName, repo),
            },
          ])
        ),
        snippets: readsOf(snippetReads),
        ...answeredRequests(),
        paths: pathReads,
      });
    }

    if (request.method === "PUT" && url.pathname === "/__fixture/requests") {
      forgetRequests();
      return Response.json({ ok: true });
    }

    if (request.method === "PUT" && url.pathname === "/__fixture/delays") {
      const setting = delaySettingOf(await request.json());
      if (typeof setting === "string") return Response.json({ error: setting }, { status: 400 });
      ({ delays, everyNth } = setting);
      routeOrdinals = new Map();
      return Response.json({ ok: true });
    }

    if (request.method === "PUT" && url.pathname === "/__fixture/rate_limit") {
      const setting = (await request.json()) as { core_reset_after_s?: unknown } | null;
      if (setting === null) {
        coreRate = undefined;
        return Response.json({ ok: true });
      }
      const after = setting.core_reset_after_s;
      if (typeof after !== "number" || !Number.isInteger(after) || after < 1 || after > 3600) {
        return Response.json(
          { error: "core_reset_after_s must be a whole number of seconds from 1 to 3600" },
          { status: 400 }
        );
      }
      coreRate = { first_read_ms: null, reset_after_s: after, reset_s: 0, used: new Map() };
      return Response.json({ ok: true });
    }

    if (request.method === "PUT" && url.pathname === "/__fixture/faults") {
      faults = (await request.json()) as FakeFault[];
      faultsSpent = new Map();
      return Response.json({ ok: true });
    }

    if (request.method === "PUT" && url.pathname === "/__fixture/gate") {
      gate?.release();
      const spec = (await request.json()) as FakeGate | null;
      const { promise: opened, resolve: release } = Promise.withResolvers<void>();
      gate = spec === null ? undefined : { fired: null, opened, release, released: false, spec };
      return Response.json({ ok: true });
    }

    if (request.method === "POST" && url.pathname === "/__fixture/gate/release") {
      if (gate === undefined) return Response.json({ message: "no gate is set" }, { status: 409 });
      gate.released = true;
      gate.release();
      return Response.json({ fired: gate.fired, ok: true });
    }

    if (request.method === "POST" && url.pathname === "/__fixture/oauth/expire") {
      const { login } = (await request.json()) as { login: string };
      return Response.json({ expired: expireAccessTokens(login) });
    }

    if (url.pathname === "/__fixture/oauth") {
      if (request.method === "PUT") {
        seedOAuth((await request.json()) as OAuthSeed | undefined);
        return Response.json({ ok: true });
      }
      if (request.method === "GET") return Response.json(oauthState());
    }

    const user = url.pathname.match(/^\/__fixture\/github\/users\/([^/]+)$/);
    if (request.method === "PATCH" && user !== null) {
      const refused = changeUser(decodeURIComponent(user[1] ?? ""), await request.json());
      return refused === undefined
        ? Response.json({ ok: true })
        : Response.json({ error: refused }, { status: 404 });
    }

    if (request.method === "PATCH" && url.pathname === "/__fixture/rate") {
      const refused = setRate(await request.json());
      return refused === undefined
        ? Response.json({ ok: true })
        : Response.json({ error: refused }, { status: 400 });
    }

    if (url.pathname === "/__fixture/holds") {
      if (request.method === "POST") return Response.json({ id: addHold(await request.json()).id });
      if (request.method === "GET") return Response.json(listHolds());
    }
    const released = url.pathname.match(/^\/__fixture\/holds\/([^/]+)\/release$/);
    if (request.method === "POST" && released !== null) {
      return releaseHold(released[1] ?? "")
        ? new Response(null, { status: 204 })
        : Response.json({ error: "no such hold" }, { status: 404 });
    }

    if (url.pathname === "/login/oauth/authorize") {
      if (request.method === "GET") return authorizePage(url, request);
      if (request.method === "POST") return authorizeDecision(request);
    }
    if (request.method === "POST" && url.pathname === "/login/oauth/access_token") {
      server.timeout(request, 0);
      return accessToken(request);
    }
    if (request.method === "GET" && url.pathname === "/user") return userAnswer(request);
    const revocation = url.pathname.match(/^\/applications\/([^/]+)\/(token|grant)$/);
    if (request.method === "DELETE" && revocation !== null) {
      return revoke(
        request,
        decodeURIComponent(revocation[1] ?? ""),
        revocation[2] as "token" | "grant"
      );
    }

    const installation = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/installation$/);
    if (request.method === "GET" && installation !== null) {
      bootstrap.installation_lookup++;
      const repo = repos.get(`${installation[1]}/${installation[2]}`);
      if (repo === undefined || repo.installation_missing === true) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        app_slug: "dispatch-e2e",
        events: eventsOf(repo),
        id: repo.installation_id,
        permissions: permissionsOf(repo),
      });
    }

    if (
      request.method === "POST" &&
      /^\/app\/installations\/\d+\/access_tokens$/.test(url.pathname)
    ) {
      bootstrap.token_mint++;
      const id = Number(url.pathname.split("/")[3]);
      const lifetime = [...repos.values()].find(
        (repo) => repo.installation_id === id && repo.token_lifetime_s !== undefined
      )?.token_lifetime_s;
      return Response.json(
        {
          expires_at: new Date(Date.now() + (lifetime ?? 60 * 60) * 1000).toISOString(),
          token: `ghs_fake_${id}`,
        },
        { status: 201 }
      );
    }

    if (request.method === "GET" && url.pathname === "/app/installations") {
      bootstrap.installations_list++;
      const installations = new Map<number, FakeRepo>();
      for (const repo of repos.values()) installations.set(repo.installation_id, repo);
      return Response.json(
        [...installations.values()].map((repo) => ({
          account: { login: "acme" },
          app_slug: "dispatch-e2e",
          events: eventsOf(repo),
          id: repo.installation_id,
          permissions: permissionsOf(repo),
        }))
      );
    }

    const byId = url.pathname.match(/^\/app\/installations\/(\d+)$/);
    if (request.method === "GET" && byId !== null) {
      const id = Number(byId[1]);
      const repo = [...repos.values()].find((each) => each.installation_id === id);
      if (repo === undefined) return Response.json({ message: "Not Found" }, { status: 404 });
      return Response.json({
        account: { login: "acme" },
        app_slug: "dispatch-e2e",
        events: eventsOf(repo),
        id,
        permissions: permissionsOf(repo),
      });
    }

    if (request.method === "GET" && url.pathname === "/installation/repositories") {
      const installationId = Number(
        request.headers.get("Authorization")?.replace("Bearer ghs_fake_", "")
      );
      return Response.json({
        repositories: [...repos]
          .filter(([, repo]) => repo.installation_id === installationId)
          .map(([fullName, repo]) => ({
            full_name: fullName,
            id: databaseIdOf(fullName, repo),
            node_id: nodeIdOf(fullName, repo),
          })),
      });
    }

    if (request.method === "POST" && url.pathname === "/graphql") {
      const body = await request.text();
      const read = JSON.parse(body) as { query?: string; variables?: Record<string, string> };
      if (read.query?.includes("repository(") === true) {
        return repositoryRead(request, read.query, read.variables ?? {}, body, server);
      }
      return Response.json({
        data: {
          search: { issueCount: 0, nodes: [], pageInfo: { endCursor: "", hasNextPage: false } },
        },
      });
    }

    if (request.method === "GET" && url.pathname === "/rate_limit" && coreRate !== undefined) {
      const id = installationOf(request);
      if (id !== null) return rateLimitAnswer(coreRate, id);
    }
    const workflows = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/actions\/workflows$/);
    if (
      request.method === "GET" &&
      workflows !== null &&
      coreRate !== undefined &&
      repos.has(`${workflows[1]}/${workflows[2]}`)
    ) {
      return Response.json({ total_count: 0, workflows: [] });
    }

    const workflowRuns = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/actions\/workflows\/[^/]+\/runs$/
    );
    if (request.method === "GET" && workflowRuns !== null) {
      if (!repos.has(`${workflowRuns[1]}/${workflowRuns[2]}`)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({ total_count: 0, workflow_runs: [] });
    }

    const workflow = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/actions\/workflows\/([^/]+)$/);
    if (request.method === "GET" && workflow !== null) {
      const repo = repos.get(`${workflow[1]}/${workflow[2]}`);
      if (
        repo === undefined ||
        request.headers.get("Authorization") !== `Bearer ghs_fake_${repo.installation_id}`
      ) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const name = decodeURIComponent(workflow[3] ?? "");
      const path = repo.workflows?.find(
        (path) => path === name || path.slice(path.lastIndexOf("/") + 1) === name
      );
      return path === undefined
        ? Response.json({ message: "Not Found" }, { status: 404 })
        : Response.json({ path });
    }

    const commitWorkflowRuns = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/actions\/runs$/);
    if (request.method === "GET" && commitWorkflowRuns !== null) {
      const repo = repos.get(`${commitWorkflowRuns[1]}/${commitWorkflowRuns[2]}`);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const headSHA = url.searchParams.get("head_sha") ?? "";
      const runs = repo.workflow_runs?.[headSHA] ?? [];
      return Response.json({
        total_count: runs.length,
        workflow_runs: pageOf(runs, url).map((run) => ({ ...run, head_sha: headSHA })),
      });
    }

    const pull = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)$/);
    if (request.method === "GET" && pull !== null) {
      const pullRepo = repos.get(`${pull[1]}/${pull[2]}`);
      if (hiddenFromInstallation(pullRepo, request)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const seeded = pullRepo?.pulls?.[pull[3] ?? ""];
      if (seeded === undefined) {
        return Response.json({ message: "fixture has no pull request" }, { status: 500 });
      }
      const answer = pullResponse(`${pull[1]}/${pull[2]}`, Number(pull[3]), seeded);
      if (seeded.history === undefined) return Response.json(answer);
      return Response.json({
        ...answer,
        commits: seeded.history.commits ?? seeded.messages?.length ?? 0,
      });
    }

    const pullCommits = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/pulls\/(\d+)\/commits$/);
    if (request.method === "GET" && pullCommits !== null) {
      const pullRepo = repos.get(`${pullCommits[1]}/${pullCommits[2]}`);
      const seeded = hiddenFromInstallation(pullRepo, request)
        ? undefined
        : pullRepo?.pulls?.[pullCommits[3] ?? ""];
      if (seeded === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const commits = commitsOf(Number(pullCommits[3]), seeded);
      if (seeded.history === undefined) return Response.json(pageOf(commits, url));
      const listed = linkedPageOf(commits.slice(-pullCommitListCap), url);
      return Response.json(listed.page, { headers: listed.headers });
    }

    const issue = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/issues\/(\d+)$/);
    if (request.method === "GET" && issue !== null) {
      const fullName = `${issue[1]}/${issue[2]}`;
      const seeded = repos.get(fullName)?.pulls?.[issue[3] ?? ""];
      if (seeded !== undefined) {
        const page = `https://github.com/${fullName}/pull/${issue[3]}`;
        return Response.json({
          body: seeded.body ?? null,
          html_url: page,
          number: Number(issue[3]),
          pull_request: {
            html_url: page,
            merged_at: seeded.merged_at ?? null,
            url: `https://api.github.com/repos/${fullName}/pulls/${issue[3]}`,
          },
          state: seeded.state,
          title: seeded.title,
          updated_at: seeded.updated_at ?? "2026-01-01T00:00:00Z",
        });
      }
    }

    const checkRuns = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/check-runs$/
    );
    if (request.method === "GET" && checkRuns !== null) {
      const fullName = `${checkRuns[1]}/${checkRuns[2]}`;
      const sha = checkRuns[3] ?? "";
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      countCheckRunRead(fullName, sha);
      const fault = repo.check_run_faults?.[sha];
      if (fault !== undefined && "status" in fault) {
        return Response.json({ message: "Server Error" }, { status: fault.status });
      }
      if (fault !== undefined) {
        server.timeout(request, 0);
        await Bun.sleep(fault.hold_ms);
      }
      const runs = repo.check_runs?.[sha] ?? [];
      const listed = linkedPageOf(runs, url);
      return Response.json(
        {
          check_runs: listed.page.map(
            ({
              app_id,
              check_suite_id,
              completed_at,
              html_url,
              output,
              pull_requests,
              pull_requests_base,
              ...run
            }) => ({
              ...run,
              app: app_id === null ? null : { id: app_id ?? 15368, slug: "github-actions" },
              check_suite: { id: check_suite_id },
              completed_at: completed_at ?? null,
              head_sha: sha,
              html_url: html_url ?? `https://github.com/${fullName}/runs/${run.id}`,
              output: output ?? { summary: null, title: null },
              pull_requests: listedPulls(fullName, pull_requests, pull_requests_base),
            })
          ),
          total_count: runs.length,
        },
        { headers: listed.headers }
      );
    }

    const checkSuites = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/check-suites$/
    );
    if (request.method === "GET" && checkSuites !== null) {
      const fullName = `${checkSuites[1]}/${checkSuites[2]}`;
      const sha = checkSuites[3] ?? "";
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const suites = repo.check_suites?.[sha] ?? [];
      return Response.json({
        check_suites: pageOf(suites, url).map(
          ({
            app_id,
            head_branch,
            latest_check_runs_count,
            pull_requests,
            pull_requests_base,
            updated_at,
            ...suite
          }) => ({
            ...suite,
            app: {
              id: app_id ?? 15368,
              slug: app_id === undefined || app_id === 15368 ? "github-actions" : `app-${app_id}`,
            },
            head_branch: head_branch ?? null,
            head_sha: sha,
            latest_check_runs_count: latest_check_runs_count ?? 0,
            pull_requests: listedPulls(fullName, pull_requests, pull_requests_base),
            repository: { full_name: fullName },
            updated_at: updated_at ?? "2026-01-01T00:00:00Z",
          })
        ),
        total_count: suites.length,
      });
    }

    const commitStatuses = url.pathname.match(
      /^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/statuses$/
    );
    if (request.method === "GET" && commitStatuses !== null) {
      const fullName = `${commitStatuses[1]}/${commitStatuses[2]}`;
      const repo = repos.get(fullName);
      if (repo === undefined || !heldCommits(repo).has(commitStatuses[3] ?? "")) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json([]);
    }

    const commitPulls = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)\/pulls$/);
    if (request.method === "GET" && commitPulls !== null) {
      const fullName = `${commitPulls[1]}/${commitPulls[2]}`;
      const repo = repos.get(fullName);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const sha = commitPulls[3] ?? "";
      if (repo.gone_commits?.includes(sha)) {
        return Response.json({ message: `No commit found for SHA: ${sha}` }, { status: 422 });
      }
      const entries = repo.commit_pulls?.[sha] ?? [];
      const pulls = entries.flatMap((entry) => {
        const named = commitPullOf(fullName, entry);
        const seeded =
          named === undefined ? undefined : repos.get(named.repo)?.pulls?.[String(named.number)];
        if (named === undefined || seeded === undefined) return [];
        return [pullResponse(named.repo, named.number, seeded)];
      });
      if (repo.commit_pulls_paged !== true) return Response.json(pulls);
      const paged = linkedPageOf(pulls, url);
      return Response.json(paged.page, { headers: paged.headers });
    }

    const compare = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/compare\/(.+)$/);
    if (request.method === "GET" && compare !== null) {
      const fullName = `${compare[1]}/${compare[2]}`;
      const range = decodeURIComponent(compare[3] ?? "");
      const history = historyOfRange(fullName, range);
      if (history !== undefined) return historyCompare(fullName, range, history, url);
      const repo = repos.get(fullName);
      const [base, head] = range.split("...", 2);
      if (repo === undefined || base === undefined || head === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const commits = repo.branch_commits?.[base] ?? [];
      const held = commits.indexOf(head);
      const compared =
        held === -1
          ? Object.entries(repo.pulls ?? {}).find(([, pull]) => pull.head_sha === head)
          : undefined;
      const ahead = compared === undefined ? [] : commitsOf(Number(compared[0]), compared[1]);
      return Response.json({
        commits: pageOf(ahead, url),
        status: held === -1 ? "diverged" : held === commits.length - 1 ? "identical" : "behind",
        total_commits: ahead.length,
      });
    }

    const branchRef = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/git\/ref\/heads\/([^/]+)$/);
    if (request.method === "GET" && branchRef !== null) {
      const repo = repos.get(`${branchRef[1]}/${branchRef[2]}`);
      const branch = decodeURIComponent(branchRef[3] ?? "");
      if (repo === undefined || !(repo.branches ?? ["main"]).includes(branch)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        object: { sha: commitFor(repo), type: "commit" },
        ref: `refs/heads/${branch}`,
      });
    }

    const commit = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/commits\/([^/]+)$/);
    if (request.method === "GET" && commit !== null) {
      const repo = repos.get(`${commit[1]}/${commit[2]}`);
      if (repo === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const ref = decodeURIComponent(commit[3] ?? "");
      const isSHA = /^[0-9a-f]{40}$/.test(ref);
      if (isSHA && !heldCommits(repo).has(ref)) {
        return Response.json({ message: `No commit found for SHA: ${ref}` }, { status: 422 });
      }
      const sha = isSHA ? ref : commitFor(repo);
      if (request.headers.get("Accept") === "application/vnd.github.sha") {
        return new Response(sha, { headers: { "Content-Type": "application/vnd.github.sha" } });
      }
      return Response.json({ sha });
    }

    const tree = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/git\/trees\/([^/]+)$/);
    if (request.method === "GET" && tree !== null) {
      const repo = repos.get(`${tree[1]}/${tree[2]}`);
      const dir = decodeURIComponent(tree[3] ?? "").split(":", 2)[1];
      if (repo === undefined || (dir !== DISPATCH_DIR && dir !== ARCHITECTURE_DIR)) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      const archTreeSha = `tree-${commitFor(repo)}`;
      if (dir === DISPATCH_DIR) {
        return Response.json({
          sha: `dispatch-${commitFor(repo)}`,
          truncated: false,
          tree: [{ path: "architecture", mode: "040000", type: "tree", sha: archTreeSha }],
        });
      }
      const files = repo.files ?? {};
      return Response.json({
        sha: archTreeSha,
        truncated: false,
        tree: Object.keys(files).map((name) => ({
          path: name,
          mode: "100644",
          type: "blob",
          sha: `blob-${name}`,
          size: Buffer.byteLength(files[name] ?? ""),
        })),
      });
    }

    const blob = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)\/git\/blobs\/blob-(.+)$/);
    if (request.method === "GET" && blob !== null) {
      const content = repos.get(`${blob[1]}/${blob[2]}`)?.files?.[blob[3] ?? ""];
      if (content === undefined) {
        return Response.json({ message: "Not Found" }, { status: 404 });
      }
      return Response.json({
        content: Buffer.from(content).toString("base64"),
        encoding: "base64",
      });
    }

    const repository = url.pathname.match(/^\/repos\/([^/]+)\/([^/]+)$/);
    if (request.method === "GET" && repository !== null) {
      const fullName = `${repository[1]}/${repository[2]}`;
      const authorization = request.headers.get("Authorization");
      const credential = credentialOf(authorization);
      const arrival = recordArrival({
        ...credential,
        kind: credential.user_id === undefined ? "visibility" : "proof",
        outcome: "answered",
        repo: fullName,
        transport: "rest",
      });
      previewReads.push(arrival);
      const answer = restRepositoryAnswer(fullName, authorization, arrival);
      server.timeout(request, 0);
      await waitForHolds("repository", { login: credential.login, repo: fullName });
      return answer;
    }

    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return new Response("not found", { status: 404 });
  },
};

function serveOn(hostname: string, port: number) {
  return Bun.serve({
    hostname,
    port,
    fetch(request, server) {
      const path = new URL(request.url).pathname;
      if (request.method === "GET" && !path.startsWith("/__fixture/")) {
        pathReads[path] = (pathReads[path] ?? 0) + 1;
      }
      if (path.startsWith("/__fixture/") || path === "/healthz") {
        return fake.answer(request, server);
      }
      return answerCounted(request, server, () => fake.answer(request, server));
    },
  });
}

const listener = serveOnLoopbacks("fake github", harnessPorts().fakeGithub, serveOn).v4;

console.log(`fake github listener on 127.0.0.1:${listener.port}`);
