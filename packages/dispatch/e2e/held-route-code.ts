import { expect, type Page, type Request, type Route } from "./test";

export const INBOX_CODE = "**/assets/inbox-surface-*.js";

export async function holdRouteCode(page: Page, pattern = INBOX_CODE, name = "Inbox") {
  const code = Promise.withResolvers<void>();
  const calls: Promise<void>[] = [];
  let request: Request | undefined;
  let continueFailure: { error: unknown } | undefined;
  const hold = (route: Route) => {
    request ??= route.request();
    const call = code.promise
      .then(() => route.continue())
      .catch((error: unknown) => {
        continueFailure ??= { error };
      });
    calls.push(call);
    return call;
  };
  async function release(): Promise<void> {
    code.resolve();
    await Promise.all(calls);
    await page.unrouteAll({ behavior: "wait" });
    if (continueFailure !== undefined) throw continueFailure.error;
  }

  await page.route(pattern, hold);
  return {
    async expectFallback() {
      await expect
        .poll(() => request !== undefined, { message: `${name} code was not held` })
        .toBe(true);
      await expect(
        page.getByTestId("main-content").locator('[aria-busy="true"]'),
        `the shell did not show its fallback while the ${name} code was held`
      ).toBeVisible();
    },
    async whileHeld(assertions: () => Promise<void>) {
      try {
        await assertions();
      } catch (error) {
        await release().catch(() => {});
        throw error;
      }
      await release();
    },
    async expectLoaded() {
      const response = await request?.response();
      expect(response?.ok(), `the released ${name} code did not respond`).toBe(true);
      expect(await response?.finished(), `the released ${name} response did not finish`).toBeNull();
      const url = request?.url();
      if (url === undefined) throw new Error(`${name} code was not held`);
      await page.evaluate(async (module) => {
        await import(module);
      }, url);
    },
  };
}
