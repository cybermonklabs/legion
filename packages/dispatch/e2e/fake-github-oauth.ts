/** The fake GitHub's user side (e2e/fake-github.ts serves it): the web application flow a person
 *  links a GitHub account through, its tokens, the GitHub users those tokens act for, each user's
 *  read authority over each repository, each user's rate-limit buckets and the holds a row puts on
 *  a request to pin an ordering.
 *
 *  Every answer the provider gives is built from a provider fixture under
 *  `e2e/testdata/github-provider/` (its README says what each file is and where it came from), with
 *  the throwaway values of this run written over the fixture's markers. None of those fixtures is a
 *  live OAuth success: the success shapes are GitHub's documented parameter tables, and the
 *  refusals are live answers to deliberately invalid input or GitHub's published examples.
 *
 *  The OAuth App the fake knows has ONE registered callback (`PUT /__fixture/oauth`'s
 *  `redirect_uri`), as GitHub allows an App one. An authorization naming any other address is
 *  refused 400 with GitHub's `redirect_uri_mismatch` and sends the browser nowhere, whichever
 *  Dispatch hostname started it. An authorization without an S256 PKCE challenge is refused too, so
 *  a flow that drops PKCE fails here rather than linking.
 *
 *  The client secret is the run's throwaway `DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET`, which the
 *  harness hands this process and both Dispatch servers (e2e/harness-listeners.ts). It is never a
 *  deployment's secret, and nothing here prints it. */
import { createHash, randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";

/** One `{status, headers, body}` provider fixture, as `packages/daemon/internal/githubtest` keeps
 *  its captures. */
export interface ProviderFixture {
  readonly status: number;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: unknown;
}

const providerDir = new URL("./testdata/github-provider/", import.meta.url);

/** The provider fixture at `path` under `e2e/testdata/github-provider/`. */
export function providerFixture(path: string): ProviderFixture {
  return JSON.parse(readFileSync(new URL(path, providerDir), "utf8")) as ProviderFixture;
}

/** `fixture` as a response: its status and headers, and its body or `body` in its place. */
export function fixtureResponse(
  fixture: ProviderFixture,
  body: unknown = fixture.body,
  headers: Readonly<Record<string, string>> = {}
): Response {
  return new Response(JSON.stringify(body), {
    headers: { ...fixture.headers, ...headers },
    status: fixture.status,
  });
}

/** The provider shapes this side answers with, read once at start. */
const shapes = {
  badCode: providerFixture("oauth/oauth-error-bad-verification-code.provider-example.json"),
  badCredentials: providerFixture("oauth/github-user-bad-credentials.live-invalid-input.json"),
  expiring: providerFixture("oauth/oauth-expiring.provider-documented.json"),
  nonExpiring: providerFixture("oauth/oauth-nonexpiring.provider-documented.json"),
  redirectMismatch: providerFixture(
    "oauth/oauth-error-redirect-uri-mismatch.provider-example.json"
  ),
  refreshInvalid: providerFixture(
    "oauth/refresh-invalid-bad-refresh-token.provider-documented.json"
  ),
  rotated: providerFixture("oauth/refresh-rotated.provider-documented.json"),
  unknownClient: providerFixture("oauth/token-unknown-client.live-invalid-input.json"),
  user: providerFixture("oauth/github-user-private.provider-example.json"),
  wrongSecret: providerFixture("oauth/token-code-wrong-secret.live-invalid-input.json"),
};

/** A GitHub user the fake knows: the numeric id and login GitHub's `GET /user` answers. */
export interface FakeGithubUser {
  readonly id: number;
  readonly login: string;
  /** Each repository (`owner/name`) this user's token may read; any other answers GitHub's
   *  NOT_FOUND, as a private repository the token cannot see does. */
  readonly repos?: Readonly<Record<string, "read" | "none">>;
  /** `expires_in` of each access token issued for this user, in seconds; 0 issues GitHub's
   *  non-expiring shape with no refresh token. GitHub's documented 28800 when unset. */
  readonly token_lifetime_s?: number;
  /** What a refresh of this user's pair does: `rotate` (default) answers a new pair and spends the
   *  old refresh token; `invalid` answers `bad_refresh_token`; `lost` rotates the pair and then
   *  cuts the answer off mid-body, so the caller cannot know the new pair. */
  readonly refresh?: "rotate" | "invalid" | "lost";
  /** What `GET /user` answers this user's token: the user (default), or GitHub's 401. */
  readonly user_endpoint?: "ok" | "bad_credentials";
  /** What is left of this user's GraphQL and REST buckets, which belong to the numeric user, not
   *  to a token; 5000 each when unset, GitHub's user budget. */
  readonly graphql_remaining?: number;
  readonly core_remaining?: number;
}

/** `PUT /__fixture/oauth`: the OAuth App and the users, by login. */
export interface OAuthSeed {
  readonly client_id: string;
  readonly redirect_uri: string;
  readonly users: Readonly<Record<string, FakeGithubUser>>;
}

/** A rate-limit bucket: what is left and what was spent since the seed. */
interface Bucket {
  limit: number;
  remaining: number;
  used: number;
  /** How many requests this bucket refused for being empty. */
  refused: number;
}

interface UserState {
  readonly user: FakeGithubUser;
  readonly graphql: Bucket;
  readonly core: Bucket;
}

interface Code {
  readonly login: string;
  readonly redirectUri: string;
  readonly challenge: string;
  readonly issuedAt: number;
  used: boolean;
}

/** An access token the fake issued: whose it is, its sequence in this seed (1, 2, …), and when it
 *  expires (null for a non-expiring one). A row may expire it at the provider
 *  (`POST /__fixture/oauth/expire`), as time passing would. */
export interface AccessToken {
  readonly login: string;
  readonly sequence: number;
  expiresAt: number | null;
  revoked: boolean;
}

interface RefreshToken {
  readonly login: string;
  used: boolean;
  revoked: boolean;
}

/** A promise with the two functions that settle it, the shape `Promise.withResolvers` answers.
 *  The e2e program compiles against ES2022's lib, which has no name for that shape; Bun's types
 *  give it `Promise.withResolvers` itself. */
interface Resolvers<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T | PromiseLike<T>) => void;
  readonly reject: (reason?: unknown) => void;
}

