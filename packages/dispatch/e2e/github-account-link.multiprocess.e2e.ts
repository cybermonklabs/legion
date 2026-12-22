/** @stack real a person links their own GitHub account in Settings through the fake GitHub's web
 *  flow, across two Dispatch processes behind the round-robin proxy, as the verified OIDC identity
 *  the dev OIDC issuer signs in and as the signed-IAP pair's verified identity; the link, its
 *  sealed tokens, its refresh across processes and its unlink are read back through both API
 *  versions, the database, the server logs and the page.
 *
 *  The link's HTTP contract these rows hold: Connect is a same-origin `POST /auth/github/start` at
 *  the origin where the person is; the ONE registered callback at `DISPATCH_SERVER_URL` exchanges
 *  nothing and redirects, with `Referrer-Policy: no-referrer` and `Cache-Control: no-store`, to a
 *  relay at the initiating origin its signed state names, the code in the fragment; the relay
 *  removes the fragment and posts `POST /auth/github/complete` to its own origin, which proves the
 *  flow cookie, the PKCE verifier, the same verified person and session generation before the
 *  code is exchanged (e2e/github-account.ts, `settleCallback`). */
import { randomBytes } from "node:crypto";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts/dispatch-api-constants";
import type { BrowserContext, Cookie, Page } from "@playwright/test";

import { createProject, mintAgentToken, putProjectDefaultRepository } from "./api";
import {
  changeFakeGithubUser,
  expireFakeGithubAccessTokens,
  type FakeGithubUser,
  fakeGithubOAuth,
  holdFakeGithub,
  issuedGithubTokens,
  seedFakeGithub,
  signInToFakeGithub,
} from "./fake-github-helpers";
import {
  ageGithubState,
  authorizeAndComplete,
  callbackRelay,
  consentPage,
  expectLinked,
  expectRefusedCallback,
  expectRelayedCompletion,
  expectUnlinked,
  githubAccount,
  githubAccountSection,
  githubAction,
  githubUsers,
  linkThroughSettings,
  logsHoldingTokens,
  minutes,
  readGithubAccount,
  readSnippet,
  registeredCallback,
  requestedUrls,
  type SnippetRead,
  seedGithubLinking,
  settleCallback,
  settleRelay,
  startLink,
  tablesHolding,
  tablesHoldingTokens,
} from "./github-account";
import {
  drawLinks,
  redrawComment,
  snippetAnswersHandled,
  snippetRequests,
  watchSnippetAnswers,
} from "./github-snippet-sources";
import { pinnedTo } from "./harness-processes";
import { type IapPair, startIapPair } from "./iap-pair";
import { sql } from "./psql";
import type { CapturedAnswer, CapturedAnswers } from "./round-robin-proxy";
import { expect, test } from "./test";
import {
  dispatchOrigin,
  secondDispatchOrigin,
  signInVerified,
  type VerifiedPerson,
  verifiedPeople,
  verifiedSignIn,
} from "./verified-identity";

/** The file every private fixture repository holds: thirty numbered Go lines. */
const PATH = "src/vault.go";

function goFile(count: number): string {
  return Array.from({ length: count }, (_, at) => `var line${at + 1} = "line ${at + 1}"`).join(
    "\n"
  );
}

/** A PRIVATE repository of its own for one row, holding PATH at `commit`; the users each with
 *  read authority over it at GitHub when `readers` names them. The App can read it too. */
async function seedPrivateSource(
  users: readonly FakeGithubUser[],
  readers: readonly FakeGithubUser[],
  origin: string = dispatchOrigin()
): Promise<{ readonly repo: string; readonly commit: string }> {
  const repo = `acme/vault-${randomBytes(4).toString("hex")}`;
  const commit = randomBytes(20).toString("hex");
  await seedFakeGithub({
    [repo]: {
      commits: [commit],
      contents: "read",
      installation_id: 4811,
      source_files: { [PATH]: goFile(30) },
      visibility: "PRIVATE",
    },
  });
  await seedGithubLinking(
    users.map((user) => ({
      ...user,
      repos: readers.some((reader) => reader.id === user.id) ? { [repo]: "read" as const } : {},
    })),
    origin
  );
  return { commit, repo };
}

/** The snippet route's answers to `context` for the lines 10 to 12 of PATH at `commit` of `repo`,
 *  through API version `version`, from each process at `origin`: both processes, so a proof one
 *  process holds cannot stand in for the other's check. */
async function privateReads(
  context: BrowserContext,
  repo: string,
  commit: string,
  options: { readonly origin?: string; readonly version?: 1 | 2 } = {}
): Promise<SnippetRead[]> {
  const origin = options.origin ?? dispatchOrigin();
  return Promise.all(
    (["a", "b"] as const).map(async (target) => {
      const read = await readSnippet(
        context,
        repo,
        { blob: `${commit}/${PATH}`, from: 10, to: 12 },
        { origin, process: target, version: options.version }
      );
      expect(
        read.status,
        `the snippet route on Dispatch ${target.toUpperCase()} at ${origin}`
      ).toBe(200);
      return read;
    })
  );
}

/** The lines each process at `origin` answers `context` (`privateReads`). */
async function privateLines(
  context: BrowserContext,
  repo: string,
  commit: string,
  origin: string = dispatchOrigin()
) {
  return (await privateReads(context, repo, commit, { origin })).map((read) => read.lines);
}

const wanted = ['var line10 = "line 10"', 'var line11 = "line 11"', 'var line12 = "line 12"'];

/** A project Alice sees, whose default repository is `repo`: the project filter every snippet
 *  read passes before any GitHub authority is asked. */
async function projectNaming(repo: string): Promise<void> {
  await createProject({ key: "VAULT", name: "Vault" });
  await putProjectDefaultRepository("VAULT", repo);
}

/** A browser of its own signed in as `person` through a fresh verified sign-in. */
async function verifiedBrowser(
  page: Page,
  person: (typeof verifiedPeople)[keyof typeof verifiedPeople],
  options: { readonly secondOrigin?: boolean } = {}
): Promise<BrowserContext> {
  const context = await page.context().browser()?.newContext();
  if (context === undefined) throw new Error("no browser for a second context");
  await signInVerified(context, person, options);
  return context;
}

/** Presses Authorize on the consent page `page` shows and holds the callback GitHub sends the
 *  browser to, which must be `registered`, the ONE registered callback of the Dispatch the link
 *  started at, so a browser of the row's choosing opens it. Answers its address.
 *
 *  The fake GitHub answers the Authorize POST with a 302 to the callback, and Playwright calls no
 *  route handler for a redirect hop, so the callback could not be held there. Instead the POST is
 *  routed: its answer is fetched without following the redirect (`route.fetch` with
 *  `maxRedirects: 0`), and the browser is given, at that same fake GitHub address, a 200 document
 *  whose script navigates to the callback named in the answer's Location
 *  (`location.replace`). That navigation is a new top-level request the fake GitHub's page starts,
 *  cross-site to Dispatch, not a redirect hop: the browser withholds the SameSite=Strict session
 *  cookie from it as it does from GitHub's own redirect, and Playwright routes it. The callback's
 *  route records its address and aborts it, so nothing reaches Dispatch and the code stays held.
 *  A POST answered with no Location is passed to the browser as the fake GitHub answered it. */
async function holdCallback(
  page: Page,
  registered: string = registeredCallback()
): Promise<string> {
  const seen: string[] = [];
  const authorize = (url: URL) => url.pathname === "/login/oauth/authorize";
  const callback = (url: URL) => url.pathname === "/auth/github/callback";
  await page.route(callback, async (route) => {
    seen.push(route.request().url());
    await route.abort();
  });
  await page.route(authorize, async (route) => {
    const request = route.request();
    if (request.method() !== "POST") {
      await route.fallback();
      return;
    }
    const answer = await route.fetch({ maxRedirects: 0 });
    const location = answer.headers().location;
    if (location === undefined) {
      await route.fulfill({ response: answer });
      return;
    }
    const target = new URL(location, request.url()).href;
    await route.fulfill({
      body: `<!doctype html><script>location.replace(${JSON.stringify(target)});</script>`,
      contentType: "text/html",
      status: 200,
    });
  });
  try {
    await page.getByRole("button", { exact: true, name: "Authorize" }).click();
    await expect
      .poll(() => seen.length, "the callback GitHub sent the browser to")
      .toBeGreaterThan(0);
  } finally {
    await page.unroute(authorize);
    await page.unroute(callback);
  }
  const held = new URL(seen[0] ?? "about:blank");
  expect(held.origin + held.pathname, "the ONE registered callback").toBe(registered);
  return held.href;
}

/** The address at `origin` whose request carries the link's flow cookie: the completion's. The
 *  start sets that cookie below /auth/github (routes/github_link.go, `githubLinkCookiePath`), so a
 *  read of the cookies at `origin` alone, the path /, leaves it out. */
function flowCookieAddress(origin: string): string {
  return `${origin}/auth/github/complete`;
}

/** Starts a link of `login` at `origin` and holds its callback, at `registered`. Answers the
 *  callback's address and the cookies the start set or changed at `origin`, the pending flow's:
 *  they are told apart by what changed, not by name, so a cookie an earlier flow left on the host
 *  cannot hide them. The fake GitHub's own cookie is written first, so it is no change of the
 *  start's. */
async function startHeldFlow(
  page: Page,
  login: string,
  origin: string,
  registered: string = registeredCallback()
): Promise<{ held: string; flow: Cookie[] }> {
  await signInToFakeGithub(page.context(), login);
  const before = await page.context().cookies(flowCookieAddress(origin));
  await startLink(page, login, { origin });
  const held = await holdCallback(page, registered);
  const flow = (await page.context().cookies(flowCookieAddress(origin))).filter(
    (cookie) => !before.some((each) => each.name === cookie.name && each.value === cookie.value)
  );
  expect(flow.length, `the pending flow's cookies the start set at ${origin}`).toBeGreaterThan(0);
  return { flow, held };
}

/** Hands `context`'s authentication at `origin` alone to `person`: the cookies a fresh verified
 *  sign-in of `person` writes replace those of the same names on that host, and every other
 *  cookie, the pending flow's and the other host's included, stays as it was. */
async function switchAuthentication(
  context: BrowserContext,
  origin: string,
  person: VerifiedPerson
): Promise<void> {
  const host = new URL(origin).hostname;
  const cookies = await verifiedSignIn(person);
  for (const name of new Set(cookies.map((cookie) => cookie.name)))
    await context.clearCookies({ domain: host, name });
  await context.addCookies(cookies.map((cookie) => ({ ...cookie, domain: host })));
}

