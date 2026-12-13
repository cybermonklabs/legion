/** What the GitHub account, snippet and shared-cache rows of the verified OIDC profile share: the
 *  fake GitHub's one OAuth App and its users, a browser's link through Settings, the account status
 *  read of both API versions, the snippet read a row asks a process for, and the scans for token
 *  values in the database, the logs and the pages.
 *
 *  The production contracts these rows hold (the account status route and its states, the Settings
 *  section and its actions, the snippet route's headers, the durable tables' naming) are each
 *  named where a helper reads them, so the implementation they are written ahead of meets them in
 *  one place. */
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import type { APIResponse, BrowserContext, Locator, Page, Response } from "@playwright/test";

import { e2eAgentToken } from "./api";
import {
  type FakeGithubUser,
  fakeGithubOAuth,
  seedFakeGithubOAuth,
  signInToFakeGithub,
} from "./fake-github-helpers";
import { stackValue } from "./harness-ports";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { sql } from "./psql";
import { expect } from "./test";
import { dispatchOrigin } from "./verified-identity";

/** The existing App's client id run-server.sh gives every server (DISPATCH_APP_CLIENT_ID): the
 *  link reuses it, and the fake GitHub's OAuth App is registered under it. */
export const appClientId = "Iv1.e2efake";

/** The GitHub users of the rows, each a numeric identity of its own. */
export const githubUsers = {
  alice: { id: 7_100_001, login: "octo-alice" },
  aliceReassigned: { id: 7_100_003, login: "octo-alice-two" },
  bob: { id: 7_100_002, login: "octo-bob" },
} as const satisfies Record<string, FakeGithubUser>;

/** The ONE callback the fake GitHub's App registers: the canonical origin's
 *  `/auth/github/callback`, run-server.sh's DISPATCH_GITHUB_LINK_CALLBACK_URL. Every
 *  authorization naming any other address is refused 400, from whichever origin it started. */
export function registeredCallback(origin: string = dispatchOrigin()): string {
  return `${origin}/auth/github/callback`;
}

/** Registers the fake GitHub's OAuth App with its one callback at `origin` and the users `users`
 *  give, each with its repositories' authority, forgetting every token of the seed before. */
export async function seedGithubLinking(
  users: readonly FakeGithubUser[],
  origin: string = dispatchOrigin()
): Promise<void> {
  await seedFakeGithubOAuth({
    client_id: appClientId,
    redirect_uri: registeredCallback(origin),
    users: Object.fromEntries(users.map((user) => [user.login, user])),
  });
}

/** The GitHub account status both API versions answer a verified browser principal, with no token
 *  in it: connected, needing reconnect, or unlinked; the numeric GitHub id as a decimal string and
 *  the login, null when unlinked; and the connection generation, which unlink, relink and
 *  revocation advance. */
export interface GithubAccountStatus {
  readonly state: "connected" | "reconnect_required" | "unlinked";
  readonly github_user_id: string | null;
  readonly github_login: string | null;
  readonly connection_generation: string;
}

/** `GET /api/v{version}/me/github-account` as `context`'s browser sends it to `origin`, pinned to
 *  `process` when it is given: the answer's status and body. */
export async function readGithubAccount(
  context: BrowserContext,
  version: 1 | 2,
  options: { readonly origin?: string; readonly process?: DispatchProcess } = {}
): Promise<{ readonly status: number; readonly body: unknown; readonly text: string }> {
  const origin = options.origin ?? dispatchOrigin();
  const response = await context.request.get(`${origin}/api/v${version}/me/github-account`, {
    headers: options.process === undefined ? {} : pinnedTo(options.process),
  });
  const text = await response.text();
  let body: unknown = null;
  try {
    body = JSON.parse(text);
  } catch {
    body = null;
  }
  return { body, status: response.status(), text };
}

/** The status both versions answer `context`, which must be the same 200 from each. */
export async function githubAccount(
  context: BrowserContext,
  options: { readonly origin?: string; readonly process?: DispatchProcess } = {}
): Promise<GithubAccountStatus> {
  const [v1, v2] = await Promise.all([
    readGithubAccount(context, 1, options),
    readGithubAccount(context, 2, options),
  ]);
  expect(v1.status, `GET /api/v1/me/github-account: ${v1.text}`).toBe(200);
  expect(v2.status, `GET /api/v2/me/github-account: ${v2.text}`).toBe(200);
  expect(v2.body, "both API versions answer one account status").toEqual(v1.body);
  return v1.body as GithubAccountStatus;
}

