/** @stack real a sign-in started through the dev OIDC issuer on Dispatch A must complete on
 *  Dispatch B, so the sign-in in flight must travel with the browser between two server
 *  processes */
import type { Response } from "@playwright/test";

import { baseUrl } from "./api";
import { harnessPorts } from "./harness-ports";
import { type DispatchProcess, pinnedTo, processPinCookie } from "./harness-processes";
import { oidcSignIn } from "./harness-signin";
import { ageConfirmation, refuseRefresh } from "./refused-sign-in";
import type { ProxiedRequest } from "./round-robin-proxy";
import { expect, test } from "./test";
import { verifiedClaims } from "./verified-identity";

/**
 * A deployment runs Dispatch as several processes behind one load balancer, so the browser's
 * return from the issuer at `/auth/callback` may reach another process than the one that sent it
 * there from `/auth/start`. The sign-in in flight must therefore travel with the browser rather
 * than live in the memory of the process that started it, or the other process answers 400
 * "invalid or expired state". Here, under `DISPATCH_E2E_SIGNIN=oidc` (e2e/harness-signin.ts),
 * both processes sign people in through the dev OIDC issuer the harness runs, and the browser is
 * sent to Dispatch A for `/auth/start` and to Dispatch B for `/auth/callback`.
 *
 * The pin is the round-robin proxy's cookie, set twice with a path apiece: the browser sends the
 * cookie whose path matches each request, so `/auth/start` goes to A and `/auth/callback` to B
 * however the issuer's redirect chain runs, and the page it lands on goes wherever the proxy's
 * turn sends it. A route's header could pin only the navigation's first request, never a request
 * a redirect makes.
 */

/** The page the sign-in returns to, and what shows it rendered signed in: the shell renders a page
 *  only for a person whose `/auth/whoami` answered (AuthGate). */
const next = "/settings";

// One of the two sign-in specs of DISPATCH_E2E_SIGNIN=oidc, with
// e2e/refused-sign-in.multiprocess.e2e.ts, where the servers mount no dev sign-in route at all
// (e2e/harness-signin.ts), so the default context's sign-in has nothing to mint at. Each row
// opens its own context and signs in through the issuer, which is its whole subject.
test.use({ signedIn: false });

// The reset is the `test` this file imports (e2e/test.ts); the proxy's own log is not in the
// database, so it is cleared here.
test.beforeEach(async () => {
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "the round-robin proxy's log reset").toBe(204);
});

test("a sign-in started on Dispatch A completes on Dispatch B", async ({ browser }) => {
  const { hostname } = new URL(baseUrl);
  const context = await browser.newContext();
  await context.addCookies([
    { domain: hostname, name: processPinCookie, path: "/auth/start", value: "a" },
    { domain: hostname, name: processPinCookie, path: "/auth/callback", value: "b" },
  ]);
  const page = await context.newPage();
  const callback = page.waitForResponse(
    (response) => new URL(response.url()).pathname === "/auth/callback"
  );

  await page.goto(`/auth/start?next=${encodeURIComponent(next)}`);

  const answered = await callback;
  // A redirect's body cannot be read; any other answer's body says why the sign-in stopped.
  const why = answered.status() === 302 ? "" : ` ${await answered.text()}`;
  expect(answered.status(), `/auth/callback answered ${answered.status()}${why}`).toBe(302);
  await expect(page).toHaveURL(new URL(next, baseUrl).href);
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();

  const served = (await (
    await fetch(new URL("/_proxy/requests", baseUrl))
  ).json()) as ProxiedRequest[];
  const [start, callbackServed] = ["/auth/start", "/auth/callback"].map((path) =>
    served
      .filter((request) => new URL(request.path, baseUrl).pathname === path)
      .map((request) => request.upstream)
  );
  expect(start, "the processes that answered /auth/start").toEqual(["a"]);
  expect(callbackServed, "the processes that answered /auth/callback").toEqual(["b"]);

  // The session cookie the callback set names the person on whichever process a request reaches.
  const whoami = async (target?: DispatchProcess) => {
    const response = await context.request.get("/auth/whoami", {
      headers: target === undefined ? {} : pinnedTo(target),
    });
    return { body: await response.json(), status: response.status() };
  };
  // Every answer carries the event log's head as a decimal id, the cursor a page's event feed
  // starts from (`AuthenticatedUser.event_head`). A two-process OIDC run also serves the
  // proxy's port at localhost (`e2e/run-server.sh`), so the answer names both origins, the
  // canonical one first; and the issuer's verified sign-in binds a browser principal, which the
  // answer names by its keyed hash, the same on both processes.
  const canonical = new URL(baseUrl);
  const signedIn = {
    body: {
      event_head: expect.stringMatching(/^\d+$/),
      kind: "user",
      login: oidcSignIn.person,
      origins: [canonical.origin, `${canonical.protocol}//localhost:${canonical.port}`],
      principal_key: expect.stringMatching(/^[0-9a-f]{64}$/),
    },
    status: 200,
  };
  const answers = [await whoami(), await whoami("a"), await whoami("b")];
  expect(answers[0], "GET /auth/whoami").toEqual(signedIn);
  expect(answers[1], "GET /auth/whoami pinned to Dispatch A").toEqual(signedIn);
  expect(answers[2], "GET /auth/whoami pinned to Dispatch B").toEqual(signedIn);
  expect(
    new Set(answers.map(({ body }) => body.principal_key)).size,
    "the principal key both processes answer"
  ).toBe(1);

  await context.close();
});