/** Holds every cookie of `flow` to the value it had in `context` at `origin`. */
async function expectFlowKept(
  context: BrowserContext,
  origin: string,
  flow: readonly Cookie[]
): Promise<void> {
  const kept = await context.cookies(flowCookieAddress(origin));
  for (const cookie of flow) {
    expect(
      kept.find((each) => each.name === cookie.name)?.value,
      `the flow cookie ${cookie.name} after the switch`
    ).toBe(cookie.value);
  }
}

/** Every user-token request the fake GitHub received for `login` since `since` (its count of user
 *  reads), refused attempts included. */
async function userReadsSince(login: string, since: number) {
  return (await fakeGithubOAuth()).user_reads.slice(since).filter((read) => read.login === login);
}

// SLOW(>=2s): links through the fake GitHub's consent page and unlinks, then links and unlinks once through each API version.
test("connect and disconnect do not replace Dispatch sign-in", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  await watchSnippetAnswers(page.context());
  const before = (await page.context().cookies(dispatchOrigin())).find(
    (cookie) => cookie.name === "dsession"
  );
  expect(before, "Alice's Dispatch session before she links").toBeDefined();
  await page.goto("/settings");
  await expect(githubAction(page, "Connect GitHub")).toBeVisible();
  await expectUnlinked(page.context());

  await linkThroughSettings(page, alice);
  await expectLinked(page.context(), alice);
  // Dispatch's own session is the one she had: linking is no sign-in.
  const after = (await page.context().cookies(dispatchOrigin())).find(
    (cookie) => cookie.name === "dsession"
  );
  expect(after?.value, "Alice's Dispatch session after she links").toBe(before?.value);
  const whoami = await page.context().request.get("/auth/whoami");
  expect((await whoami.json()) as { login: string }).toMatchObject({
    login: verifiedPeople.alice.email,
  });
  expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
  // Alice's page draws the private preview, with its source.
  const href = `https://github.com/${repo}/blob/${commit}/${PATH}#L10-L12`;
  const asked = snippetRequests(page, repo);
  const drawn = await drawLinks(page, "VAULT", [href]);
  await expect(drawn.scope.locator("figure[data-github-snippet] pre code")).toHaveText(
    wanted.join("\n")
  );

  // She disconnects in Settings, in a second page of the same browser, which stays open until the
  // first page has heard of it.
  const settings = await page.context().newPage();
  try {
    await settings.goto("/settings");
    await githubAction(settings, "Disconnect GitHub").click();
    await expect(githubAction(settings, "Connect GitHub")).toBeVisible();
    // The preview already drawn in the first page clears, with no reload, to the plain link.
    await expect(
      drawn.scope.locator("figure[data-github-snippet]"),
      "the drawn preview after the Disconnect"
    ).toHaveCount(0);
    await expect(drawn.scope.locator(`a[href="${href}"]`)).toBeVisible();
  } finally {
    await settings.close();
  }
  await expectUnlinked(page.context());
  const signedIn = await page.context().request.get("/auth/whoami");
  expect(signedIn.status(), "Dispatch sign-in after the unlink").toBe(200);
  // The unlink revokes this connection's token alone, never the App's whole grant for the user.
  const oauth = await fakeGithubOAuth();
  expect(oauth.counts.revoke_token, "this connection's token revoked at GitHub").toBe(1);
  expect(oauth.counts.revoke_grant, "the App's grant for the user left as it is").toBe(0);
  // No later read uses the ended link, not even an attempt GitHub would refuse.
  const readsBefore = oauth.user_reads.length;
  expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
  // A fresh draw of the link on the same page asks again and draws only the plain link.
  const readsOfLink = asked.length;
  const card = await redrawComment(page, drawn);
  await expect(
    card.locator("figure[data-github-snippet]"),
    "the preview drawn again after the Disconnect"
  ).toHaveCount(0);
  await expect
    .poll(() => asked.length, "the page's read of the link after the Disconnect")
    .toBeGreaterThan(readsOfLink);
  await snippetAnswersHandled(page);
  await expect(
    card.locator("figure[data-github-snippet]"),
    "the preview once the page handled its answer"
  ).toHaveCount(0);
  await expect(card.locator(`a[href="${href}"]`)).toBeVisible();
  expect(
    await userReadsSince(alice.login, readsBefore),
    "user-token requests after the unlink"
  ).toEqual([]);

  // Each API version ends an established link of its own.
  for (const version of [1, 2] as const) {
    await test.step(`an established link unlinked through /api/v${version}`, async () => {
      await linkThroughSettings(page, alice);
      const linked = await expectLinked(page.context(), alice);
      expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
      const revoked = (await fakeGithubOAuth()).counts.revoke_token ?? 0;
      const unlink = await page
        .context()
        .request.delete(`${dispatchOrigin()}/api/v${version}/me/github-account`, {
          headers: { Origin: dispatchOrigin() },
        });
      expect(unlink.status(), `DELETE /api/v${version}/me/github-account`).toBeGreaterThanOrEqual(
        200
      );
      expect(unlink.status(), `DELETE /api/v${version}/me/github-account`).toBeLessThan(300);
      const ended = await expectUnlinked(page.context());
      expect(
        BigInt(ended.connection_generation),
        "the generation the unlink ended"
      ).toBeGreaterThan(BigInt(linked.connection_generation));
      expect(
        (await fakeGithubOAuth()).counts.revoke_token,
        "the connection's token revoked at GitHub"
      ).toBe(revoked + 1);
      const since = (await fakeGithubOAuth()).user_reads.length;
      expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
      expect(
        await userReadsSince(alice.login, since),
        "user-token requests after the unlink"
      ).toEqual([]);
      expect(
        (await page.context().request.get("/auth/whoami")).status(),
        "Dispatch sign-in after the unlink"
      ).toBe(200);
    });
  }
});

// SLOW(>=2s): links twice, once with a forged completion body and once with a refused /user.
test("GitHub verifies the linked numeric identity", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice, githubUsers.bob], [alice]);
  await projectNaming(repo);

  // A completion whose own body names another GitHub account links what GitHub's /user names.
  await page.route("**/auth/github/complete", async (route) => {
    const request = route.request();
    if (request.method() !== "POST") {
      await route.fallback();
      return;
    }
    const forged = {
      github_login: githubUsers.bob.login,
      github_user_id: String(githubUsers.bob.id),
      login: githubUsers.bob.login,
    };
    const sent = request.postData() ?? "";
    let postData: string;
    try {
      postData = JSON.stringify({ ...(JSON.parse(sent || "{}") as object), ...forged });
    } catch {
      postData = `${sent}${sent === "" ? "" : "&"}${new URLSearchParams(forged)}`;
    }
    await route.continue({
      headers: { ...request.headers(), "X-GitHub-Login": githubUsers.bob.login },
      postData,
    });
  });
  await linkThroughSettings(page, alice);
  await page.unroute("**/auth/github/complete");
  const status = await expectLinked(page.context(), alice);
  expect(
    status.github_user_id,
    "the numeric id, a decimal string a browser reads losslessly"
  ).toMatch(/^\d+$/);
  expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
  expect(
    (await fakeGithubOAuth()).counts.user,
    "GitHub's /user asked for the account"
  ).toBeGreaterThan(0);

  // A token /user refuses is no account: the completion, waited for to its answer, links nothing.
  await githubAction(page, "Disconnect GitHub").click();
  await expect(githubAction(page, "Connect GitHub")).toBeVisible();
  await changeFakeGithubUser(alice.login, { user_endpoint: "bad_credentials" });
  await startLink(page, alice.login);
  const refused = await authorizeAndComplete(page);
  expect(refused.stage, "the callback relayed to the completion").toBe("completion");
  expect(refused.status, "the completion GitHub's /user refused").toBeGreaterThanOrEqual(400);
  expect(refused.status, "the completion GitHub's /user refused").not.toBe(500);
  await page.goto("/settings");
  await expect(githubAction(page, "Connect GitHub")).toBeVisible();
  await expectUnlinked(page.context());
  expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
});

// SLOW(>=2s): links Alice and warms her proof on both processes, then signs in another account the provider gave her address.
test("same email with another provider subject inherits no link", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice, githubUsers.aliceReassigned], [alice]);
  await projectNaming(repo);
  await linkThroughSettings(page, alice);
  await expectLinked(page.context(), alice);
  // Alice's proof and the private bytes are warm on both processes before the other account reads.
  expect(await privateLines(page.context(), repo, commit), "Alice's warm private lines").toEqual([
    wanted,
    wanted,
  ]);
  const since = (await fakeGithubOAuth()).user_reads.length;

  const reassigned = await verifiedBrowser(page, verifiedPeople.aliceReassigned);
  try {
    expect(verifiedPeople.aliceReassigned.email).toBe(verifiedPeople.alice.email);
    await expectUnlinked(reassigned);
    // Projects are the address's, so the filter passes; the link and its warm proof are the old
    // subject's, and neither answers the new one.
    expect(await privateLines(reassigned, repo, commit), "the other account's lines").toEqual([
      null,
      null,
    ]);
    expect(
      await userReadsSince(alice.login, since),
      "requests made with Alice's token for the other account"
    ).toEqual([]);
    const settings = await reassigned.newPage();
    await settings.goto(`${dispatchOrigin()}/settings`);
    await expect(githubAction(settings, "Connect GitHub")).toBeVisible();
    await expect(githubAccountSection(settings)).not.toContainText(alice.login);
  } finally {
    await reassigned.close();
  }
  // The link stays the original subject's, untouched by the other account's sign-in. The other
  // account's sign-in of the address ended the principal Alice's browser held before it, so she
  // proves her own subject again with a fresh verified sign-in, and finds her link and lines.
  await signInVerified(page.context(), verifiedPeople.alice);
  await expectLinked(page.context(), alice);
  expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
});

