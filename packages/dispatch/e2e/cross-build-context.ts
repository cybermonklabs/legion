import { baseUrl } from "./api";
import { apiPinCookie, type DispatchProcess, pagePinCookie } from "./harness-processes";
import type { Browser, BrowserContext } from "./test";
import { signIn } from "./users";

export async function splitContext(
  browser: Browser,
  page: DispatchProcess,
  api: DispatchProcess
): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([
    { name: pagePinCookie, url: baseUrl, value: page },
    { name: apiPinCookie, url: baseUrl, value: api },
  ]);
  await signIn(context, "alice");
  return context;
}