/** A hold a row puts on requests of one kind: every matching request waits until the row releases
 *  it, and is answered as it would have been answered when it arrived. A hold with a `limit`
 *  holds only that many of the requests that reach it; every later one goes on at once.
 *  `repository` holds every read of a repository's authority or files, whichever transport
 *  carries it (a GraphQL repository query or REST `GET /repos/{owner}/{repo}`), so a row's hold
 *  never rejects a correct implementation for choosing the other one. */
export interface Hold {
  readonly id: string;
  readonly kind: "token_code" | "token_refresh" | "repository";
  readonly login?: string;
  readonly repo?: string;
  readonly limit?: number;
  arrived: number;
  readonly released: Resolvers<void>;
}

/** The credential a request carried, named by non-secret metadata alone, never by its value: the
 *  App's installation token, an access token this seed issued (its numeric user, its sequence and
 *  whether it was live, expired or revoked when it arrived), a bearer the fake never issued, or
 *  none. */
export interface Credential {
  readonly token: "installation" | "unknown" | "none" | `user:${number}`;
  readonly login?: string;
  readonly user_id?: number;
  readonly token_sequence?: number;
  readonly token_state?: "live" | "expired" | "revoked";
}

/** How the fake answered an arrival: with the repository, with GitHub's NOT_FOUND for one the
 *  credential cannot see, with a rate-limit refusal, or with a refusal of the credential. */
export type ArrivalOutcome =
  | "answered"
  | "not_visible"
  | "rate_limited"
  | "bad_credentials"
  | "requires_authentication";

/** One read of a repository's authority or files as it arrived, recorded before the fake checks
 *  its credential or charges a bucket, so an attempt with an expired, revoked or unknown token, or
 *  one a quota refused, is recorded as surely as one that was answered. */
export interface RepositoryArrival extends Credential {
  readonly repo: string;
  /** A file read (`object(expression:)`, which may carry the repository's visibility with it), a
   *  visibility read with the App's installation token, or a reader's proof with a user token. */
  readonly kind: "file" | "visibility" | "proof";
  readonly transport: "graphql" | "rest";
  readonly blob?: string;
  outcome: ArrivalOutcome;
}

/** One `GET /user` as it arrived, recorded before its credential is checked. */
export interface IdentityArrival extends Credential {
  outcome: "answered" | "rate_limited" | "bad_credentials";
}