// SLOW(>=2s): links Alice, then asks with an email header alone and with her agent token.
test("email-only headers and owner-bearing machine tokens cannot link", async ({
  page,
  playwright,
}) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  await linkThroughSettings(page, alice);
  await expectLinked(page.context(), alice);
  const token = await mintAgentToken("github-link-machine", "alice");
  const authorizations = (await fakeGithubOAuth()).counts.authorize ?? 0;

  const anonymous = await playwright.request.newContext({ baseURL: dispatchOrigin() });
  try {
    const askers: Record<string, Record<string, string>> = {
      "an agent token Alice owns": { Authorization: `Bearer ${token}` },
      "an email header alone": {
        "X-Dispatch-User": verifiedPeople.alice.email,
        "X-Goog-Authenticated-User-Email": `accounts.google.com:${verifiedPeople.alice.email}`,
      },
    };
    for (const [who, headers] of Object.entries(askers)) {
      for (const version of [1, 2]) {
        const status = await anonymous.get(`/api/v${version}/me/github-account`, { headers });
        expect(
          status.status(),
          `${who}: GET /api/v${version}/me/github-account`
        ).toBeGreaterThanOrEqual(400);
        expect(status.status(), `${who}: GET /api/v${version}/me/github-account`).toBeLessThan(500);
      }
      const start = await anonymous.post("/auth/github/start", { headers, maxRedirects: 0 });
      expect(start.headers().location ?? "", `${who}: POST /auth/github/start`).not.toContain(
        "/login/oauth/authorize"
      );
      expect(start.status(), `${who}: POST /auth/github/start`).toBeGreaterThanOrEqual(400);
      expect(start.status(), `${who}: POST /auth/github/start`).toBeLessThan(500);
      const unlink = await anonymous.delete("/api/v1/me/github-account", { headers });
      expect(unlink.status(), `${who}: DELETE /api/v1/me/github-account`).toBeGreaterThanOrEqual(
        400
      );
      expect(unlink.status(), `${who}: DELETE /api/v1/me/github-account`).toBeLessThan(500);
      for (const version of [1, 2]) {
        const snippet = await anonymous.get(
          `/api/v${version}/repositories/${repo}/snippet?${new URLSearchParams({ blob: `${commit}/${PATH}`, from: "10", to: "12" })}`,
          { headers }
        );
        const body = (await snippet.json().catch(() => null)) as {
          snippet?: { lines?: unknown } | null;
        } | null;
        expect(
          body?.snippet?.lines ?? null,
          `${who}: private lines through API v${version}`
        ).toBeNull();
      }
    }
  } finally {
    await anonymous.dispose();
  }
  // The machine's attempts changed nothing of Alice's link and started no authorization.
  expect(
    (await fakeGithubOAuth()).counts.authorize ?? 0,
    "authorizations the attempts started"
  ).toBe(authorizations);
  await expectLinked(page.context(), alice);
});

// SLOW(>=2s): holds two of Alice's callbacks, opening one in Bob's browser and one in hers.
test("cross-site Strict-cookie callback completes only as its initiating person", async ({
  page,
}) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const { repo } = await seedPrivateSource([alice, bob], [alice, bob]);
  await projectNaming(repo);
  const callbacks: { cookie: string; url: string }[] = [];
  page.on("request", async (request) => {
    if (new URL(request.url()).pathname === "/auth/github/callback") {
      callbacks.push({ cookie: (await request.allHeaders()).cookie ?? "", url: request.url() });
    }
  });
  await startLink(page, alice.login);
  const forBob = await holdCallback(page);
  await startLink(page, alice.login);
  const forAlice = await holdCallback(page);
  // GitHub's navigation to the callback is cross-site, so the Strict session cookie stays home.
  // The listener reads each callback's cookies after its route already held it, so wait for both.
  await expect.poll(() => callbacks.length, "the held callbacks whose cookies were read").toBe(2);
  for (const held of callbacks) {
    expect(held.cookie, "the cookies of the cross-site callback").not.toMatch(
      /(?:^|;\s*)dsession=/
    );
  }

  // Bob's browser opening Alice's callback links nobody: state is no permission for his browser,
  // and the completion, waited for to its answer, is refused before any code is exchanged.
  const bobBrowser = await verifiedBrowser(page, verifiedPeople.bob);
  try {
    const bobPage = await bobBrowser.newPage();
    const opened = await settleCallback(bobPage, () => bobPage.goto(forBob));
    await expectRefusedCallback(opened, "Bob's browser opening Alice's callback");
    await expectUnlinked(bobBrowser);
    await expectUnlinked(page.context());
  } finally {
    await bobBrowser.close();
  }

  // Alice's own browser completes her other callback, same-origin, with her session.
  const completed = await settleCallback(page, () => page.goto(forAlice));
  expectRelayedCompletion(completed, dispatchOrigin());
  expect(completed.status, "the same-origin completion's answer").toBeLessThan(400);
  expect(completed.completion?.cookie ?? "", "the same-origin completion's cookies").toMatch(
    /(?:^|;\s*)dsession=/
  );
  await expectLinked(page.context(), alice);
});

// SLOW(>=2s): starts five links, each ended by a wrong state, expiry, replay, sign-out or switch.
test("wrong expired replayed or switched-person completion is refused", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const { repo } = await seedPrivateSource([alice, bob], [alice, bob]);
  await projectNaming(repo);
  const open = (url: string) => settleCallback(page, () => page.goto(url));

  await test.step("a wrong state", async () => {
    await startLink(page, alice.login);
    const held = new URL(await holdCallback(page));
    held.searchParams.set("state", `${held.searchParams.get("state") ?? ""}x`);
    await expectRefusedCallback(await open(held.href), "a wrong state");
    await expectUnlinked(page.context());
  });

  await test.step("an expired state", async () => {
    await startLink(page, alice.login);
    const held = await holdCallback(page);
    // Past the ten-minute pending-flow bound, by the database's clock, of the flow Alice (by her
    // Dispatch login) started.
    await ageGithubState({
      ageMs: minutes(11),
      kind: "pending_link",
      person: verifiedPeople.alice.email,
    });
    await expectRefusedCallback(await open(held), "an expired state");
    await expectUnlinked(page.context());
  });

  await test.step("a replayed callback", async () => {
    await startLink(page, alice.login);
    const held = await holdCallback(page);
    const first = await open(held);
    expectRelayedCompletion(first, dispatchOrigin());
    expect(first.status, "the first completion's answer").toBeLessThan(400);
    const linked = await expectLinked(page.context(), alice);
    await expectRefusedCallback(await open(held), "the replayed callback");
    expect(await githubAccount(page.context()), "the link after the replay").toEqual(linked);
    await page.goto("/settings");
    await githubAction(page, "Disconnect GitHub").click();
    await expect(githubAction(page, "Connect GitHub")).toBeVisible();
  });

  await test.step("a sign-out before the callback", async () => {
    await startLink(page, alice.login);
    const held = await holdCallback(page);
    const out = await page
      .context()
      .request.post("/auth/logout", { headers: { Origin: dispatchOrigin() } });
    expect(out.status(), "POST /auth/logout").toBe(200);
    await expectRefusedCallback(await open(held), "a callback after Alice signed out");
    await signInVerified(page.context(), verifiedPeople.alice);
    await expectUnlinked(page.context());
  });

  await test.step("a switch to another person before the callback", async () => {
    // Only the authentication changes hands: the flow cookies the start set stay in the browser,
    // so the refusal is the completion's comparison of the person, not a missing flow.
    const { flow, held } = await startHeldFlow(page, alice.login, dispatchOrigin());
    await switchAuthentication(page.context(), dispatchOrigin(), verifiedPeople.bob);
    await expectFlowKept(page.context(), dispatchOrigin(), flow);
    const whoami = await page.context().request.get(`${dispatchOrigin()}/auth/whoami`);
    expect(
      ((await whoami.json()) as { login: string }).login,
      "the browser's person after the switch"
    ).toBe(verifiedPeople.bob.email);
    await expectRefusedCallback(await open(held), "Alice's flow completed by Bob");
    await expectUnlinked(page.context());
    const aliceAgain = await verifiedBrowser(page, verifiedPeople.alice);
    try {
      await expectUnlinked(aliceAgain);
    } finally {
      await aliceAgain.close();
    }
  });
});

/** The answer of a Dispatch build with no completion route to the relay's POST (`writeNoRoute`),
 *  as an older build answers it while a release rolls out. */
const olderBuildCompletion = {
  body: JSON.stringify({
    code: "NOT_FOUND",
    error: "no route for POST /auth/github/complete",
    hint: "GET /api/v1 lists every route",
  }),
  status: 404,
};

/** What the relay page says when every attempt met a build without the completion route. */
const rollingReleaseRefusal = `GitHub was not linked: ${NO_ROUTE_ROLLING_RELEASE_MESSAGE}`;

/** Answers the first `refusals` completion POSTs `page` sends with `answer`, and lets each later one
 *  reach Dispatch. Answers the relay page's address as it sent each POST, and the route's removal. */
async function answerCompletions(
  page: Page,
  refusals: number,
  answer: { readonly status: number; readonly body: string }
): Promise<{ readonly posted: string[]; readonly unroute: () => Promise<void> }> {
  const posted: string[] = [];
  const completion = "**/auth/github/complete";
  await page.route(completion, async (route) => {
    if (route.request().method() !== "POST") {
      await route.fallback();
      return;
    }
    posted.push(page.url());
    if (posted.length > refusals) {
      await route.fallback();
      return;
    }
    await route.fulfill({
      body: answer.body,
      contentType: "application/json",
      status: answer.status,
    });
  });
  return { posted, unroute: () => page.unroute(completion) };
}

/** A second completion POST would leave the relay page at most 1.25 s after the first answer
 *  (its first wait, jittered by a quarter), so a row that holds that none followed waits past it. */
const pastTheFirstWait = 2_000;