/** Holds `context`'s account to `user`'s link through both versions. */
export async function expectLinked(
  context: BrowserContext,
  user: FakeGithubUser,
  options: { readonly origin?: string } = {}
): Promise<GithubAccountStatus> {
  const status = await githubAccount(context, options);
  expect(status, "the linked account, as GitHub's /user named it").toMatchObject({
    github_login: user.login,
    github_user_id: String(user.id),
    state: "connected",
  });
  return status;
}

/** Holds `context`'s account to no link. */
export async function expectUnlinked(
  context: BrowserContext,
  options: { readonly origin?: string } = {}
): Promise<GithubAccountStatus> {
  const status = await githubAccount(context, options);
  expect(status, "an unlinked account").toMatchObject({
    github_login: null,
    github_user_id: null,
    state: "unlinked",
  });
  return status;
}

/** The Settings section of the GitHub account: `<section aria-labelledby>` under the heading
 *  "GitHub account", beside the personal credential sections. */
export function githubAccountSection(page: Page): Locator {
  return page.getByRole("region", { name: "GitHub account" });
}

/** The section's action named `name` (Connect GitHub, Reconnect GitHub, Disconnect GitHub), a
 *  button or a link. */
export function githubAction(page: Page, name: string): Locator {
  const section = githubAccountSection(page);
  return section
    .getByRole("button", { exact: true, name })
    .or(section.getByRole("link", { exact: true, name }));
}

/** The fake GitHub's consent page for the App, which a browser reaches once Dispatch sends it to
 *  authorize. */
export function consentPage(page: Page): Locator {
  return page.getByRole("heading", { level: 1, name: `Authorize ${appClientId}` });
}

/** Opens Settings at `origin`, presses `action` and waits for the fake GitHub's consent page: the
 *  browser is signed in to the fake as `githubLogin`. Starting a link changes state, so the action
 *  is a same-origin `POST /auth/github/start` at the origin where the person is (a form's
 *  navigation, under the server's existing origin guard), never a GET; the server answers it with a
 *  redirect to GitHub's authorization. */
export async function startLink(
  page: Page,
  githubLogin: string,
  options: { readonly origin?: string; readonly action?: string } = {}
): Promise<void> {
  const origin = options.origin ?? dispatchOrigin();
  await signInToFakeGithub(page.context(), githubLogin);
  await page.goto(`${origin}/settings`);
  const started = page.waitForRequest(
    (request) => new URL(request.url()).pathname === "/auth/github/start"
  );
  await githubAction(page, options.action ?? "Connect GitHub").click();
  const start = await started;
  expect(start.method(), "the link start, a state-changing request").toBe("POST");
  expect(new URL(start.url()).origin, "the origin the link starts at").toBe(origin);
  await expect(consentPage(page)).toBeVisible();
  await expect(page.locator("[data-github-login]")).toHaveText(githubLogin);
}

/** A callback's terminal result once a browser opened it: `callback` when the callback itself
 *  answered with no relay (a refusal), or `completion` when it relayed and the relay's same-origin
 *  `POST /auth/github/complete` was answered. What each step carried is kept for the rows' checks:
 *  the callback's answer, the relay document's address and headers, and, as the completion POST
 *  left the page, its origin, its cookies and Referer, the page's own address at that moment, and
 *  how many codes the fake GitHub had exchanged by then. */
export interface CallbackResult {
  readonly stage: "callback" | "completion";
  /** The terminal answer's status: the callback's refusal or the completion's answer. */
  readonly status: number;
  readonly exchangesAtOpen: number;
  readonly callback: {
    readonly url: string;
    readonly status: number;
    readonly headers: Record<string, string>;
  };
  readonly relay?: { readonly url: string; readonly headers: Record<string, string> };
  readonly completion?: {
    readonly origin: string;
    readonly cookie: string;
    readonly referer: string | undefined;
    readonly pageUrl: string;
    readonly exchangesBefore: number;
  };
}

const pathOf = (response: Response) => new URL(response.url()).pathname;
const withoutFragment = (url: string) => url.split("#")[0] ?? url;

