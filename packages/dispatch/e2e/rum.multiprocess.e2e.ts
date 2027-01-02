/** @stack real each Dispatch process serves the RUM settings it was started with and forwards the
 *  real SDK's batches to the intake they name, answering the page with the intake's receipt */
import type { DatadogRum } from "@datadog/browser-rum-slim";

import { baseUrl, dashboardOrigin } from "./api";
import { binaryB, dispatchProcesses, processPinCookie, servesThisTree } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import type { ProxiedRequest } from "./round-robin-proxy";
import { expect, test } from "./test";
import { signIn } from "./users";

const rumForwardPath = "/api/internal/rum/forward";

type RumWindow = Window & { DD_RUM?: DatadogRum };

test.skip(
  binaryB !== undefined || harnessSignIn !== "dev",
  "the harness gives the servers fixture RUM settings only under dev sign-in with both servers " +
    "this tree's (no DISPATCH_E2E_BINARY_B)"
);

test.beforeEach(async () => {
  const reset = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(reset.status, "the round-robin proxy's log reset").toBe(204);
});

for (const pageProcess of dispatchProcesses) {
  const name = `Dispatch ${pageProcess.toUpperCase()}`;

  test(`${name} forwards the Inbox's RUM view to the intake`, async ({ browser }) => {
    test.skip(
      !servesThisTree(pageProcess),
      `${name} serves a dashboard other than this tree's (DISPATCH_E2E_WEB_DIST_B), and this row ` +
        "tests this tree's page"
    );
    const context = await browser.newContext();
    await context.addCookies([{ name: processPinCookie, url: baseUrl, value: pageProcess }]);
    await signIn(context, "alice");
    const offOriginRum = new Set<string>();
    await context.route(
      (url) =>
        url.origin !== dashboardOrigin &&
        (url.pathname === rumForwardPath ||
          url.pathname.startsWith("/api/v2/rum") ||
          url.hostname.startsWith("browser-intake-")),
      (route) => {
        offOriginRum.add(new URL(route.request().url()).origin);
        return route.abort();
      }
    );
    const page = await context.newPage();
    const rumReplies = new Map<string, number>();
    page.on("response", (response) => {
      const url = new URL(response.url());
      if (
        url.origin === dashboardOrigin &&
        url.pathname === rumForwardPath &&
        response.request().method() === "POST"
      ) {
        rumReplies.set(`${url.pathname}${url.search}`, response.status());
      }
    });

    try {
      await page.goto("/");
      await expect(page.locator("#root")).not.toBeEmpty();
      await expect
        .poll(
          () => page.evaluate(() => (window as RumWindow).DD_RUM?.getInternalContext()?.view?.name),
          { message: "the real RUM SDK has started the Inbox view" }
        )
        .toBe("/");
      const direct = await page.evaluate(async () => {
        const response = await fetch("/api/v2/rum", { method: "POST" });
        return response.status;
      });
      expect(direct, "a browser cannot post directly to the fixture intake").toBe(403);
      await page.evaluate(() => {
        window.dispatchEvent(new PageTransitionEvent("pagehide"));
      });
      await expect
        .poll(() => [...rumReplies.values()], {
          message: "Dispatch's same-origin forward returned the local intake's Inbox view receipt",
        })
        .toContain(202);
      const log = await fetch(new URL("/_proxy/requests", baseUrl));
      expect(log.status).toBe(200);
      const forwarded = (await log.json()) as ProxiedRequest[];
      expect(
        forwarded.some(
          ({ method, path, upstream }) =>
            method === "POST" && upstream === pageProcess && rumReplies.get(path) === 202
        ),
        `${name} forwarded the Inbox view`
      ).toBe(true);
    } finally {
      await context.close();
    }
    expect([...offOriginRum], "the SDK did not try to send RUM off origin").toEqual([]);
  });
}