// SLOW(>=2s): two completion POSTs meet an older build's missing route, and the third links after the relay's 1 and 2 s waits.
test("the relay sends its completion again past an older build's missing route", async ({
  page,
}) => {
  const alice = githubUsers.alice;
  const { repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  const { posted } = await answerCompletions(page, 2, olderBuildCompletion);
  await startLink(page, alice.login);
  const exchanges = (await fakeGithubOAuth()).counts.token_code ?? 0;
  await page.getByRole("button", { exact: true, name: "Authorize" }).click();
  await expect(page, "the relay's landing once a build with the route answered").toHaveURL(
    /\/settings(?:[?#].*)?$/,
    { timeout: 15_000 }
  );
  await expect(githubAction(page, "Disconnect GitHub")).toBeVisible();
  await expectLinked(page.context(), alice);
  expect(
    posted.length,
    "completion POSTs: two older-build refusals, then the one that linked"
  ).toBe(3);
  for (const address of posted)
    expect(address, "the relay's address as it posted").not.toContain("code=");
  expect(
    ((await fakeGithubOAuth()).counts.token_code ?? 0) - exchanges,
    "codes the fake GitHub exchanged"
  ).toBe(1);
});

// SLOW(>=2s): every completion POST meets an older build's missing route, through the relay's 1, 2 and 4 s waits.
test("the relay says a release is in progress after its last wait", async ({ page }) => {
  const alice = githubUsers.alice;
  const { repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  const { posted } = await answerCompletions(page, 4, olderBuildCompletion);
  await startLink(page, alice.login);
  const exchanges = (await fakeGithubOAuth()).counts.token_code ?? 0;
  await page.getByRole("button", { exact: true, name: "Authorize" }).click();
  await expect(page.locator("#status"), "the relay's refusal once every wait is spent").toHaveText(
    rollingReleaseRefusal,
    { timeout: 15_000 }
  );
  // No wait is left after the fourth answer, so a fifth POST would leave at once: none may follow.
  await page.waitForTimeout(pastTheFirstWait);
  expect(posted.length, "completion POSTs: the first and one after each of three waits").toBe(4);
  expect(page.url(), "the relay's address").not.toContain("code=");
  expect((await fakeGithubOAuth()).counts.token_code ?? 0, "codes the fake GitHub exchanged").toBe(
    exchanges
  );
  await expectUnlinked(page.context());
});

// SLOW(>=2s): waits out the relay's first retry wait to show no second POST followed the answer.
test("the relay shows a completion whose outcome is unknown as possibly linked", async ({
  page,
}) => {
  const alice = githubUsers.alice;
  const { repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  const unknown = "GitHub may have been linked. Open Settings to see whether it is connected.";
  const { posted } = await answerCompletions(page, 1, {
    body: JSON.stringify({ code: "GITHUB_LINK_OUTCOME_UNKNOWN", error: unknown }),
    status: 500,
  });
  await startLink(page, alice.login);
  await page.getByRole("button", { exact: true, name: "Authorize" }).click();
  await expect(page.locator("#status"), "the relay's word for an unknown outcome").toHaveText(
    unknown
  );
  await expect(page.getByRole("link", { name: "Back to Settings" })).toBeVisible();
  // A retry would leave the page within 1.25 s of the answer, so none may follow this wait.
  await page.waitForTimeout(pastTheFirstWait);
  expect(posted.length, "completion POSTs").toBe(1);
});

// SLOW(>=2s): each of three refusals waits out the relay's first retry wait to show no second POST followed.
test("the relay sends no completion again after any other refusal", async ({ page }) => {
  const alice = githubUsers.alice;
  const { repo } = await seedPrivateSource([alice, githubUsers.bob], [alice, githubUsers.bob]);
  await projectNaming(repo);
  for (const [what, code, status, error] of [
    ["a not-found that is no missing route", "NOT_FOUND", 404, "not found"],
    [
      "a link ended while it completed",
      "GITHUB_LINK_ENDED",
      409,
      "the GitHub link was ended while it completed; start again in Settings",
    ],
  ] as const) {
    await test.step(what, async () => {
      const { posted, unroute } = await answerCompletions(page, 1, {
        body: JSON.stringify({ code, error }),
        status,
      });
      try {
        await startLink(page, alice.login);
        const exchanges = (await fakeGithubOAuth()).counts.token_code ?? 0;
        await page.getByRole("button", { exact: true, name: "Authorize" }).click();
        await expect(page.locator("#status"), `${what}: the relay's refusal`).toHaveText(
          `GitHub was not linked: ${error}`
        );
        // A retry would leave the page within 1.25 s of the refusal, so none may follow this wait.
        await page.waitForTimeout(pastTheFirstWait);
        expect(posted.length, `${what}: completion POSTs`).toBe(1);
        expect(
          (await fakeGithubOAuth()).counts.token_code ?? 0,
          `${what}: codes the fake GitHub exchanged`
        ).toBe(exchanges);
        await expectUnlinked(page.context());
      } finally {
        await unroute();
      }
    });
  }

  await test.step("Dispatch's own refusal of a switched person", async () => {
    const { held } = await startHeldFlow(page, alice.login, dispatchOrigin());
    await switchAuthentication(page.context(), dispatchOrigin(), verifiedPeople.bob);
    let posts = 0;
    const count = (request: { method(): string; url(): string }) => {
      if (
        request.method() === "POST" &&
        new URL(request.url()).pathname === "/auth/github/complete"
      )
        posts += 1;
    };
    page.on("request", count);
    try {
      await expectRefusedCallback(
        await settleCallback(page, () => page.goto(held)),
        "Alice's flow completed by Bob"
      );
      // A retry would leave the page within 1.25 s of Dispatch's refusal, so none may follow this wait.
      await page.waitForTimeout(pastTheFirstWait);
      expect(posts, "completion POSTs after Dispatch's refusal").toBe(1);
    } finally {
      page.off("request", count);
    }
  });
});

// SLOW(>=2s): holds Bob's and Alice's callbacks, opens Bob's code under Alice's state, then links Bob's own callback.
test("a callback carrying another flow's authorization code is refused", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const origin = dispatchOrigin();
  await seedGithubLinking([alice, bob]);
  const bobBrowser = await verifiedBrowser(page, verifiedPeople.bob);
  try {
    const bobPage = await bobBrowser.newPage();
    await expectUnlinked(page.context());
    await expectUnlinked(bobBrowser);
    const { held: bobHeld } = await startHeldFlow(bobPage, bob.login, origin);
    const { held: aliceHeld } = await startHeldFlow(page, alice.login, origin);
    const injected = new URL(aliceHeld);
    const other = new URL(bobHeld);
    const code = other.searchParams.get("code");
    expect(code, "Bob's own held code").toBeTruthy();
    expect(injected.searchParams.get("code"), "Alice's own held code").toBeTruthy();
    expect(code, "the codes belong to different flows").not.toBe(injected.searchParams.get("code"));
    expect(injected.searchParams.get("state"), "Alice's valid held state").toBeTruthy();
    expect(other.searchParams.get("state"), "the flows have distinct states").not.toBe(
      injected.searchParams.get("state")
    );
    injected.searchParams.set("code", code ?? "");

    const before = await fakeGithubOAuth();
    await test.step("Alice's valid state with Bob's code", async () => {
      // Do not call expectRefusedCallback here because the fake increments counts.token_code
      // before it checks PKCE.
      const result = await settleCallback(page, () => page.goto(injected.href));
      expectRelayedCompletion(result, origin);
      expect(
        result.status,
        "a callback carrying Bob's code: the terminal answer"
      ).toBeGreaterThanOrEqual(400);
      expect(result.status, "a callback carrying Bob's code: no server error").toBeLessThan(500);
      await expectUnlinked(page.context());
      await expectUnlinked(bobBrowser);
      const after = await fakeGithubOAuth();
      expect(
        after.exchanges.slice(before.exchanges.length),
        "the fake GitHub refused the mismatched PKCE verifier"
      ).toEqual([{ login: bob.login, outcome: "pkce_mismatch", pkce: false }]);
      expect(
        after.access_tokens.length - before.access_tokens.length,
        "new access tokens issued for the mismatched callback"
      ).toBe(0);
    });

    await test.step("Bob's own held callback still completes", async () => {
      const completed = await settleCallback(bobPage, () => bobPage.goto(bobHeld));
      expectRelayedCompletion(completed, origin);
      expect(completed.status, "Bob's own completion answer").toBeLessThan(400);
      await expectLinked(bobBrowser, bob);
      await expectUnlinked(page.context());
    });
  } finally {
    await bobBrowser.close();
  }
});

/** Every Dispatch address `page` asks from now on, and every frame its Dispatch sockets receive,
 *  for the token scans. The round-robin proxy reads the answers (`captureAnswers`). */
interface PageTraffic {
  readonly urls: string[];
  readonly frames: string[];
}

function pageTraffic(page: Page): PageTraffic {
  const urls = requestedUrls(page);
  const frames: string[] = [];
  const dispatchHost = new URL(dispatchOrigin()).host;
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).host !== dispatchHost) return;
    socket.on("framereceived", ({ payload }) =>
      frames.push(typeof payload === "string" ? payload : payload.toString("utf8"))
    );
  });
  return { frames, urls };
}

/** Whether the row armed the round-robin proxy's answer capture (`captureAnswers`). The file's
 *  `afterEach` disarms it, so a row that failed leaves no later row's answers held until they end. */
let capturingAnswers = false;

test.afterEach(async () => {
  if (!capturingAnswers) return;
  capturingAnswers = false;
  const stopped = await fetch(`${dispatchOrigin()}/_proxy/answers/stop`, { method: "POST" });
  expect(stopped.status, "POST /_proxy/answers/stop").toBe(204);
});

/** Arms the round-robin proxy's answer capture (`POST /_proxy/answers/start`,
 *  e2e/round-robin-proxy.ts): from now on the proxy reads every Dispatch answer whole, to the page
 *  and to the browser context's own requests alike, whether or not its reader waits for it. The
 *  GitHub link's relay page leaves once it has the completion's headers, so its browser keeps no
 *  body of that answer. */
async function captureAnswers(): Promise<void> {
  capturingAnswers = true;
  const started = await fetch(`${dispatchOrigin()}/_proxy/answers/start`, { method: "POST" });
  expect(started.status, "POST /_proxy/answers/start").toBe(204);
}

/** Every Dispatch answer the proxy captured since `captureAnswers`, once no request is still
 *  waiting for its whole answer. */
async function capturedAnswers(): Promise<readonly CapturedAnswer[]> {
  let captured: CapturedAnswers = { answers: [], waiting: [] };
  await expect
    .poll(async () => {
      const response = await fetch(`${dispatchOrigin()}/_proxy/answers`);
      if (response.status !== 200) {
        return [`GET /_proxy/answers answered ${response.status}: ${await response.text()}`];
      }
      captured = (await response.json()) as CapturedAnswers;
      return captured.waiting.map(
        ({ method, path, upstream }) => `${method} ${path} (Dispatch ${upstream.toUpperCase()})`
      );
    }, "Dispatch requests still waiting for their answer")
    .toEqual([]);
  return captured.answers;
}

/** Holds every token the fake GitHub has issued to be absent, in every clear or encoded form,
 *  from every stored row, every server log, every Dispatch answer the proxy captured since
 *  `captureAnswers` (the GitHub link's completion and the browser context's own reads among
 *  them), every socket frame and address `traffic` saw, both account status reads and `page`'s
 *  content. An answer whose body the proxy could not read fails the scan, for its text was not
 *  scanned. */
