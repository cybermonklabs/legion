import { baseUrl } from "../api";
import { processPinCookie } from "../harness-processes";
import type { Browser, BrowserContext } from "../test";
import { signIn } from "../users";

export async function headContext(browser: Browser, login = "alice"): Promise<BrowserContext> {
  const context = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
  await signIn(context, login);
  return context;
}
