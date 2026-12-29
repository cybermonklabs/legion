import { createHash, randomBytes } from "node:crypto";
import { readFileSync } from "node:fs";

export interface ProviderFixture {
  readonly status: number;
  readonly headers: Readonly<Record<string, string>>;
  readonly body: unknown;
}

const providerDir = new URL("./testdata/github-provider/", import.meta.url);

export function providerFixture(path: string): ProviderFixture {
  return JSON.parse(readFileSync(new URL(path, providerDir), "utf8")) as ProviderFixture;
}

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

export interface FakeGithubUser {
  readonly id: number;
  readonly login: string;
  readonly repos?: Readonly<Record<string, "read" | "none">>;
  readonly token_lifetime_s?: number;
  readonly refresh?: "rotate" | "invalid" | "lost";
  readonly user_endpoint?: "ok" | "bad_credentials";
  readonly graphql_remaining?: number;
  readonly core_remaining?: number;
}

export interface OAuthSeed {
  readonly client_id: string;
  readonly redirect_uri: string;
  readonly users: Readonly<Record<string, FakeGithubUser>>;
}

interface Bucket {
  limit: number;
  remaining: number;
  used: number;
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

interface Resolvers<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T | PromiseLike<T>) => void;
  readonly reject: (reason?: unknown) => void;
}

export interface Hold {
  readonly id: string;
  readonly kind: "token_code" | "token_refresh" | "repository";
  readonly login?: string;
  readonly repo?: string;
  readonly limit?: number;
  arrived: number;
  readonly released: Resolvers<void>;
}

export interface Credential {
  readonly token: "installation" | "unknown" | "none" | `user:${number}`;
  readonly login?: string;
  readonly user_id?: number;
  readonly token_sequence?: number;
  readonly token_state?: "live" | "expired" | "revoked";
}

export type ArrivalOutcome =
  | "answered"
  | "not_visible"
  | "rate_limited"
  | "bad_credentials"
  | "requires_authentication";

export interface RepositoryArrival extends Credential {
  readonly repo: string;
  readonly kind: "file" | "visibility" | "proof";
  readonly transport: "graphql" | "rest";
  readonly blob?: string;
  outcome: ArrivalOutcome;
}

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

let counts = freshCounts();
let redirectUris: string[] = [];
let exchanges: { login: string; pkce: boolean; outcome: string }[] = [];
let refreshes: { login: string; outcome: string }[] = [];
let userReads: RepositoryArrival[] = [];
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

export function oauthState(): unknown {
  return {
    access_tokens: [...accessTokens].map(([value, token]) => ({
      expires_at: token.expiresAt,
      login: token.login,
      revoked: token.revoked,
      sequence: token.sequence,
      value,
    })),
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

export function changeUser(login: string, change: Partial<FakeGithubUser>): string | undefined {
  const state = users.get(login);
  if (state === undefined) return `no fake GitHub user ${login}`;
  users.set(login, {
    ...state,
    user: { ...state.user, ...change, repos: change.repos ?? state.user.repos },
  });
  return undefined;
}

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

export function listHolds(): unknown {
  return holds.map(({ arrived, id, kind, login, repo }) => ({ arrived, id, kind, login, repo }));
}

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

export function isUserToken(authorization: string | null): boolean {
  return /^(Bearer|token) gh[ur]_e2e/.test(authorization ?? "");
}

export function spendUserGraphql(state: UserState): Response | undefined {
  return spend(state.graphql, `user ID ${state.user.id}`, "graphql");
}

export function spendInstallationGraphql(id: number): Response | undefined {
  return spend(installationBucket(id), `installation ID ${id}`, "graphql");
}

export function spendUserCore(state: UserState): Response | undefined {
  return spend(state.core, `user ID ${state.user.id}`, "core");
}

export function userRateHeaders(
  state: UserState,
  resource: "graphql" | "core"
): Record<string, string> {
  return rateHeaders(resource === "graphql" ? state.graphql : state.core, resource);
}

export function installationRateHeaders(id: number): Record<string, string> {
  return rateHeaders(installationBucket(id), "graphql");
}

function rateHeaders(value: Bucket, resource: string): Record<string, string> {
  return {
    "X-Ratelimit-Limit": String(value.limit),
    "X-Ratelimit-Remaining": String(Math.max(value.remaining, 0)),
    "X-Ratelimit-Reset": String(Math.floor(Date.now() / 1000) + 3600),
    "X-Ratelimit-Resource": resource,
    "X-Ratelimit-Used": String(value.used),
  };
}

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

export function recordArrival(arrival: RepositoryArrival): RepositoryArrival {
  if (arrival.user_id !== undefined) userReads.push(arrival);
  return arrival;
}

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

function sessionLogin(request: Request): string | undefined {
  const cookies = request.headers.get("Cookie") ?? "";
  return /(?:^|;\s*)fake_github_session=([^;]+)/.exec(cookies)?.[1];
}

function authorizationRefusal(params: URLSearchParams): Response | undefined {
  const redirectUri = params.get("redirect_uri") ?? "";
  redirectUris.push(redirectUri);
  if (app === undefined || params.get("client_id") !== app.client_id) {
    return page(404, "Not Found", "<p>This application is not registered.</p>");
  }
  if (redirectUri !== app.redirect_uri) {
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

function tokenValue(prefix: "ghu" | "ghr", length: number): string {
  return `${prefix}_e2e${randomBytes(length).toString("hex")}`.slice(0, length);
}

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

export function userAnswer(request: Request): Response {
  counts.user++;
  const authorization = request.headers.get("Authorization");
  const arrival: IdentityArrival = { ...credentialOf(authorization), outcome: "answered" };
  identityReads.push(arrival);
  const user = userOfToken(authorization);
  if (user === undefined) {
    arrival.outcome = "bad_credentials";
    if (/^(Bearer|token) ghs_fake_/.test(authorization ?? "")) {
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
