import type { Browser, BrowserContext, BrowserContextOptions, Page } from "@playwright/test";

import { devSignInError, devSignInPath, reusableSessionCookie } from "./api";
import { harnessSignIn } from "./harness-signin";
import { measured } from "./measure";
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
  const context = await browser.newContext(options);
  await plantLine615(context);
  await signIn(context, login);
  return context;
}

async function plantLine615(context: BrowserContext): Promise<void> {
  const fault = process.env.LINE615_FAULT ?? "";
  if (fault === "slow" || fault === "both" || fault === "blank" || fault === "stuck") {
    await context.addInitScript((planted) => {
      const real = window.setTimeout.bind(window);
      const slow = (handler: TimerHandler, delay?: number, ...rest: unknown[]): number =>
        real(
          handler,
          (delay ?? 0) === 0 && document.querySelector("[data-markdown-pending]") !== null
            ? planted === "blank" || (planted === "stuck" && window.__heavyStreamFirstFrame !== undefined)
              ? 2_000_000_000
              : planted === "stuck"
                ? delay
                : 1_500
            : delay,
          ...rest
        );
      window.setTimeout = slow as typeof window.setTimeout;
    }, fault);
  }
  if (fault.startsWith("held")) {
    await context.route("**/stream/_test/publish", async (route) => {
      await new Promise((resolve) => setTimeout(resolve, 500));
      await route.continue();
    });
  }
  if (fault === "refused") {
    await context.route("**/stream/_test/publish", (route) => route.fulfill({ status: 503 }));
  }
  if (fault === "late" || fault === "both" || fault === "never") {
    await context.routeWebSocket(
      (url) => url.pathname === "/ws/live",
      async (route) => {
        await new Promise((resolve) => fault === "never" || setTimeout(resolve, 32_000));
        const server = route.connectToServer();
        server.onClose(() => route.close());
      }
    );
  }
}

export async function withAlice(
  browser: Browser,
  check: (page: Page) => Promise<void>
): Promise<void> {
  const alice = await asUser(browser, "alice");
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