const clientSecret = process.env.DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET ?? "";

let app: { readonly client_id: string; readonly redirect_uri: string } | undefined;
let users = new Map<string, UserState>();
let codes = new Map<string, Code>();
let accessTokens = new Map<string, AccessToken>();
let refreshTokens = new Map<string, RefreshToken>();
let tokenSequence = 0;
let holds: Hold[] = [];
let installationBuckets = new Map<number, Bucket>();

/** What the OAuth side counted since the last seed, which `GET /__fixture/oauth` answers. */
let counts = freshCounts();
/** Every `redirect_uri` an authorization named, refused ones included, in arrival order. */
let redirectUris: string[] = [];
/** Each code exchange: whose, whether its PKCE verifier matched the challenge, and what it got. */
let exchanges: { login: string; pkce: boolean; outcome: string }[] = [];
/** Each refresh: whose and what it got. */
let refreshes: { login: string; outcome: string }[] = [];
/** Every repository read that carried an access token this seed issued, live or not, in arrival
 *  order: the same records `GET /__fixture/requests` answers among its previews. */
let userReads: RepositoryArrival[] = [];
/** Every `GET /user`, in arrival order. */
let identityReads: IdentityArrival[] = [];

function freshCounts() {
  return {
    authorize: 0,
    authorize_refused: 0,
    decisions: 0,
    revoke_grant: 0,
    revoke_token: 0,
    token_code: 0,
    token_code_refused: 0,
    token_refresh: 0,
    token_refresh_refused: 0,
    user: 0,
  };
}

function bucket(limit: number, remaining: number): Bucket {
  return { limit, refused: 0, remaining, used: 0 };
}

/** Replaces the App and its users, forgetting every code, token and hold of the seed before: a
 *  held request is released first, so it answers rather than hangs. */
export function seedOAuth(seed: OAuthSeed | null | undefined): void {
  releaseAll();
  app = seed == null ? undefined : { client_id: seed.client_id, redirect_uri: seed.redirect_uri };
  users = new Map(
    Object.entries(seed?.users ?? {}).map(([login, user]) => [
      login,
      {
        core: bucket(5000, user.core_remaining ?? 5000),
        graphql: bucket(5000, user.graphql_remaining ?? 5000),
        user,
      },
    ])
  );
  codes = new Map();
  accessTokens = new Map();
  refreshTokens = new Map();
  tokenSequence = 0;
  installationBuckets = new Map();
  counts = freshCounts();
  redirectUris = [];
  exchanges = [];
  refreshes = [];
  userReads = [];
  identityReads = [];
}

/** `GET /__fixture/oauth`: the counts, the redirect URIs, the exchanges and refreshes, every token
 *  value issued (throwaway values a row scans pages, rows and logs for, which no request record
 *  carries), each numeric user's buckets, each repository read made with an issued access token
 *  and each `GET /user`, as they arrived. */
export function oauthState(): unknown {
  return {
    access_tokens: [...accessTokens].map(([value, token]) => ({
      expires_at: token.expiresAt,
      login: token.login,
      revoked: token.revoked,
      sequence: token.sequence,
      value,
    })),
    // Keyed by the numeric GitHub user id, the one identity a bucket belongs to.
    buckets: Object.fromEntries(
      [...users.values()].map((state) => [
        String(state.user.id),
        { core: { ...state.core }, graphql: { ...state.graphql }, user_id: state.user.id },
      ])
    ),
    counts,
    exchanges,
    identity_reads: identityReads,
    installation_buckets: Object.fromEntries(
      [...installationBuckets].map(([id, value]) => [String(id), { ...value }])
    ),
    redirect_uris: redirectUris,
    refresh_tokens: [...refreshTokens].map(([value, token]) => ({ ...token, value })),
    refreshes,
    user_reads: userReads,
  };
}