async function expectTokensSealed(page: Page, traffic: PageTraffic) {
  const answers = await capturedAnswers();
  const named = (answer: CapturedAnswer) =>
    `${answer.method} ${answer.path} (${answer.status ?? "no answer"}, Dispatch ${answer.upstream.toUpperCase()})`;
  expect(
    answers.flatMap((answer) => ("unread" in answer ? [`${named(answer)}: ${answer.unread}`] : [])),
    "Dispatch answers whose text could not be read"
  ).toEqual([]);
  const tokens = await issuedGithubTokens();
  expect(
    await tablesHoldingTokens(tokens),
    "tables holding a token in the clear or merely encoded"
  ).toEqual([]);
  expect(logsHoldingTokens(tokens), "server logs holding a token").toEqual([]);
  const status = await readGithubAccount(page.context(), 1);
  const statusV2 = await readGithubAccount(page.context(), 2);
  const content = await page.content();
  for (const token of tokens) {
    expect(
      traffic.urls.filter((url) => url.includes(token)),
      "addresses carrying a token"
    ).toEqual([]);
    expect(
      answers.flatMap((answer) =>
        "text" in answer && answer.text.includes(token) ? [named(answer)] : []
      ),
      "Dispatch answers carrying a token"
    ).toEqual([]);
    expect(
      traffic.frames.filter((frame) => frame.includes(token)),
      "Dispatch socket frames carrying a token"
    ).toEqual([]);
    expect(
      status.text.includes(token) || statusV2.text.includes(token),
      "the account status carries a token"
    ).toBe(false);
    expect(content.includes(token), "the Settings page carries a token").toBe(false);
  }
  return tokens;
}

// SLOW(>=2s): links Alice and scans the database, the server logs, the page and its addresses.
test("stored tokens are sealed and absent from browser and logs", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  await captureAnswers();
  const traffic = pageTraffic(page);
  await linkThroughSettings(page, alice);
  const reads = [
    ...(await privateReads(page.context(), repo, commit, { version: 1 })),
    ...(await privateReads(page.context(), repo, commit, { version: 2 })),
  ];
  expect(reads.map((read) => read.lines)).toEqual([wanted, wanted, wanted, wanted]);
  const tokens = await expectTokensSealed(page, traffic);
  expect(tokens.length, "the tokens GitHub issued the link").toBeGreaterThanOrEqual(2);
  // The link is stored, under Alice's numeric GitHub id.
  expect(await tablesHolding([String(alice.id)]), "tables holding the link").not.toEqual([]);
});

// SLOW(>=2s): expires Alice's token at GitHub and in Dispatch, reads through both processes at once, then scans the new pair.
test("two replicas rotate one refresh pair", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  await captureAnswers();
  const traffic = pageTraffic(page);
  await linkThroughSettings(page, alice);
  const original = Math.max(
    ...(await fakeGithubOAuth()).access_tokens.map((token) => token.sequence)
  );
  // Past the access token's expiry at GitHub and in Dispatch, and so past every proof made with it.
  expect(await expireFakeGithubAccessTokens(alice.login), "tokens GitHub expired").toBeGreaterThan(
    0
  );
  await ageGithubState({ expiresInMs: -minutes(1), githubUserId: alice.id, kind: "token" });
  const since = (await fakeGithubOAuth()).user_reads.length;
  const refresh = await holdFakeGithub({ kind: "token_refresh", login: alice.login });
  const held = privateReads(page.context(), repo, commit);
  await expect.poll(() => refresh.arrived(), "the refresh that reached GitHub").toBe(1);
  // While the winner's refresh is held, the other process waits for it rather than spending the
  // same one-use refresh token.
  await page.waitForTimeout(1_000);
  expect(await refresh.arrived(), "refreshes at GitHub while one is held").toBe(1);
  await refresh.release();
  const heldReads = await held;
  expect(heldReads.map((read) => read.lines)).toEqual([wanted, wanted]);
  const oauth = await fakeGithubOAuth();
  expect(oauth.counts.token_refresh, "refresh requests GitHub received").toBe(1);
  expect(oauth.refreshes.map((each) => each.outcome)).toEqual(["rotated"]);
  const rotated = Math.max(...oauth.access_tokens.map((token) => token.sequence));
  expect(rotated, "the committed successor").toBeGreaterThan(original);
  // Every request either process made for Alice after the expiry used the committed successor:
  // none spent the expired token, refused or not. One shared proof may be all they needed.
  const laterReads = await privateReads(page.context(), repo, commit);
  expect(laterReads.map((read) => read.lines)).toEqual([wanted, wanted]);
  const after = await userReadsSince(alice.login, since);
  expect(after.length, "requests made for Alice after her token expired").toBeGreaterThan(0);
  expect(
    after.map(({ token_sequence, token_state }) => ({ token_sequence, token_state })),
    "the token each post-expiry request carried"
  ).toEqual(after.map(() => ({ token_sequence: rotated, token_state: "live" })));
  expect((await fakeGithubOAuth()).counts.token_refresh, "refreshes after both read").toBe(1);
  await expectLinked(page.context(), alice);
  // The pair the refresh issued is sealed and disclosed nowhere, as the first pair is.
  await page.goto("/settings");
  const tokens = await expectTokensSealed(page, traffic);
  expect(tokens.length, "the tokens of both pairs").toBeGreaterThanOrEqual(4);
});

for (const outcome of ["lost", "invalid"] as const) {
  // SLOW(>=2s): expires Alice's token, reads through a lost or refused refresh, then reconnects.
  test(`lost or invalid refresh requires reconnect: ${outcome}`, async ({ page }) => {
    const alice = githubUsers.alice;
    const { commit, repo } = await seedPrivateSource([alice], [alice]);
    await projectNaming(repo);
    await linkThroughSettings(page, alice);
    await changeFakeGithubUser(alice.login, { refresh: outcome });
    expect(
      await expireFakeGithubAccessTokens(alice.login),
      "tokens GitHub expired"
    ).toBeGreaterThan(0);
    await ageGithubState({ expiresInMs: -minutes(1), githubUserId: alice.id, kind: "token" });
    expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
    expect(await githubAccount(page.context())).toMatchObject({
      github_user_id: String(alice.id),
      state: "reconnect_required",
    });
    // The spent or refused refresh token is not tried again.
    expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
    const oauth = await fakeGithubOAuth();
    expect(oauth.counts.token_refresh, "refreshes GitHub received").toBe(1);
    expect(
      oauth.refreshes.map((each) => each.outcome),
      "the refresh as GitHub recorded it"
    ).toEqual([outcome === "lost" ? "lost" : "bad_refresh_token"]);
    await changeFakeGithubUser(alice.login, { refresh: "rotate" });
    await linkThroughSettings(page, alice, { action: "Reconnect GitHub" });
    await expectLinked(page.context(), alice);
    expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
  });
}

// SLOW(>=2s): holds a completion's code exchange and a refresh at GitHub, unlinking under each.
test("unlink defeats held callback and refresh", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);

  await test.step("a held completion", async () => {
    const exchange = await holdFakeGithub({ kind: "token_code", login: alice.login });
    await startLink(page, alice.login);
    const settling = settleCallback(page, () =>
      page.getByRole("button", { exact: true, name: "Authorize" }).click()
    );
    await expect.poll(() => exchange.arrived(), "the held code exchange").toBe(1);
    const unlink = await page
      .context()
      .request.delete(`${dispatchOrigin()}/api/v2/me/github-account`, {
        headers: { Origin: dispatchOrigin() },
      });
    expect(unlink.status(), "DELETE /api/v2/me/github-account").toBeLessThan(300);
    await exchange.release();
    const result = await settling;
    expect(result.stage, "the callback relayed to the completion").toBe("completion");
    expect(result.status, "the completion that lost to the unlink").toBeGreaterThanOrEqual(400);
    expect(result.status, "the completion that lost to the unlink").toBeLessThan(500);
    await page.goto("/settings");
    await expectUnlinked(page.context());
    expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
  });

  await test.step("a held refresh", async () => {
    await linkThroughSettings(page, alice);
    const linked = await expectLinked(page.context(), alice);
    expect(
      await expireFakeGithubAccessTokens(alice.login),
      "tokens GitHub expired"
    ).toBeGreaterThan(0);
    await ageGithubState({ expiresInMs: -minutes(1), githubUserId: alice.id, kind: "token" });
    const refresh = await holdFakeGithub({ kind: "token_refresh", login: alice.login });
    const read = privateLines(page.context(), repo, commit);
    await expect.poll(() => refresh.arrived(), "the held refresh").toBe(1);
    const unlink = await page
      .context()
      .request.delete(`${dispatchOrigin()}/api/v1/me/github-account`, {
        headers: { Origin: dispatchOrigin() },
      });
    expect(unlink.status(), "DELETE /api/v1/me/github-account").toBeLessThan(300);
    const issuedBefore = Math.max(
      ...(await fakeGithubOAuth()).access_tokens.map((token) => token.sequence)
    );
    await refresh.release();
    expect(await read).toEqual([null, null]);
    const after = await expectUnlinked(page.context());
    expect(BigInt(after.connection_generation), "the generation the unlink ended").toBeGreaterThan(
      BigInt(linked.connection_generation)
    );
    const rotated = Math.max(
      ...(await fakeGithubOAuth()).access_tokens.map((token) => token.sequence)
    );
    const since = (await fakeGithubOAuth()).user_reads.length;
    expect(await privateLines(page.context(), repo, commit)).toEqual([null, null]);
    expect(
      (await fakeGithubOAuth()).user_reads.filter((each) => each.token_sequence === rotated),
      "requests made with the pair the released refresh rotated, refused ones included"
    ).toEqual([]);
    expect(
      await userReadsSince(alice.login, since),
      "user-token requests after the unlink"
    ).toEqual([]);
    // The released refresh leaves the ended connection as the unlink left it, with no sealed
    // token, and the access token GitHub rotated for it is revoked, since no connection keeps it.
    const ended = `select state, access_token is not null, refresh_token is not null
      from github_connections where subject = '${verifiedPeople.alice.subject}'`;
    expect(
      await sql(ended),
      "Alice's ended connection: state|sealed access token|sealed refresh token"
    ).toBe("unlinked|f|f");
    expect(rotated, "the sequence the released refresh issued").toBeGreaterThan(issuedBefore);
    expect(
      (await fakeGithubOAuth()).access_tokens.find((token) => token.sequence === rotated)?.revoked,
      "the access token the released refresh rotated, at GitHub"
    ).toBe(true);
  });
});