/** Opens a callback through `open` (a navigation to its address, or the consent page's Authorize)
 *  and waits for its terminal result, never navigating away first: a slow completion is waited
 *  for, not cancelled, so a refusal is the server's answer and not a POST the page dropped.
 *
 *  The contract it reads: the ONE callback at `DISPATCH_SERVER_URL` answers a redirect (302 or
 *  303) to the relay document, `GET /auth/github/complete` at the initiating origin the signed
 *  state names, with the code and the state in the URL fragment (`#code=…&state=…`) and never the
 *  code in the query; the relay removes the fragment (`history.replaceState`) and posts
 *  `POST /auth/github/complete` to its own origin. A callback that refuses answers 4xx and relays
 *  nowhere. `callbackRelay` holds the relay by holding the callback's own request. */
export async function settleCallback(
  page: Page,
  open: () => Promise<unknown>
): Promise<CallbackResult> {
  const responses: Response[] = [];
  const collect = (response: Response) => responses.push(response);
  page.on("response", collect);
  let posted: CallbackResult["completion"];
  const completeRoute = "**/auth/github/complete**";
  await page.route(completeRoute, async (route) => {
    const request = route.request();
    if (request.method() === "POST" && posted === undefined) {
      const headers = await request.allHeaders();
      posted = {
        cookie: headers.cookie ?? "",
        exchangesBefore: (await fakeGithubOAuth()).counts.token_code ?? 0,
        origin: new URL(request.url()).origin,
        pageUrl: page.url(),
        referer: headers.referer,
      };
    }
    await route.fallback();
  });
  try {
    const exchangesAtOpen = (await fakeGithubOAuth()).counts.token_code ?? 0;
    const callback = page.waitForResponse(
      (response) => pathOf(response) === "/auth/github/callback"
    );
    const completion = page.waitForResponse(
      (response) =>
        pathOf(response) === "/auth/github/complete" && response.request().method() === "POST"
    );
    completion.catch(() => undefined);
    await open();
    const answer = await callback;
    const answered = { headers: answer.headers(), status: answer.status(), url: answer.url() };
    if (answer.status() < 300 || answer.status() >= 400) {
      return { callback: answered, exchangesAtOpen, stage: "callback", status: answer.status() };
    }
    const relayUrl = new URL(answer.headers().location ?? "", answer.url()).href;
    const done = await completion;
    const relayDocument = responses.find(
      (response) =>
        response.request().method() === "GET" &&
        withoutFragment(response.url()) === withoutFragment(relayUrl)
    );
    return {
      callback: answered,
      completion: posted,
      exchangesAtOpen,
      relay: { headers: relayDocument?.headers() ?? {}, url: relayUrl },
      stage: "completion",
      status: done.status(),
    };
  } finally {
    page.off("response", collect);
    await page.unroute(completeRoute);
  }
}

/** Holds a callback's result to the approved relay, started at `initiatingOrigin`: the callback
 *  exchanged nothing and relayed with `Referrer-Policy: no-referrer` and `Cache-Control: no-store`
 *  to that origin, the code in the fragment and never the query; the relay document sent the same
 *  headers and removed the fragment before it posted; the completion was posted from that same
 *  origin with no Referer; and the fake GitHub exchanged no code before that POST. */
export function expectRelayedCompletion(result: CallbackResult, initiatingOrigin: string): void {
  expect(
    result.stage,
    `the callback relayed to a completion: ${JSON.stringify(result.callback)}`
  ).toBe("completion");
  expect(result.callback.status, "the callback's redirect").toBeGreaterThanOrEqual(300);
  expect(result.callback.status, "the callback's redirect").toBeLessThan(400);
  expect(result.callback.headers["referrer-policy"], "the callback's Referrer-Policy").toBe(
    "no-referrer"
  );
  expect(result.callback.headers["cache-control"] ?? "", "the callback's Cache-Control").toContain(
    "no-store"
  );
  const relay = new URL(result.relay?.url ?? "about:blank");
  expect(relay.origin, "the origin the callback relays to: the one the link started at").toBe(
    initiatingOrigin
  );
  expect(relay.pathname, "the relay document's path").toBe("/auth/github/complete");
  expect(relay.searchParams.has("code"), "a code in the relay's query").toBe(false);
  expect(
    new URLSearchParams(relay.hash.slice(1)).get("code") ?? "",
    "the code in the relay's fragment"
  ).not.toBe("");
  expect(result.relay?.headers["referrer-policy"], "the relay document's Referrer-Policy").toBe(
    "no-referrer"
  );
  expect(
    result.relay?.headers["cache-control"] ?? "",
    "the relay document's Cache-Control"
  ).toContain("no-store");
  expect(result.completion?.origin, "the completion POST's origin").toBe(initiatingOrigin);
  expect(result.completion?.pageUrl ?? "", "the relay's address as it posted").not.toContain(
    "code="
  );
  expect(result.completion?.referer, "the completion POST's Referer").toBeUndefined();
  expect(
    result.completion?.exchangesBefore,
    "codes the fake GitHub exchanged before the completion POST"
  ).toBe(result.exchangesAtOpen);
}