/** `PATCH /__fixture/rate`: what is left of a user's buckets or an installation's GraphQL bucket. */
export function setRate(change: {
  readonly login?: string;
  readonly installation_id?: number;
  readonly graphql_remaining?: number;
  readonly core_remaining?: number;
}): string | undefined {
  if (change.login !== undefined) {
    const state = users.get(change.login);
    if (state === undefined) return `no fake GitHub user ${change.login}`;
    if (change.graphql_remaining !== undefined) state.graphql.remaining = change.graphql_remaining;
    if (change.core_remaining !== undefined) state.core.remaining = change.core_remaining;
    return undefined;
  }
  if (change.installation_id !== undefined) {
    const value = installationBucket(change.installation_id);
    if (change.graphql_remaining !== undefined) value.remaining = change.graphql_remaining;
    return undefined;
  }
  return "name a login or an installation_id";
}

function installationBucket(id: number): Bucket {
  const existing = installationBuckets.get(id);
  if (existing !== undefined) return existing;
  const created = bucket(10_000, 10_000);
  installationBuckets.set(id, created);
  return created;
}

/** `PATCH /__fixture/github/users/{login}`: changes one user's settings in place (a refresh
 *  outcome, the `/user` answer, the repositories it may read), keeping their tokens and buckets. A
 *  supplied `repos` REPLACES the user's whole map: a repository it leaves out is one the user can
 *  no longer read, and `{}` takes every repository away. Without `repos`, the map stays. */
export function changeUser(login: string, change: Partial<FakeGithubUser>): string | undefined {
  const state = users.get(login);
  if (state === undefined) return `no fake GitHub user ${login}`;
  users.set(login, {
    ...state,
    user: { ...state.user, ...change, repos: change.repos ?? state.user.repos },
  });
  return undefined;
}

/** `POST /__fixture/oauth/expire`: expires every live access token of `login` at the provider now,
 *  as its lifetime running out would, keeping its refresh tokens: GitHub refuses each one from here
 *  on. Answers how many it expired. */
export function expireAccessTokens(login: string): number {
  let expired = 0;
  for (const token of accessTokens.values()) {
    if (token.login !== login || token.revoked) continue;
    if (token.expiresAt !== null && token.expiresAt <= Date.now()) continue;
    token.expiresAt = Date.now() - 1;
    expired++;
  }
  return expired;
}

/** The credential `authorization` carries, by metadata alone (`Credential`). */
export function credentialOf(authorization: string | null): Credential {
  const header = authorization ?? "";
  if (/^(?:Bearer|token) ghs_fake_\d+$/.test(header)) return { token: "installation" };
  const issued = accessTokens.get(header.replace(/^(Bearer|token) /, ""));
  if (issued === undefined) return { token: header === "" ? "none" : "unknown" };
  const state = users.get(issued.login);
  const token_state = issued.revoked
    ? "revoked"
    : issued.expiresAt !== null && issued.expiresAt <= Date.now()
      ? "expired"
      : "live";
  const id = state?.user.id ?? 0;
  return {
    login: issued.login,
    token: `user:${id}`,
    token_sequence: issued.sequence,
    token_state,
    user_id: id,
  };
}

/** `POST /__fixture/holds`: starts a hold. */
export function addHold(request: {
  readonly kind: Hold["kind"];
  readonly login?: string;
  readonly repo?: string;
  readonly limit?: number;
}): Hold {
  const hold: Hold = {
    arrived: 0,
    id: randomBytes(6).toString("hex"),
    kind: request.kind,
    limit: request.limit,
    login: request.login,
    released: Promise.withResolvers<void>(),
    repo: request.repo,
  };
  holds.push(hold);
  return hold;
}

/** `GET /__fixture/holds`: each hold and how many requests it holds or held. */
export function listHolds(): unknown {
  return holds.map(({ arrived, id, kind, login, repo }) => ({ arrived, id, kind, login, repo }));
}

/** `POST /__fixture/holds/{id}/release`: lets every request the hold holds go on, and ends it. */
export function releaseHold(id: string): boolean {
  const hold = holds.find((each) => each.id === id);
  if (hold === undefined) return false;
  holds = holds.filter((each) => each !== hold);
  hold.released.resolve();
  return true;
}

function releaseAll(): void {
  for (const hold of holds) hold.released.resolve();
  holds = [];
}

/** Waits while a hold of `kind` matches; answers once none does. */
export async function waitForHolds(
  kind: Hold["kind"],
  match: { readonly login?: string; readonly repo?: string }
): Promise<void> {
  for (const hold of holds.filter((each) => each.kind === kind)) {
    if (hold.login !== undefined && hold.login !== match.login) continue;
    if (hold.repo !== undefined && hold.repo !== match.repo) continue;
    if (hold.limit !== undefined && hold.arrived >= hold.limit) continue;
    hold.arrived++;
    await hold.released.promise;
  }
}

