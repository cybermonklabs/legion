/** @stack real a personal token outlives its owner's sign-out, Dispatch holds it once the dev
 *  OIDC issuer, standing in for Google, refuses her, and it works again once she signs in again */
import type { Response } from "@playwright/test";

import { baseUrl } from "./api";
import { oidcSignIn } from "./harness-signin";
import { ageConfirmation, refuseRefresh } from "./refused-sign-in";
import { expect, test } from "./test";

/**
 * A personal token outlives the browser session it was made in, so a person who signed out and
 * then left Theorem would keep their agents' access while Google refuses their sign-in. Here,
 * under `DISPATCH_E2E_SIGNIN=oidc` (e2e/harness-signin.ts), both servers admit the Workspace
 * domain with the dev OIDC issuer standing in for Google, so the issuer's refusal of a person's
 * refresh is Google's refusal of a suspended or deleted account (e2e/refused-sign-in.ts).
 */

// The servers of DISPATCH_E2E_SIGNIN=oidc mount no dev sign-in route, so the default context's
// sign-in has nothing to mint at; the row signs in through the issuer in a context of its own.
test.use({ signedIn: false });

const hourMs = 3_600_000;

/** GET /api/v1/whoami with `token` and no cookie, through the round-robin proxy, so a read can
 *  reach either Dispatch process. An answer that is not JSON is kept as text, so a failure quotes
 *  whatever Dispatch said. */
async function whoamiWith(token: string): Promise<{ body: unknown; status: number }> {
  const answer = await fetch(new URL("/api/v1/whoami", baseUrl), {
    headers: { Authorization: `Bearer ${token}` },
  });
  const text = await answer.text();
  let body: unknown = text;
  try {
    body = JSON.parse(text);
  } catch {}
  return { body, status: answer.status };
}

// SLOW(>=2s): two sign-ins through the issuer, a token made in Settings, and a token check that
// asks the issuer to refresh.
test("a held personal token works again after its owner signs in", async ({ browser }) => {
  const context = await browser.newContext();
  const page = await context.newPage();
  const signIn = page.getByRole("link", { name: "Sign in with Google" });
  const inbox = page.getByRole("heading", { level: 1, name: "Inbox" });
  const isCallback = (response: Response) => new URL(response.url()).pathname === "/auth/callback";
  const works = { body: { owner: oidcSignIn.person }, status: 200 };

  await page.goto("/");
  const signedIn = page.waitForResponse(isCallback);
  await signIn.click();
  expect((await signedIn).status(), "/auth/callback of alice's sign-in").toBe(302);
  await expect(inbox).toBeVisible();

  await page.goto("/settings");
  await page.getByLabel("Token label").fill("Laptop agent");
  const minted = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === "/api/v1/me/agent-tokens"
  );
  await page.getByRole("button", { name: "New token" }).click();
  const mint = await minted;
  expect(mint.status(), "the mint of alice's token in Settings").toBe(201);
  const { token } = (await mint.json()) as { token: string };
  await expect(
    page.getByRole("status").filter({ hasText: "Copy this token now." }).locator("code").first()
  ).toHaveText(token);
  expect(await whoamiWith(token), "alice's token while she is signed in").toMatchObject(works);

  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(signIn).toBeVisible();
  expect(await whoamiWith(token), "alice's token after she signed out").toMatchObject(works);

  await refuseRefresh(oidcSignIn.person);
  await ageConfirmation(oidcSignIn.person, 2 * hourMs);
  expect(
    await whoamiWith(token),
    "alice's token once the issuer refused her refresh and her confirmation is two hours old"
  ).toMatchObject({
    body: { code: "MEMBERSHIP_HELD", error: expect.stringContaining("sign in to Dispatch again") },
    status: 401,
  });

  // The issuer serves the refresh token of the sign-in she completes after the refusal.
  const again = page.waitForResponse(isCallback);
  await signIn.click();
  expect((await again).status(), "/auth/callback of her sign-in after the refusal").toBe(302);
  await expect(page).toHaveURL(new URL("/settings", baseUrl).href);
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
  expect(await whoamiWith(token), "alice's token after she signed in again").toMatchObject(works);

  await context.close();
});
