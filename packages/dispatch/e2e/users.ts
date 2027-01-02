import type { Browser, BrowserContext, BrowserContextOptions, Page } from "@playwright/test";

import { devSignInError, devSignInPath, reusableSessionCookie } from "./api";
import {
  type ConversationChoice,
  keepTodaysConversation,
  rowsConversation,
} from "./conversation-option";
import { harnessSignIn } from "./harness-signin";
import { type IssuePageStart, keepTodaysIssuePage } from "./issue-page-option";
import { measured } from "./measure";
import { verifiedPersonOf, verifiedSessionCookies } from "./verified-identity";

export async function signIn(
  context: BrowserContext,
  login: string,
  {
    conversation = rowsConversation(),
    issuePage = "today",
  }: { conversation?: ConversationChoice; issuePage?: IssuePageStart } = {}
): Promise<void> {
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
  const storedAs = harnessSignIn === "oidc" ? verifiedPersonOf(login).email : login;
  if (conversation === "today") await keepTodaysConversation(context, storedAs);
  if (issuePage === "today") await keepTodaysIssuePage(context, storedAs);
}

export async function asUser(
  browser: Browser,
  login: string,
  options: BrowserContextOptions = {}
): Promise<BrowserContext> {
  const context = await browser.newContext(options);
  await signIn(context, login);
  return context;
}

export async function withAlice(
  browser: Browser,
  check: (page: Page) => Promise<void>,
  options?: BrowserContextOptions
): Promise<void> {
  const alice = await asUser(browser, "alice", options);
  let failed = false;
  let failure: unknown;
  try {
    await check(await alice.newPage());
  } catch (error) {
    failed = true;
    failure = error;
  }
  let closeFailure: unknown;
  try {
    await alice.close();
  } catch (error) {
    closeFailure = error;
  }
  if (failed) throw failure;
  if (closeFailure !== undefined) throw closeFailure;
}

export async function asPlainHttpUser(browser: Browser, login: string): Promise<BrowserContext> {
  const context = await browser.newContext();
  await keepTodaysConversation(context, login);
  await keepTodaysIssuePage(context, login);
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