/** The user a bearer names: an access token this seed issued that is neither revoked nor expired.
 *  Undefined for any other bearer, an installation token included. */
export function userOfToken(
  authorization: string | null
): { readonly login: string; readonly state: UserState; readonly token: AccessToken } | undefined {
  const value = authorization?.replace(/^(Bearer|token) /, "") ?? "";
  const token = accessTokens.get(value);
  if (token === undefined || token.revoked) return undefined;
  if (token.expiresAt !== null && token.expiresAt <= Date.now()) return undefined;
  const state = users.get(token.login);
  return state === undefined ? undefined : { login: token.login, state, token };
}

/** Whether the bearer is an access token this fake issued, live or not: such a token reads no
 *  repository as the App. */
export function isUserToken(authorization: string | null): boolean {
  return /^(Bearer|token) gh[ur]_e2e/.test(authorization ?? "");
}

/** Spends one request of a user's GraphQL bucket, or answers GitHub's rate-limited answer for it.
 *  The bucket is the numeric user's, so a rotated token keeps its history. */
export function spendUserGraphql(state: UserState): Response | undefined {
  return spend(state.graphql, `user ID ${state.user.id}`, "graphql");
}

/** Spends one request of an installation's GraphQL bucket, or answers the rate-limited answer. */
export function spendInstallationGraphql(id: number): Response | undefined {
  return spend(installationBucket(id), `installation ID ${id}`, "graphql");
}

/** Spends one REST request of a user's core bucket, or answers GitHub's 403 for an empty one. */
export function spendUserCore(state: UserState): Response | undefined {
  return spend(state.core, `user ID ${state.user.id}`, "core");
}

/** The `X-Ratelimit-*` headers GitHub sends with a user token's answer: that numeric user's bucket
 *  for `resource`, after the request was charged to it. */
export function userRateHeaders(
  state: UserState,
  resource: "graphql" | "core"
): Record<string, string> {
  return rateHeaders(resource === "graphql" ? state.graphql : state.core, resource);
}

/** The `X-Ratelimit-*` headers of an installation token's GraphQL answer: its installation's bucket. */
export function installationRateHeaders(id: number): Record<string, string> {
  return rateHeaders(installationBucket(id), "graphql");
}

/** The `X-Ratelimit-*` headers of a bucket, as every measured answer in
 *  `testdata/github-provider/graphql/` carries them. */
function rateHeaders(value: Bucket, resource: string): Record<string, string> {
  return {
    "X-Ratelimit-Limit": String(value.limit),
    "X-Ratelimit-Remaining": String(Math.max(value.remaining, 0)),
    "X-Ratelimit-Reset": String(Math.floor(Date.now() / 1000) + 3600),
    "X-Ratelimit-Resource": resource,
    "X-Ratelimit-Used": String(value.used),
  };
}

/** GitHub's documented answers to an empty bucket (testdata/github-provider/graphql/README.md,
 *  "Rate-limited answers: not captured"): GraphQL 200 with a RATE_LIMITED error and
 *  `x-ratelimit-remaining: 0`, REST 403 with the same header. Hand-made from those documented
 *  statuses and headers; no live rate-limited answer was captured. */
function spend(value: Bucket, who: string, resource: "graphql" | "core"): Response | undefined {
  if (value.remaining <= 0) {
    value.refused++;
    const message = `API rate limit exceeded for ${who}.`;
    return resource === "graphql"
      ? Response.json(
          { errors: [{ message, type: "RATE_LIMITED" }] },
          { headers: rateHeaders(value, resource), status: 200 }
        )
      : Response.json(
          {
            documentation_url: "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",
            message,
          },
          { headers: rateHeaders(value, resource), status: 403 }
        );
  }
  value.remaining--;
  value.used++;
  return undefined;
}

/** Records one repository read as it arrived (`RepositoryArrival`): among the user reads when it
 *  carried an issued access token. Answers the record, whose outcome the caller sets once known. */
export function recordArrival(arrival: RepositoryArrival): RepositoryArrival {
  if (arrival.user_id !== undefined) userReads.push(arrival);
  return arrival;
}