// SLOW(>=2s): links Alice, signs her out of Dispatch and back in as the same subject.
test("same subject reconnects after Dispatch logout", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  await linkThroughSettings(page, alice);
  const linked = await expectLinked(page.context(), alice);
  const exchanges = (await fakeGithubOAuth()).counts.token_code;
  const out = await page
    .context()
    .request.post("/auth/logout", { headers: { Origin: dispatchOrigin() } });
  expect(out.status(), "POST /auth/logout").toBe(200);
  expect(
    (await readGithubAccount(page.context(), 1)).status,
    "the status after Dispatch sign-out: no session"
  ).toBe(401);
  await page.context().clearCookies();
  await signInVerified(page.context(), verifiedPeople.alice);
  expect(
    await githubAccount(page.context()),
    "the link after the same subject signs in again"
  ).toEqual(linked);
  expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
  expect((await fakeGithubOAuth()).counts.token_code, "OAuth exchanges for the return").toBe(
    exchanges
  );
  await page.goto("/settings");
  await expect(githubAccountSection(page)).toContainText(alice.login);
});

// SLOW(>=2s): links from each hostname through the one callback, then completes a flow from the other hostname and as another person.
test("one callback completes from either Dispatch hostname", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const { commit, repo } = await seedPrivateSource([alice, bob], [alice, bob]);
  await projectNaming(repo);
  const second = secondDispatchOrigin();

  await test.step("Alice starts and completes at the second hostname", async () => {
    await page.context().clearCookies();
    await signInVerified(page.context(), verifiedPeople.alice, { secondOrigin: true });
    const urls = requestedUrls(page);
    // linkThroughSettings holds the relay and the completion POST to the second hostname.
    await linkThroughSettings(page, alice, { origin: second });
    await expectLinked(page.context(), alice);
    await expectLinked(page.context(), alice, { origin: second });
    expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
    for (const token of await issuedGithubTokens()) {
      expect(
        urls.filter((url) => url.includes(token)),
        "addresses carrying a token"
      ).toEqual([]);
    }
  });

  await test.step("Bob starts and completes at the canonical hostname", async () => {
    const bobBrowser = await verifiedBrowser(page, verifiedPeople.bob);
    try {
      const bobPage = await bobBrowser.newPage();
      await linkThroughSettings(bobPage, bob);
      await expectLinked(bobBrowser, bob);
    } finally {
      await bobBrowser.close();
    }
  });

  await test.step("both used the one registered callback", async () => {
    const oauth = await fakeGithubOAuth();
    expect(new Set(oauth.redirect_uris), "redirect URIs the authorizations named").toEqual(
      new Set([registeredCallback()])
    );
    expect(oauth.counts.authorize_refused, "authorizations GitHub refused").toBe(0);
    expect(oauth.exchanges.map(({ login, pkce }) => ({ login, pkce }))).toEqual([
      { login: alice.login, pkce: true },
      { login: bob.login, pkce: true },
    ]);
  });

  await test.step("a completion posted from the other hostname links nothing", async () => {
    await page.goto(`${second}/settings`);
    await githubAction(page, "Disconnect GitHub").click();
    await expect(githubAction(page, "Connect GitHub")).toBeVisible();
    await startLink(page, alice.login, { origin: second });
    const relay = await callbackRelay(page, await holdCallback(page));
    expect(relay.origin, "the relay the signed state names: the second hostname").toBe(second);
    // The same relay at the canonical hostname, where Alice's session is valid but the flow
    // cookie the second hostname holds is not.
    const elsewhere = await settleRelay(
      page,
      new URL(`${relay.pathname}${relay.search}${relay.hash}`, dispatchOrigin()).href
    );
    expect(elsewhere.origin, "the completion's origin").toBe(dispatchOrigin());
    expect(elsewhere.status, "a completion posted from the other hostname").toBeGreaterThanOrEqual(
      400
    );
    expect(elsewhere.status, "a completion posted from the other hostname").toBeLessThan(500);
    expect((await fakeGithubOAuth()).counts.token_code, "codes exchanged").toBe(
      elsewhere.exchangesAtOpen
    );
    await expectUnlinked(page.context());
    await expectUnlinked(page.context(), { origin: second });
  });

  await test.step("another person at the initiating hostname links nothing", async () => {
    const { flow, held } = await startHeldFlow(page, alice.login, second);
    // Only the second hostname's session changes hands, to Bob; the canonical hostname keeps
    // Alice's, and the flow cookies stay.
    await switchAuthentication(page.context(), second, verifiedPeople.bob);
    await expectFlowKept(page.context(), second, flow);
    const switched = await page.context().request.get(`${second}/auth/whoami`);
    expect(
      ((await switched.json()) as { login: string }).login,
      "the second hostname's person"
    ).toBe(verifiedPeople.bob.email);
    const canonical = await page.context().request.get(`${dispatchOrigin()}/auth/whoami`);
    expect(
      ((await canonical.json()) as { login: string }).login,
      "the canonical hostname's person"
    ).toBe(verifiedPeople.alice.email);
    // Bob linked his own account in the second step; Alice's flow must leave it as it was.
    const bobsLink = await githubAccount(page.context(), { origin: second });
    expect(bobsLink.github_login, "Bob's own link before Alice's flow completes").toBe(bob.login);
    const result = await settleCallback(page, () => page.goto(held));
    expect(result.relay?.url ?? "", "the relay the callback sent the browser to").toContain(second);
    await expectRefusedCallback(
      result,
      "Alice's flow completed by Bob at the hostname it started at"
    );
    await expectUnlinked(page.context());
    expect(
      await githubAccount(page.context(), { origin: second }),
      "Bob's own link after Alice's flow was refused"
    ).toEqual(bobsLink);
  });
});

// SLOW(>=2s): Bob starts a link and hands GitHub's authorization address to Alice, who authorizes her own account.
test("a shared authorization address links no other browser's account", async ({ page }) => {
  const alice = githubUsers.alice;
  const bob = githubUsers.bob;
  const { commit, repo } = await seedPrivateSource([alice, bob], [alice, bob]);
  await projectNaming(repo);

  await test.step("a link start is a same-origin POST", async () => {
    const authorizations = (await fakeGithubOAuth()).counts.authorize ?? 0;
    const crossSite = await page.context().request.post(`${dispatchOrigin()}/auth/github/start`, {
      headers: { Origin: "https://elsewhere.example" },
      maxRedirects: 0,
    });
    expect(crossSite.status(), "a cross-site POST /auth/github/start").toBe(403);
    const unguarded = await page
      .context()
      .request.get(`${dispatchOrigin()}/auth/github/start`, { maxRedirects: 0 });
    expect(unguarded.headers().location ?? "", "GET /auth/github/start").not.toContain(
      "/login/oauth/authorize"
    );
    expect(unguarded.status(), "GET /auth/github/start").toBeLessThan(500);
    expect((await fakeGithubOAuth()).counts.authorize ?? 0, "authorizations either started").toBe(
      authorizations
    );
  });

  const bobBrowser = await verifiedBrowser(page, verifiedPeople.bob);
  try {
    const bobPage = await bobBrowser.newPage();
    const authorizeRequested = bobPage.waitForRequest(
      (request) =>
        request.method() === "GET" && new URL(request.url()).pathname === "/login/oauth/authorize"
    );
    await startLink(bobPage, bob.login);
    const shared = (await authorizeRequested).url();
    const exchanges = (await fakeGithubOAuth()).counts.token_code ?? 0;

    // Alice, signed in to GitHub as herself, opens Bob's authorization address and authorizes her
    // own account. The callback relays in her browser, which holds no flow cookie of Bob's and is
    // not Bob: her completion is refused before any code is exchanged.
    await signInToFakeGithub(page.context(), alice.login);
    await page.goto(shared);
    await expect(consentPage(page)).toBeVisible();
    await expect(page.locator("[data-github-login]")).toHaveText(alice.login);
    const aliceResult = await authorizeAndComplete(page);
    expect(aliceResult.stage, "the callback exchanged nothing and relayed").toBe("completion");
    await expectRefusedCallback(aliceResult, "Alice's browser completing Bob's flow");

    // Bob, who holds the flow cookie, tries to finish: the code is in Alice's browser alone, and
    // his completion without it links nothing.
    const relay = new URL(aliceResult.relay?.url ?? "about:blank");
    const fragment = new URLSearchParams(relay.hash.slice(1));
    fragment.delete("code");
    relay.hash = fragment.toString();
    const bobTry = await settleRelay(bobPage, relay.href);
    expect(bobTry.status, "Bob's completion without the code").toBeGreaterThanOrEqual(400);
    expect(bobTry.status, "Bob's completion without the code").toBeLessThan(500);

    expect(
      (await fakeGithubOAuth()).counts.token_code ?? 0,
      "codes exchanged for the shared flow"
    ).toBe(exchanges);
    await expectUnlinked(page.context());
    await expectUnlinked(bobBrowser);
    expect(await privateLines(bobBrowser, repo, commit), "Bob's lines").toEqual([null, null]);
  } finally {
    await bobBrowser.close();
  }
});

/** The signed-IAP pair's people: Alice's Google account, another account the Workspace gave her
 *  address, and Bob, in the claim shapes of testdata/identity/iap-assertion.*.runtime-verified.json. */
const iapPeople = {
  alice: {
    email: "A.Person@example.com",
    hd: "example.com",
    sub: "accounts.google.com:118000000000000000001",
  },
  aliceReassigned: {
    email: "A.Person@example.com",
    hd: "example.com",
    sub: "accounts.google.com:118000000000000000002",
  },
  bob: {
    email: "B.Person@example.com",
    hd: "example.com",
    sub: "accounts.google.com:118000000000000000003",
  },
} as const;

const iapTest = test.extend<{ iapPair: IapPair }>({
  // biome-ignore lint/correctness/noEmptyPattern: the pair takes no other fixture.
  iapPair: async ({}, use) => {
    const pair = await startIapPair();
    try {
      await pair.setPeople(iapPeople);
      await use(pair);
    } finally {
      await pair.stop();
    }
  },
});

/** A browser IAP signs in as `id` on the pair. */
async function iapBrowser(
  page: Page,
  pair: IapPair,
  id: keyof typeof iapPeople
): Promise<BrowserContext> {
  const context = await page.context().browser()?.newContext({ baseURL: pair.origin });
  if (context === undefined) throw new Error("no browser for the IAP pair");
  await pair.signInAs(context, id);
  return context;
}

/** Creates VAULT on `origin` as `browser`'s person, naming `repo`. */
async function iapProjectNaming(
  browser: BrowserContext,
  origin: string,
  repo: string
): Promise<void> {
  const create = await browser.request.post(`${origin}/api/v1/projects`, {
    data: { key: "VAULT", name: "Vault" },
    headers: { Origin: origin },
  });
  expect(create.status(), "a project on the IAP pair").toBe(201);
  const named = await browser.request.put(`${origin}/api/v1/projects/VAULT/default-repository`, {
    data: { repo },
    headers: { Origin: origin },
  });
  expect(named.status(), "the project names the private repository").toBeLessThan(300);
}