/** Holds a callback's result to a refusal: the callback or the completion answered 4xx, never a
 *  server error, and the fake GitHub exchanged no code for it. */
export async function expectRefusedCallback(result: CallbackResult, what: string): Promise<void> {
  expect(result.status, `${what}: the terminal answer (${result.stage})`).toBeGreaterThanOrEqual(
    400
  );
  expect(result.status, `${what}: the terminal answer (${result.stage})`).toBeLessThan(500);
  expect((await fakeGithubOAuth()).counts.token_code ?? 0, `${what}: codes exchanged`).toBe(
    result.exchangesAtOpen
  );
}

/** Presses Authorize on the consent page and waits for the callback's terminal result. */
export function authorizeAndComplete(page: Page): Promise<CallbackResult> {
  return settleCallback(page, () =>
    page.getByRole("button", { exact: true, name: "Authorize" }).click()
  );
}

/** Opens `callbackUrl` with its relay held: the callback answers, its Location is read, and the
 *  relay document never loads, so no completion is posted. Answers the relay address, which a row
 *  may then open where it chooses (another hostname, another browser). The callback must answer a
 *  redirect.
 *
 *  The relay is a redirect hop of the callback's navigation, and Playwright calls no route handler
 *  for a redirect hop, so the hold is on the callback's own request: its answer is fetched without
 *  following the redirect, and the browser's navigation is aborted before it reaches the relay. */
export async function callbackRelay(page: Page, callbackUrl: string): Promise<URL> {
  const answers: { location: string; status: number; url: string }[] = [];
  const callback = (url: URL) => url.pathname === "/auth/github/callback";
  await page.route(callback, async (route) => {
    const answer = await route.fetch({ maxRedirects: 0 });
    answers.push({
      location: answer.headers().location ?? "",
      status: answer.status(),
      url: route.request().url(),
    });
    await route.abort();
  });
  try {
    // The held callback aborts the navigation.
    await page.goto(callbackUrl).catch(() => undefined);
    await expect.poll(() => answers.length, "the callback's answer").toBeGreaterThan(0);
  } finally {
    await page.unroute(callback);
  }
  const answer = answers[0];
  expect(answer?.status, "the callback's redirect to its relay").toBeGreaterThanOrEqual(300);
  expect(answer?.status, "the callback's redirect to its relay").toBeLessThan(400);
  return new URL(answer?.location ?? "", answer?.url);
}

/** Opens a relay address directly, as another hostname or another browser would, and waits for
 *  the completion its document posts and the server's answer to it. */
export async function settleRelay(
  page: Page,
  relayUrl: string
): Promise<{ readonly status: number; readonly origin: string; readonly exchangesAtOpen: number }> {
  const exchangesAtOpen = (await fakeGithubOAuth()).counts.token_code ?? 0;
  const completion = page.waitForResponse(
    (response) =>
      pathOf(response) === "/auth/github/complete" && response.request().method() === "POST"
  );
  await page.goto(relayUrl);
  const done = await completion;
  return { exchangesAtOpen, origin: new URL(done.url()).origin, status: done.status() };
}

/** The whole link through Settings: start at `origin` with `action` (Connect GitHub unless named),
 *  authorize as `user`, complete through the relay at that same origin, and hold the section to
 *  the link it shows. Answers the result. */