const hourMs = 3_600_000;

// SLOW(>=2s): three sign-ins through the issuer and three page loads, two of which ask the issuer
// to refresh.
test("the servers admit the Workspace domain, and a person the issuer refuses is signed out once her confirmation is two hours old, until she signs in again", async ({
  browser,
}) => {
  const context = await browser.newContext();
  const page = await context.newPage();
  const settings = page.getByRole("heading", { level: 1, name: "Settings" });
  const whoami = async () => (await context.request.get("/auth/whoami")).status();
  const isCallback = (response: Response) => new URL(response.url()).pathname === "/auth/callback";

  // A member of the group the issuer's person is a member of, at an address outside the domain:
  // a server that admits the group signs her in, and one that admits the domain refuses her.
  const outsider = { email: "mallory@other.example", subject: "e2e-subject-mallory-1" };
  const queued = await fetch(
    `http://127.0.0.1:${harnessPorts().signinIssuer.port}/_dev/sign-in-as`,
    {
      body: JSON.stringify(verifiedClaims(outsider)),
      headers: { "Content-Type": "application/json" },
      method: "POST",
    }
  );
  expect(queued.status, "queue the outsider's sign-in at the dev OIDC issuer").toBe(204);
  const refused = page.waitForResponse(isCallback);
  await page.goto("/auth/start");
  expect((await refused).status(), "/auth/callback of an address outside the domain").toBe(403);
  await expect(page.getByText(`${outsider.email} is not in the domain`)).toBeVisible();

  await page.goto(`/auth/start?next=${encodeURIComponent(next)}`);
  await expect(settings).toBeVisible();
  await refuseRefresh(oidcSignIn.person);
  // Dispatch asks the issuer about a person once an hour at most, so the refusal changes nothing
  // while her confirmation is fresh.
  await page.reload();
  await expect(settings).toBeVisible();
  expect(await whoami(), "GET /auth/whoami while her confirmation is fresh").toBe(200);

  await ageConfirmation(oidcSignIn.person, 2 * hourMs);
  await page.reload();
  const signIn = page.getByRole("link", { name: "Sign in with Google" });
  await expect(signIn).toBeVisible();
  expect(await whoami(), "GET /auth/whoami once the issuer refused her refresh").toBe(401);

  // The issuer serves the refresh token of the sign-in she completes after the refusal.
  const again = page.waitForResponse(isCallback);
  await signIn.click();
  expect((await again).status(), "/auth/callback of her sign-in after the refusal").toBe(302);
  // The page the sign-in lands on asks who she is too; it answers before her confirmation is aged,
  // so the one refresh that follows is the issuer's answer the next step reads.
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await ageConfirmation(oidcSignIn.person, 2 * hourMs);
  await page.goto(next);
  await expect(settings).toBeVisible();
  expect(await whoami(), "GET /auth/whoami once the issuer refreshed her later sign-in").toBe(200);

  await context.close();
});