iapTest.describe("signed IAP", () => {
  // Two boots of the pair's processes beside the row's own work.
  iapTest.slow();

  // SLOW(>=2s): starts the signed-IAP pair, links and unlinks Alice there.
  iapTest("connect and disconnect do not replace Dispatch sign-in", async ({ page, iapPair }) => {
    const alice = githubUsers.alice;
    const { commit, repo } = await seedPrivateSource([alice], [alice], iapPair.origin);
    const browser = await iapBrowser(page, iapPair, "alice");
    try {
      await iapProjectNaming(browser, iapPair.origin, repo);
      const settings = await browser.newPage();
      await linkThroughSettings(settings, alice, { origin: iapPair.origin });
      await expectLinked(browser, alice, { origin: iapPair.origin });
      const whoami = await browser.request.get(`${iapPair.origin}/auth/whoami`);
      expect((await whoami.json()) as { login: string }).toMatchObject({
        login: "a.person@example.com",
      });
      expect(
        await privateLines(browser, repo, commit, iapPair.origin),
        "Alice's private lines on the IAP pair"
      ).toEqual([wanted, wanted]);
      await githubAction(settings, "Disconnect GitHub").click();
      await expect(githubAction(settings, "Connect GitHub")).toBeVisible();
      await expectUnlinked(browser, { origin: iapPair.origin });
      expect((await browser.request.get(`${iapPair.origin}/auth/whoami`)).status()).toBe(200);
    } finally {
      await browser.close();
    }
  });

  // SLOW(>=2s): starts the signed-IAP pair, links Alice and warms her proof, then reads as another account of her address.
  iapTest(
    "same email with another provider subject inherits no link",
    async ({ page, iapPair }) => {
      const alice = githubUsers.alice;
      const { commit, repo } = await seedPrivateSource([alice], [alice], iapPair.origin);
      const browser = await iapBrowser(page, iapPair, "alice");
      const reassigned = await iapBrowser(page, iapPair, "aliceReassigned");
      try {
        await iapProjectNaming(browser, iapPair.origin, repo);
        const settings = await browser.newPage();
        await linkThroughSettings(settings, alice, { origin: iapPair.origin });
        await expectLinked(browser, alice, { origin: iapPair.origin });
        // Alice's proof and the private bytes are warm on both IAP processes first.
        expect(
          await privateLines(browser, repo, commit, iapPair.origin),
          "Alice's warm private lines"
        ).toEqual([wanted, wanted]);
        const since = (await fakeGithubOAuth()).user_reads.length;
        await expectUnlinked(reassigned, { origin: iapPair.origin });
        expect(
          await privateLines(reassigned, repo, commit, iapPair.origin),
          "the other account's lines"
        ).toEqual([null, null]);
        expect(
          await userReadsSince(alice.login, since),
          "requests made with Alice's token for the other account"
        ).toEqual([]);
        const other = await reassigned.newPage();
        await other.goto(`${iapPair.origin}/settings`);
        await expect(githubAction(other, "Connect GitHub")).toBeVisible();
      } finally {
        await browser.close();
        await reassigned.close();
      }
    }
  );

  // SLOW(>=2s): starts the signed-IAP pair and holds two of Alice's callbacks there, opening one in Bob's browser and one in hers.
  iapTest(
    "cross-site Strict-cookie callback completes only as its initiating person",
    async ({ page, iapPair }) => {
      const alice = githubUsers.alice;
      const bob = githubUsers.bob;
      const origin = iapPair.origin;
      const registered = registeredCallback(origin);
      const { repo } = await seedPrivateSource([alice, bob], [alice, bob], origin);
      const aliceBrowser = await iapBrowser(page, iapPair, "alice");
      const bobBrowser = await iapBrowser(page, iapPair, "bob");
      try {
        await iapProjectNaming(aliceBrowser, origin, repo);
        const alicePage = await aliceBrowser.newPage();
        const callbacks: { cookie: string; url: string }[] = [];
        alicePage.on("request", async (request) => {
          if (new URL(request.url()).pathname === "/auth/github/callback") {
            callbacks.push({
              cookie: (await request.allHeaders()).cookie ?? "",
              url: request.url(),
            });
          }
        });
        await startLink(alicePage, alice.login, { origin });
        const forBob = await holdCallback(alicePage, registered);
        await startLink(alicePage, alice.login, { origin });
        const forAlice = await holdCallback(alicePage, registered);
        // IAP signs each request afresh and Dispatch sets no session cookie under it, so the
        // Strict cookie GitHub's cross-site navigation leaves home is the flow cookie the start
        // set below /auth/github, the callback's path included. The listener reads each
        // callback's cookies after its route already held it, so wait for both.
        await expect
          .poll(() => callbacks.length, "the held callbacks whose cookies were read")
          .toBe(2);
        for (const held of callbacks) {
          expect(held.cookie, "the cookies of the cross-site callback").not.toMatch(
            /(?:^|;\s*)dispatch_github_link=/
          );
        }

        // Bob's IAP browser opening Alice's callback links nobody: state is no permission for his
        // browser, and the completion, waited for to its answer, is refused before any code is
        // exchanged.
        const bobPage = await bobBrowser.newPage();
        const opened = await settleCallback(bobPage, () => bobPage.goto(forBob));
        await expectRefusedCallback(opened, "Bob's browser opening Alice's callback");
        await expectUnlinked(bobBrowser, { origin });
        await expectUnlinked(aliceBrowser, { origin });

        // Alice's own browser completes her other callback, same-origin, with the flow cookie the
        // cross-site callback went without.
        const completed = await settleCallback(alicePage, () => alicePage.goto(forAlice));
        expectRelayedCompletion(completed, origin);
        expect(completed.status, "the same-origin completion's answer").toBeLessThan(400);
        expect(completed.completion?.cookie ?? "", "the same-origin completion's cookies").toMatch(
          /(?:^|;\s*)dispatch_github_link=/
        );
        await expectLinked(aliceBrowser, alice, { origin });
      } finally {
        await aliceBrowser.close();
        await bobBrowser.close();
      }
    }
  );

  // SLOW(>=2s): starts the signed-IAP pair and five links there, each ended by a wrong state, expiry, replay, the end of the IAP sign-in or a switch.
  iapTest(
    "wrong expired replayed or switched-person completion is refused",
    async ({ page, iapPair }) => {
      const alice = githubUsers.alice;
      const bob = githubUsers.bob;
      const origin = iapPair.origin;
      const registered = registeredCallback(origin);
      const { repo } = await seedPrivateSource([alice, bob], [alice, bob], origin);
      const browser = await iapBrowser(page, iapPair, "alice");
      try {
        await iapProjectNaming(browser, origin, repo);
        const alicePage = await browser.newPage();
        const open = (url: string) => settleCallback(alicePage, () => alicePage.goto(url));

        await iapTest.step("a wrong state", async () => {
          await startLink(alicePage, alice.login, { origin });
          const held = new URL(await holdCallback(alicePage, registered));
          held.searchParams.set("state", `${held.searchParams.get("state") ?? ""}x`);
          await expectRefusedCallback(await open(held.href), "a wrong state");
          await expectUnlinked(browser, { origin });
        });

        await iapTest.step("an expired state", async () => {
          await startLink(alicePage, alice.login, { origin });
          const held = await holdCallback(alicePage, registered);
          // Past the ten-minute pending-flow bound, by the database's clock, of the flow Alice
          // started, named by her Dispatch login: the email IAP signs, lowercased.
          const person = iapPeople.alice.email.toLowerCase();
          await ageGithubState({ ageMs: minutes(11), kind: "pending_link", person }, origin);
          await expectRefusedCallback(await open(held), "an expired state");
          await expectUnlinked(browser, { origin });
        });

        await iapTest.step("a replayed callback", async () => {
          await startLink(alicePage, alice.login, { origin });
          const held = await holdCallback(alicePage, registered);
          const first = await open(held);
          expectRelayedCompletion(first, origin);
          expect(first.status, "the first completion's answer").toBeLessThan(400);
          const linked = await expectLinked(browser, alice, { origin });
          await expectRefusedCallback(await open(held), "the replayed callback");
          expect(await githubAccount(browser, { origin }), "the link after the replay").toEqual(
            linked
          );
          await alicePage.goto(`${origin}/settings`);
          await githubAction(alicePage, "Disconnect GitHub").click();
          await expect(githubAction(alicePage, "Connect GitHub")).toBeVisible();
        });

        // Dispatch keeps no session under IAP: the proxy signs each request's person afresh, and
        // the flow names no session generation (routes/github_link.go, `sourceGeneration`). So a
        // Dispatch sign-out (POST /auth/logout) ends nothing the completion reads, and the cookie
        // rows' sign-out step is not repeated; the sign-in here ends when IAP stops signing the
        // browser in, which the proxy does once the browser drops its person cookie
        // (e2e/iap-pair.ts, `signInAs`).
        await iapTest.step("an IAP sign-in ended before the callback", async () => {
          await startLink(alicePage, alice.login, { origin });
          const held = await holdCallback(alicePage, registered);
          await browser.clearCookies({ name: "iap_e2e_person" });
          await expectRefusedCallback(await open(held), "a callback after IAP signed Alice out");
          await iapPair.signInAs(browser, "alice");
          await expectUnlinked(browser, { origin });
        });

        await iapTest.step("a switch to another person before the callback", async () => {
          // Only the person IAP signs in changes hands: the flow cookies the start set stay in the
          // browser, so the refusal is the completion's comparison of the person, not a missing
          // flow.
          const { flow, held } = await startHeldFlow(alicePage, alice.login, origin, registered);
          await iapPair.signInAs(browser, "bob");
          await expectFlowKept(browser, origin, flow);
          const whoami = await browser.request.get(`${origin}/auth/whoami`);
          expect(
            ((await whoami.json()) as { login: string }).login,
            "the browser's person after the switch"
          ).toBe(iapPeople.bob.email.toLowerCase());
          await expectRefusedCallback(await open(held), "Alice's flow completed by Bob");
          await expectUnlinked(browser, { origin });
          const aliceAgain = await iapBrowser(page, iapPair, "alice");
          try {
            await expectUnlinked(aliceAgain, { origin });
          } finally {
            await aliceAgain.close();
          }
        });
      } finally {
        await browser.close();
      }
    }
  );

  // SLOW(>=2s): starts the signed-IAP pair; Bob shares an authorization address that Alice authorizes there.
  iapTest(
    "a shared authorization address links no other browser's account",
    async ({ page, iapPair }) => {
      const alice = githubUsers.alice;
      const bob = githubUsers.bob;
      await seedPrivateSource([alice, bob], [alice, bob], iapPair.origin);
      const aliceBrowser = await iapBrowser(page, iapPair, "alice");
      const bobBrowser = await iapBrowser(page, iapPair, "bob");
      try {
        const authorizations = (await fakeGithubOAuth()).counts.authorize ?? 0;
        const crossSite = await aliceBrowser.request.post(`${iapPair.origin}/auth/github/start`, {
          headers: { Origin: "https://elsewhere.example" },
          maxRedirects: 0,
        });
        expect(crossSite.status(), "a cross-site POST /auth/github/start under IAP").toBe(403);
        expect(
          (await fakeGithubOAuth()).counts.authorize ?? 0,
          "authorizations the cross-site start began"
        ).toBe(authorizations);

        const bobPage = await bobBrowser.newPage();
        const authorizeRequested = bobPage.waitForRequest(
          (request) =>
            request.method() === "GET" &&
            new URL(request.url()).pathname === "/login/oauth/authorize"
        );
        await startLink(bobPage, bob.login, { origin: iapPair.origin });
        const shared = (await authorizeRequested).url();
        const exchanges = (await fakeGithubOAuth()).counts.token_code ?? 0;

        const alicePage = await aliceBrowser.newPage();
        await signInToFakeGithub(aliceBrowser, alice.login);
        await alicePage.goto(shared);
        await expect(alicePage.locator("[data-github-login]")).toHaveText(alice.login);
        const aliceResult = await authorizeAndComplete(alicePage);
        expect(aliceResult.stage, "the callback exchanged nothing and relayed").toBe("completion");
        await expectRefusedCallback(aliceResult, "Alice's IAP browser completing Bob's flow");

        const relay = new URL(aliceResult.relay?.url ?? "about:blank");
        const fragment = new URLSearchParams(relay.hash.slice(1));
        fragment.delete("code");
        relay.hash = fragment.toString();
        const bobTry = await settleRelay(bobPage, relay.href);
        expect(bobTry.status, "Bob's IAP completion without the code").toBeGreaterThanOrEqual(400);
        expect(bobTry.status, "Bob's IAP completion without the code").toBeLessThan(500);
        expect(
          (await fakeGithubOAuth()).counts.token_code ?? 0,
          "codes exchanged for the shared flow"
        ).toBe(exchanges);
        await expectUnlinked(aliceBrowser, { origin: iapPair.origin });
        await expectUnlinked(bobBrowser, { origin: iapPair.origin });
      } finally {
        await aliceBrowser.close();
        await bobBrowser.close();
      }
    }
  );

  // SLOW(>=2s): starts the signed-IAP pair, sends forged assertions around its proxy, then connects through it.
  iapTest(
    "forged or wrong IAP assertions and unsigned headers cannot link",
    async ({ page, playwright, iapPair }) => {
      await seedPrivateSource([githubUsers.alice], [githubUsers.alice], iapPair.origin);
      const direct = await playwright.request.newContext();
      try {
        const cases: Record<string, Record<string, string>> = {
          "no assertion": {},
          "unsigned IAP headers": {
            "X-Goog-Authenticated-User-Email": `accounts.google.com:${iapPeople.alice.email}`,
            "X-Goog-Authenticated-User-Id": iapPeople.alice.sub,
          },
        };
        for (const forgery of ["issuer", "audience", "expired", "signature"] as const) {
          cases[`a ${forgery} forgery`] = {
            "X-Goog-IAP-JWT-Assertion": await iapPair.mint("alice", forgery),
          };
        }
        for (const [what, headers] of Object.entries(cases)) {
          for (const process of ["a", "b"] as const) {
            const origin = iapPair.processes[process];
            const whoami = await direct.get(`${origin}/auth/whoami`, {
              headers: { ...headers, ...pinnedTo(process) },
            });
            expect(whoami.status(), `${what} at IAP Dispatch ${process}: /auth/whoami`).toBe(401);
            for (const version of [1, 2]) {
              const status = await direct.get(`${origin}/api/v${version}/me/github-account`, {
                headers,
              });
              expect(
                status.status(),
                `${what} at IAP Dispatch ${process}: /api/v${version}/me/github-account`
              ).toBe(401);
            }
            // The canonical origin, the one the pair's proxy serves, so the origin guard lets the
            // start through and the refusal is the assertion's.
            const start = await direct.post(`${origin}/auth/github/start`, {
              headers: { ...headers, Origin: iapPair.origin },
              maxRedirects: 0,
            });
            expect(
              start.headers().location ?? "",
              `${what}: POST /auth/github/start`
            ).not.toContain("/login/oauth/authorize");
            expect(start.status(), `${what}: POST /auth/github/start`).toBe(401);
          }
        }
        // The genuine assertion, sent the same way, is a person: the refusals above are the forgeries'.
        const genuine = { "X-Goog-IAP-JWT-Assertion": await iapPair.mint("alice") };
        const accepted = await direct.get(`${iapPair.processes.a}/api/v1/me/github-account`, {
          headers: genuine,
        });
        expect(accepted.status(), "the genuine assertion at the account status").toBe(200);
        const started = await direct.post(`${iapPair.processes.a}/auth/github/start`, {
          headers: { ...genuine, Origin: iapPair.origin },
          maxRedirects: 0,
        });
        expect(started.headers().location ?? "", "the genuine assertion's link start").toContain(
          "/login/oauth/authorize"
        );
        // And a person's own Connect, through the pair's proxy, reaches GitHub's consent page.
        const browser = await iapBrowser(page, iapPair, "alice");
        try {
          await startLink(await browser.newPage(), githubUsers.alice.login, {
            origin: iapPair.origin,
          });
        } finally {
          await browser.close();
        }
      } finally {
        await direct.dispose();
      }
    }
  );
});