export async function linkThroughSettings(
  page: Page,
  user: FakeGithubUser,
  options: { readonly origin?: string; readonly action?: string } = {}
): Promise<CallbackResult> {
  const origin = options.origin ?? dispatchOrigin();
  await startLink(page, user.login, options);
  const result = await authorizeAndComplete(page);
  expectRelayedCompletion(result, origin);
  expect(result.status, "the same-origin completion's answer").toBeLessThan(400);
  await expect(page).toHaveURL(
    new RegExp(`^${origin.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}/settings(?:[?#].*)?$`)
  );
  await expect(githubAction(page, "Disconnect GitHub")).toBeVisible();
  await expect(githubAccountSection(page)).toContainText(user.login);
  return result;
}

/** The snippet route's answer to `context` for the lines `from` to `to` of the blob `blob` of
 *  `repo`, through API version `version`, pinned to `process` when it is given. */
export async function readSnippet(
  context: BrowserContext,
  repo: string,
  query: { readonly blob: string; readonly from: number; readonly to?: number },
  options: {
    readonly version?: 1 | 2;
    readonly process?: DispatchProcess;
    readonly origin?: string;
  } = {}
): Promise<SnippetRead> {
  const params = new URLSearchParams({ blob: query.blob, from: String(query.from) });
  if (query.to !== undefined) params.set("to", String(query.to));
  const url = `${options.origin ?? dispatchOrigin()}/api/v${options.version ?? 1}/repositories/${repo}/snippet?${params}`;
  const started = Date.now();
  const response = await context.request.get(url, {
    headers: options.process === undefined ? {} : pinnedTo(options.process),
  });
  return snippetReadOf(response, started);
}

/** One answer of the snippet route: its status, its lines (null where it drew none), its whole
 *  text, and the headers real Dispatch writes on both versions — `Cache-Control: private,
 *  no-store`, the repository's numeric id in X-Dispatch-Snippet-Repository-ID and the
 *  rounded-down remaining authority in X-Dispatch-Snippet-Validity-Ms — with the moment its
 *  request started. */
export interface SnippetRead {
  readonly status: number;
  readonly lines: readonly string[] | null;
  /** The commit the lines were read at: the link's own, or the one its branch named. */
  readonly commit: string | null;
  readonly text: string;
  readonly cacheControl: string | null;
  readonly repositoryId: string | null;
  readonly validityMs: number | null;
  readonly startedAt: number;
}

async function snippetReadOf(response: APIResponse, startedAt: number): Promise<SnippetRead> {
  const text = await response.text();
  const body = jsonOrNull(text) as {
    snippet?: { commit?: string; lines?: string[] | null } | null;
  } | null;
  const headers = response.headers();
  const validity = headers["x-dispatch-snippet-validity-ms"];
  return {
    cacheControl: headers["cache-control"] ?? null,
    commit: body?.snippet?.commit ?? null,
    lines: body?.snippet?.lines ?? null,
    repositoryId: headers["x-dispatch-snippet-repository-id"] ?? null,
    startedAt,
    status: response.status(),
    text,
    validityMs: validity === undefined || !/^\d+$/.test(validity) ? null : Number(validity),
  };
}

function jsonOrNull(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return null;
  }
}

/** The tables of the public schema whose rows, read as text, hold any of `values` as written: a
 *  scan of the whole database, named by no table. For a numeric id or another plain value; a
 *  token's scan is `tablesHoldingTokens`. */
export async function tablesHolding(values: readonly string[]): Promise<string[]> {
  if (values.length === 0) throw new Error("tablesHolding needs the values it scans for");
  for (const value of values) {
    if (!/^[A-Za-z0-9_]+$/.test(value))
      throw new Error(`tablesHolding scans for plain values alone, not ${value}`);
  }
  return tablesMatching(values);
}

/** Every form in which a token would appear in a stored row or a log line if a store kept it in
 *  the clear or merely encoded it: the token itself; its bytes in hex, as a `bytea` column holding
 *  the raw token renders in a row's text (`\x6768…`) and as a text column holding hex spells it,
 *  in either case; and its base64 and base64url, at each of the three alignments a token can take
 *  inside a longer encoded value (the stable middle of each, so the token's position in a larger
 *  encoded blob does not hide it), each also as the hex a `bytea` column holding that text
 *  renders. A sealed value holds none of these: AES-GCM output under a key the database does not
 *  hold shares no such run with the token. */