/** Whether `login` may read `repo` with a user token. */
export function userMayRead(state: UserState, repo: string): boolean {
  return state.user.repos?.[repo] === "read";
}

function escapeHtml(text: string): string {
  return text.replace(/[&<>"']/g, (ch) => `&#${ch.charCodeAt(0)};`);
}

function page(status: number, title: string, body: string): Response {
  return new Response(
    `<!doctype html><html><head><title>${escapeHtml(title)}</title></head><body><h1>${escapeHtml(title)}</h1>${body}</body></html>`,
    { headers: { "Content-Type": "text/html; charset=utf-8" }, status }
  );
}

/** The GitHub user this browser is signed in to the fake as: its `fake_github_session` cookie,
 *  which a row sets on the fake's own host as GitHub keeps its own session. */
function sessionLogin(request: Request): string | undefined {
  const cookies = request.headers.get("Cookie") ?? "";
  return /(?:^|;\s*)fake_github_session=([^;]+)/.exec(cookies)?.[1];
}

/** The refusal of an authorization, or undefined for one the fake takes. Every authorization's
 *  redirect URI is recorded, a refused one included. */
function authorizationRefusal(params: URLSearchParams): Response | undefined {
  const redirectUri = params.get("redirect_uri") ?? "";
  redirectUris.push(redirectUri);
  if (app === undefined || params.get("client_id") !== app.client_id) {
    return page(404, "Not Found", "<p>This application is not registered.</p>");
  }
  if (redirectUri !== app.redirect_uri) {
    // GitHub's answer to an authorization whose redirect_uri is not the registered callback: an
    // error page and no redirect, so the browser carries no code anywhere.
    return page(
      400,
      "redirect_uri_mismatch",
      "<p>The redirect_uri MUST match the registered callback URL for this application.</p>"
    );
  }
  if (params.get("code_challenge_method") !== "S256" || !params.get("code_challenge")) {
    return page(400, "PKCE required", "<p>An S256 code_challenge is required.</p>");
  }
  if (!params.get("state")) {
    return page(400, "state required", "<p>The authorization carries no state.</p>");
  }
  return undefined;
}

/** `GET /login/oauth/authorize`: the consent page for the user this browser is signed in to the
 *  fake as, whose Authorize button posts the decision back; a refusal page for an authorization
 *  the App does not take. */
export function authorizePage(url: URL, request: Request): Response {
  counts.authorize++;
  const refused = authorizationRefusal(url.searchParams);
  if (refused !== undefined) {
    counts.authorize_refused++;
    return refused;
  }
  const login = sessionLogin(request);
  if (login === undefined || !users.has(login)) {
    counts.authorize_refused++;
    return page(403, "Sign in to GitHub", "<p>No GitHub user is signed in to this browser.</p>");
  }
  const fields = [...url.searchParams]
    .map(
      ([name, value]) =>
        `<input type="hidden" name="${escapeHtml(name)}" value="${escapeHtml(value)}">`
    )
    .join("");
  return page(
    200,
    `Authorize ${app?.client_id ?? ""}`,
    `<p data-github-login>${escapeHtml(login)}</p><form method="post" action="/login/oauth/authorize">${fields}` +
      '<button type="submit" name="decision" value="authorize">Authorize</button>' +
      '<button type="submit" name="decision" value="cancel">Cancel</button></form>'
  );
}

/** `POST /login/oauth/authorize`: the person's decision. Authorize issues a one-use code bound to
 *  the user, the redirect URI and the PKCE challenge, and sends the browser to the ONE registered
 *  callback with it and the state; Cancel sends `access_denied`. */
export async function authorizeDecision(request: Request): Promise<Response> {
  counts.decisions++;
  const params = new URLSearchParams(await request.text());
  const refused = authorizationRefusal(params);
  if (refused !== undefined) {
    counts.authorize_refused++;
    return refused;
  }
  const login = sessionLogin(request);
  if (login === undefined || !users.has(login)) {
    return page(403, "Sign in to GitHub", "<p>No GitHub user is signed in to this browser.</p>");
  }
  const target = new URL(params.get("redirect_uri") ?? "");
  target.searchParams.set("state", params.get("state") ?? "");
  if (params.get("decision") !== "authorize") {
    target.searchParams.set("error", "access_denied");
    return Response.redirect(target.href, 302);
  }
  const code = randomBytes(10).toString("hex");
  codes.set(code, {
    challenge: params.get("code_challenge") ?? "",
    issuedAt: Date.now(),
    login,
    redirectUri: params.get("redirect_uri") ?? "",
    used: false,
  });
  target.searchParams.set("code", code);
  return Response.redirect(target.href, 302);
}

/** A throwaway token value of GitHub's prefix and the published examples' length. */
function tokenValue(prefix: "ghu" | "ghr", length: number): string {
  return `${prefix}_e2e${randomBytes(length).toString("hex")}`.slice(0, length);
}

/** Issues an access token, and a refresh token when it expires, for `login`, and answers them in
 *  the shape of `shape`, GitHub's documented success table. */
function issue(login: string, state: UserState, shape: ProviderFixture): Response {
  const lifetime = state.user.token_lifetime_s ?? 28_800;
  const access = tokenValue("ghu", 40);
  accessTokens.set(access, {
    expiresAt: lifetime === 0 ? null : Date.now() + lifetime * 1000,
    login,
    revoked: false,
    sequence: ++tokenSequence,
  });
  if (lifetime === 0) {
    return fixtureResponse(shapes.nonExpiring, {
      ...(shapes.nonExpiring.body as object),
      access_token: access,
    });
  }
  const refresh = tokenValue("ghr", 80);
  refreshTokens.set(refresh, { login, revoked: false, used: false });
  return fixtureResponse(shape, {
    ...(shape.body as object),
    access_token: access,
    expires_in: lifetime,
    refresh_token: refresh,
  });
}

/** The S256 challenge of a PKCE verifier (RFC 7636 section 4.2). */
function s256(verifier: string): string {
  return createHash("sha256").update(verifier).digest("base64url");
}

async function formOf(request: Request): Promise<URLSearchParams> {
  const text = await request.text();
  if ((request.headers.get("Content-Type") ?? "").includes("application/json")) {
    const body = JSON.parse(text || "{}") as Record<string, unknown>;
    return new URLSearchParams(
      Object.entries(body).map(([name, value]) => [name, String(value)] as [string, string])
    );
  }
  return new URLSearchParams(text);
}

/** `POST /login/oauth/access_token`: the code exchange and the refresh, server to server. Client
 *  credentials are checked first, as GitHub checks them (oauth/README.md, "What they show"). */
export async function accessToken(request: Request): Promise<Response> {
  const form = await formOf(request);
  if (app === undefined || form.get("client_id") !== app.client_id) {
    return fixtureResponse(shapes.unknownClient);
  }
  if (clientSecret === "" || form.get("client_secret") !== clientSecret) {
    return fixtureResponse(shapes.wrongSecret);
  }
  return form.get("grant_type") === "refresh_token" ? refresh(form) : exchange(form);
}

async function exchange(form: URLSearchParams): Promise<Response> {
  counts.token_code++;
  const code = codes.get(form.get("code") ?? "");
  const refuse = (login: string, pkce: boolean, outcome: string, answer: Response) => {
    counts.token_code_refused++;
    exchanges.push({ login, outcome, pkce });
    return answer;
  };
  // A code GitHub did not issue, one spent already, or one older than GitHub's ten minutes.
  if (code === undefined || code.used || Date.now() - code.issuedAt > 600_000) {
    return refuse(
      code?.login ?? "",
      false,
      "bad_verification_code",
      fixtureResponse(shapes.badCode)
    );
  }
  const redirectUri = form.get("redirect_uri");
  if (redirectUri !== null && redirectUri !== code.redirectUri) {
    return refuse(
      code.login,
      false,
      "redirect_uri_mismatch",
      fixtureResponse(shapes.redirectMismatch)
    );
  }
  const verifier = form.get("code_verifier") ?? "";
  const pkce = verifier !== "" && s256(verifier) === code.challenge;
  if (!pkce) {
    // GitHub publishes no body for a verifier that does not match its challenge; this answers the
    // bad-code example, as for any code the exchange cannot take (a deliberately mutated use).
    return refuse(code.login, false, "pkce_mismatch", fixtureResponse(shapes.badCode));
  }
  code.used = true;
  await waitForHolds("token_code", { login: code.login });
  const state = users.get(code.login);
  if (state === undefined)
    return refuse(code.login, true, "unknown_user", fixtureResponse(shapes.badCode));
  exchanges.push({ login: code.login, outcome: "issued", pkce: true });
  return issue(code.login, state, shapes.expiring);
}

async function refresh(form: URLSearchParams): Promise<Response> {
  counts.token_refresh++;
  const presented = form.get("refresh_token") ?? "";
  const token = refreshTokens.get(presented);
  if (token === undefined || token.used || token.revoked) {
    counts.token_refresh_refused++;
    refreshes.push({ login: token?.login ?? "", outcome: "bad_refresh_token" });
    return fixtureResponse(shapes.refreshInvalid);
  }
  await waitForHolds("token_refresh", { login: token.login });
  const state = users.get(token.login);
  const policy = state?.user.refresh ?? "rotate";
  if (state === undefined || policy === "invalid") {
    counts.token_refresh_refused++;
    refreshes.push({ login: token.login, outcome: "bad_refresh_token" });
    return fixtureResponse(shapes.refreshInvalid);
  }
  token.used = true;
  const answer = issue(token.login, state, shapes.rotated);
  if (policy === "rotate") {
    refreshes.push({ login: token.login, outcome: "rotated" });
    return answer;
  }
  // The pair rotated at GitHub and the answer is lost on the way: the headers arrive, the body is
  // cut off, and the caller never reads the new pair while the old refresh token is spent.
  refreshes.push({ login: token.login, outcome: "lost" });
  return new Response(
    new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode('{"access_token":"'));
        controller.error(new Error("the fake GitHub cut the refresh answer off"));
      },
    }),
    { headers: { "Content-Type": "application/json; charset=utf-8" }, status: 200 }
  );
}

