import type { Browser, BrowserContext, BrowserContextOptions, Page } from "@playwright/test";

import { devSignInError, devSignInPath, reusableSessionCookie } from "./api";
import { harnessSignIn } from "./harness-signin";
import { measured } from "./measure";
import { scrollOperation } from "./review-routes";
import { verifiedPersonOf, verifiedSessionCookies } from "./verified-identity";

export async function signIn(context: BrowserContext, login: string): Promise<void> {
  await measured("sign-in", async () => {
    if (harnessSignIn === "oidc") {
      await context.addCookies(await verifiedSessionCookies(verifiedPersonOf(login)));
      return;
    }
    const reusable = reusableSessionCookie(login);
    if (reusable !== undefined) {
      await context.addCookies([await reusable]);
      return;
    }
    const response = await context.request.get(devSignInPath(login), { maxRedirects: 0 });
    if (response.status() !== 302) {
      throw devSignInError(login, response.status(), await response.text());
    }
  });
}

export async function asUser(
  browser: Browser,
  login: string,
  options: BrowserContextOptions = {}
): Promise<BrowserContext> {
  const context = await scrollOperation("new-context", () => browser.newContext(options));
  await scrollOperation("sign-in", () => signIn(context, login));
  return context;
}

export async function withAlice(
  browser: Browser,
  check: (page: Page) => Promise<void>
): Promise<void> {
  await scrollOperation("with-alice", async () => {
    const alice = await asUser(browser, "alice");
    let failed = false;
    let failure: unknown;
    try {
      await check(await scrollOperation("new-page", () => alice.newPage()));
    } catch (error) {
      failed = true;
      failure = error;
    }
    let closeFailure: unknown;
    try {
      await scrollOperation(failed ? "close-after-error" : "close", () => alice.close());
    } catch (error) {
      closeFailure = error;
    }
    if (failed) throw failure;
    if (closeFailure !== undefined) throw closeFailure;
  });
}

export async function asPlainHttpUser(browser: Browser, login: string): Promise<BrowserContext> {
  const context = await browser.newContext();
  const page = await context.newPage();
  const landed = await measured("sign-in", () => page.goto(devSignInPath(login)));
  const signInResponse = (await landed?.request().redirectedFrom()?.response()) ?? landed;
  if (signInResponse?.status() !== 302) {
    throw devSignInError(
      login,
      signInResponse?.status() ?? 0,
      signInResponse ? await signInResponse.text() : ""
    );
  }
  await page.close();
  return context;
}