export function tokenForms(token: string): string[] {
  if (!/^[A-Za-z0-9_]{20,}$/.test(token))
    throw new Error("tokenForms takes a throwaway token value");
  const bytes = Buffer.from(token, "utf8");
  const forms = new Set<string>([
    token,
    bytes.toString("hex"),
    bytes.toString("hex").toUpperCase(),
  ]);
  for (const offset of [0, 1, 2]) {
    const encoded = Buffer.concat([Buffer.alloc(offset), bytes]).toString("base64");
    const middle = encoded.slice(Math.ceil((offset * 8) / 6), encoded.length - 4);
    const url = middle.replaceAll("+", "-").replaceAll("/", "_");
    for (const form of [middle, url]) {
      forms.add(form);
      forms.add(Buffer.from(form, "utf8").toString("hex"));
    }
  }
  return [...forms];
}

/** The tables of the public schema whose rows hold any of `tokens` in any of its `tokenForms`:
 *  what a row reads to prove its tokens are sealed rather than stored in the clear, in `bytea` or
 *  merely encoded. */
export async function tablesHoldingTokens(tokens: readonly string[]): Promise<string[]> {
  if (tokens.length === 0) throw new Error("tablesHoldingTokens needs the tokens it scans for");
  return tablesMatching(tokens.flatMap(tokenForms));
}

async function tablesMatching(forms: readonly string[]): Promise<string[]> {
  const pattern = forms.map((form) => form.replace(/[.*+?^${}()|[\]\\/=-]/g, "\\$&")).join("|");
  const found = await sql(
    "select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE' " +
      "and (xpath('/row/c/text()', query_to_xml(format('select count(*) as c from %I.%I x where x::text ~ %L', " +
      `table_schema, table_name, '${pattern}'), false, true, '')))[1]::text::int > 0 order by table_name`
  );
  return found === "" ? [] : found.split("\n");
}

/** The log files the stack's Dispatch processes copied their output into (e2e/run-server.sh,
 *  DISPATCH_E2E_SERVER_LOG_DIR), the IAP pair's included, that hold any of `tokens` in any of its
 *  `tokenForms`. The directory must exist and hold a log: a scan of no log proves nothing. */
export function logsHoldingTokens(tokens: readonly string[]): string[] {
  const dir = stackValue(process.env, "DISPATCH_E2E_SERVER_LOG_DIR") ?? "";
  if (dir === "" || !existsSync(dir)) {
    throw new Error("the stack has no DISPATCH_E2E_SERVER_LOG_DIR (e2e/harness-pool.ts) to scan");
  }
  const files: string[] = [];
  const walk = (at: string) => {
    for (const entry of readdirSync(at)) {
      const path = join(at, entry);
      if (statSync(path).isDirectory()) walk(path);
      else files.push(path);
    }
  };
  walk(dir);
  expect(files.length, `the server logs under ${dir}`).toBeGreaterThan(0);
  const forms = tokens.flatMap(tokenForms);
  return files.filter((file) => {
    const text = readFileSync(file, "utf8");
    return forms.some((form) => text.includes(form));
  });
}

/** One piece of durable GitHub state a lifetime row moves through time, named by the actor and the
 *  repository it belongs to, so that no other state moves with it and one expired state cannot
 *  mask another:
 *
 *  - `visibility`: the repository's visibility decision (PUBLIC, PRIVATE, INTERNAL, or the null
 *    answer a read that named none left), made `ageMs` ago;
 *  - `proof`: the private-reader proof of the GitHub user `githubUserId` over the repository,
 *    made `ageMs` ago;
 *  - `denial`: the definitive denial of that user (or, with no user, the repository's null or
 *    denied answer), made `ageMs` ago;
 *  - `token`: the access token of the connection of GitHub user `githubUserId`, expiring
 *    `expiresInMs` from now (negative: already expired), its refresh token left as it is;
 *  - `pending_link`: the pending link flow `person` started, named by their Dispatch login (the
 *    verified person's email, `verifiedPeople.alice.email`), started `ageMs` ago;
 *  - `read_claim`: every live durable read claim of the repository's cold reads, its lease ended
 *    now, as a claimant that stopped renewing it would leave it.
 */
export type GithubAging =
  | { readonly kind: "visibility"; readonly repository: string; readonly ageMs: number }
  | {
      readonly kind: "proof";
      readonly repository: string;
      readonly githubUserId: number;
      readonly ageMs: number;
    }
  | {
      readonly kind: "denial";
      readonly repository: string;
      readonly githubUserId?: number;
      readonly ageMs: number;
    }
  | { readonly kind: "token"; readonly githubUserId: number; readonly expiresInMs: number }
  | { readonly kind: "pending_link"; readonly person: string; readonly ageMs: number }
  | { readonly kind: "read_claim"; readonly repository: string };