/** `GET /user`: the user a live user token acts for, in the shape of GitHub's published example
 *  with this user's numeric id and login; GitHub's 401 for any other bearer. */
export function userAnswer(request: Request): Response {
  counts.user++;
  const authorization = request.headers.get("Authorization");
  const arrival: IdentityArrival = { ...credentialOf(authorization), outcome: "answered" };
  identityReads.push(arrival);
  const user = userOfToken(authorization);
  if (user === undefined) {
    arrival.outcome = "bad_credentials";
    if (/^(Bearer|token) ghs_fake_/.test(authorization ?? "")) {
      // An installation token is no user: GitHub refuses it at /user.
      return Response.json({ message: "Resource not accessible by integration" }, { status: 403 });
    }
    return fixtureResponse(shapes.badCredentials);
  }
  if (user.state.user.user_endpoint === "bad_credentials") {
    arrival.outcome = "bad_credentials";
    return fixtureResponse(shapes.badCredentials);
  }
  const limited = spendUserCore(user.state);
  if (limited !== undefined) {
    arrival.outcome = "rate_limited";
    return limited;
  }
  const example = shapes.user.body as Record<string, unknown>;
  return fixtureResponse(
    shapes.user,
    {
      ...example,
      id: user.state.user.id,
      login: user.login,
      node_id: Buffer.from(`04:User${user.state.user.id}`).toString("base64"),
    },
    userRateHeaders(user.state, "core")
  );
}

/** `DELETE /applications/{client_id}/token` and `/grant`: revokes one access token, or every
 *  token of the user it names (the App's whole grant), authenticated with the client's id and
 *  secret as Basic credentials. */
export async function revoke(
  request: Request,
  clientId: string,
  what: "token" | "grant"
): Promise<Response> {
  const basic = Buffer.from(`${clientId}:${clientSecret}`).toString("base64");
  if (
    app === undefined ||
    clientId !== app.client_id ||
    request.headers.get("Authorization") !== `Basic ${basic}`
  ) {
    return Response.json({ message: "Not Found" }, { status: 404 });
  }
  const body = JSON.parse((await request.text()) || "{}") as { access_token?: string };
  const token = accessTokens.get(body.access_token ?? "");
  if (token === undefined) return Response.json({ message: "Not Found" }, { status: 404 });
  if (what === "token") {
    counts.revoke_token++;
    token.revoked = true;
  } else {
    counts.revoke_grant++;
    for (const each of accessTokens.values()) if (each.login === token.login) each.revoked = true;
    for (const each of refreshTokens.values()) if (each.login === token.login) each.revoked = true;
  }
  return new Response(null, { status: 204 });
}