// SLOW(>=2s): links a person under the dev OIDC issuer, then starts the signed-IAP pair over the same database.
test("an existing link is not inherited by another issuer's same email and subject", async ({
  page,
}) => {
  // The pair's boot beside the row's own work.
  test.slow();
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  const twin = await verifiedBrowser(page, verifiedPeople.iapTwin);
  try {
    // The OIDC person links and warms the proof, in the stack's database.
    const create = await twin.request.post(`${dispatchOrigin()}/api/v1/projects`, {
      data: { key: "VAULT", name: "Vault" },
      headers: { Origin: dispatchOrigin() },
    });
    expect(create.status(), "the OIDC person's project").toBe(201);
    const named = await twin.request.put(
      `${dispatchOrigin()}/api/v1/projects/VAULT/default-repository`,
      {
        data: { repo },
        headers: { Origin: dispatchOrigin() },
      }
    );
    expect(named.status(), "the project names the private repository").toBeLessThan(300);
    const settings = await twin.newPage();
    await linkThroughSettings(settings, alice);
    await expectLinked(twin, alice);
    expect(await privateLines(twin, repo, commit), "the OIDC person's warm private lines").toEqual([
      wanted,
      wanted,
    ]);
  } finally {
    await twin.close();
  }

  // The same email and subject, verified by IAP's issuer, on processes over the same database and
  // under the same signing key: another provider's claims, which inherit neither the connection
  // nor its proof.
  const pair = await startIapPair({ database: "stack" });
  try {
    await pair.setPeople({ alice: iapPeople.alice });
    expect(iapPeople.alice.sub).toBe(verifiedPeople.iapTwin.subject);
    expect(iapPeople.alice.email.toLowerCase()).toBe(verifiedPeople.iapTwin.email);
    const browser = await iapBrowser(page, pair, "alice");
    try {
      const since = (await fakeGithubOAuth()).user_reads.length;
      await expectUnlinked(browser, { origin: pair.origin });
      expect(
        await privateLines(browser, repo, commit, pair.origin),
        "the IAP person's lines"
      ).toEqual([null, null]);
      expect(
        await userReadsSince(alice.login, since),
        "requests made with the OIDC person's token"
      ).toEqual([]);
      const other = await browser.newPage();
      await other.goto(`${pair.origin}/settings`);
      await expect(githubAction(other, "Connect GitHub")).toBeVisible();
    } finally {
      await browser.close();
    }
  } finally {
    await pair.stop();
  }
});

// SLOW(>=2s): links alice, then starts and completes a second link through a direct form post while she is connected.
test("a relink over a connected account revokes the access token it replaces", async ({ page }) => {
  const alice = githubUsers.alice;
  const { commit, repo } = await seedPrivateSource([alice], [alice]);
  await projectNaming(repo);
  await linkThroughSettings(page, alice);
  await expectLinked(page.context(), alice);
  const live = (await fakeGithubOAuth()).access_tokens.filter(
    (token) => token.login === alice.login && !token.revoked
  );
  expect(live.length, "alice's live access tokens after her first link").toBe(1);
  const replaced = live[0]?.value ?? "";
  // Settings offers no Connect while she is connected, but a second tab or a direct form post
  // still reaches the start, and the relink takes the place of the connection.
  const [startAnswer] = await Promise.all([
    page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === "/auth/github/start" &&
        response.request().method() === "POST"
    ),
    page
      .evaluate(() => {
        const form = document.createElement("form");
        form.method = "POST";
        form.action = "/auth/github/start";
        document.body.append(form);
        form.submit();
      })
      .catch(() => undefined),
  ]);
  expect(startAnswer.status(), "the relink's start").toBeLessThan(400);
  await expect(consentPage(page)).toBeVisible();
  const result = await authorizeAndComplete(page);
  expectRelayedCompletion(result, dispatchOrigin());
  expect(result.status, "the relink's same-origin completion").toBeLessThan(400);
  const oauth = await fakeGithubOAuth();
  // The access token the relink replaced is revoked at GitHub, the new one alone stays live, and
  // the App's grant for the user is left as it is.
  const old = oauth.access_tokens.find((token) => token.value === replaced);
  expect(old?.revoked, "the access token the relink replaced, at GitHub").toBe(true);
  expect(
    oauth.access_tokens.filter((token) => token.login === alice.login && !token.revoked).length,
    "alice's live access tokens after the relink"
  ).toBe(1);
  expect(oauth.counts.revoke_grant, "the App's grant for the user left as it is").toBe(0);
  await expectLinked(page.context(), alice);
  expect(await privateLines(page.context(), repo, commit)).toEqual([wanted, wanted]);
});