/** Moves the one piece of durable state `aging` names to the authoritative time it names, as that
 *  much time passing would, rather than sleeping it out: the test hook
 *  `POST /api/v1/github/_test/age` (DISPATCH_TEST_HOOKS=1, which e2e/run-server.sh sets), which
 *  writes that state's time in Postgres to the database's now() less `age_ms` (for a token, plus
 *  `expires_in_ms`; for a read claim, the lease's end at now()). It writes the durable record
 *  alone, so every process and both cache
 *  layers must read their bound from it, and it is absolute, so the round-robin proxy's copy of a
 *  `/_test/` request to both processes writes the one value twice. It answers 204 when it moved
 *  state, and 404 NOTHING_TO_AGE when no such state exists, so a row whose aging named nothing
 *  fails here rather than proving a bound with nothing moved. */
export async function ageGithubState(
  aging: GithubAging,
  origin: string = dispatchOrigin()
): Promise<void> {
  const body: Record<string, string | number> = { kind: aging.kind };
  if ("repository" in aging) body.repository = aging.repository;
  if ("githubUserId" in aging && aging.githubUserId !== undefined)
    body.github_user_id = String(aging.githubUserId);
  if ("person" in aging) body.person = aging.person;
  if ("ageMs" in aging) body.age_ms = aging.ageMs;
  if ("expiresInMs" in aging) body.expires_in_ms = aging.expiresInMs;
  const response = await fetch(`${origin}/api/v1/github/_test/age`, {
    body: JSON.stringify(body),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(
    response.status,
    `the ${aging.kind} aging ${JSON.stringify(body)}: ${await response.text()}`
  ).toBe(204);
}

/** A piece of durable GitHub state a row reads back without moving it (`githubAuthority`): a
 *  repository's visibility decision, a GitHub user's proof over it, or the repository's
 *  invalidation generation. */
export type GithubAuthorityState =
  | { readonly kind: "visibility"; readonly repository: string }
  | { readonly kind: "proof"; readonly repository: string; readonly githubUserId: number }
  | { readonly kind: "generation"; readonly repository: string };

/** Reads the authoritative value of `state` from Postgres through the test hook
 *  `GET /api/v1/github/_test/authority?kind=&repository=&github_user_id=` (DISPATCH_TEST_HOOKS=1):
 *  `{"validated_at_ms": <epoch ms>}` for a visibility decision or a proof, the validation time the
 *  bounds are measured from, and `{"generation": "<decimal>"}` for a repository's invalidation
 *  generation, `"0"` for a repository no event has invalidated yet. It reads and writes nothing
 *  else, so a row can compare it across reads without an aging call overwriting a renewal. 404
 *  when no such visibility decision or proof exists. */
export async function githubAuthority(
  state: GithubAuthorityState,
  origin: string = dispatchOrigin()
): Promise<string> {
  const params = new URLSearchParams({ kind: state.kind, repository: state.repository });
  if (state.kind === "proof") params.set("github_user_id", String(state.githubUserId));
  const response = await fetch(`${origin}/api/v1/github/_test/authority?${params}`, {
    headers: { Authorization: `Bearer ${e2eAgentToken}` },
  });
  const text = await response.text();
  expect(response.status, `the ${state.kind} of ${state.repository}: ${text}`).toBe(200);
  const body = JSON.parse(text) as { validated_at_ms?: number; generation?: string };
  const value = state.kind === "generation" ? body.generation : body.validated_at_ms;
  expect(value, `the ${state.kind} of ${state.repository}`).toBeDefined();
  return String(value);
}

export const minutes = (count: number) => count * 60_000;
export const hours = (count: number) => count * 3_600_000;

/** Every URL `page` requests from now on, redirects and the pages it lands on included: what a
 *  row reads for a token value a redirect or an address carried. */
export function requestedUrls(page: Page): string[] {
  const urls: string[] = [];
  page.on("request", (request) => urls.push(request.url()));
  page.on("framenavigated", (frame) => urls.push(frame.url()));
  return urls;
}
