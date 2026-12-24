/** @stack real each Dispatch process serves the RUM settings it was started with and forwards the
 *  real SDK's batches to the intake they name, answering the page with the intake's receipt */
import type { DatadogRum } from "@datadog/browser-rum-slim";

import { baseUrl, dashboardOrigin } from "./api";
import { binaryB, dispatchProcesses, processPinCookie, servesThisTree } from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import type { ProxiedRequest } from "./round-robin-proxy";
import { expect, test } from "./test";
import { signIn } from "./users";

/**
 * Browser RUM on this tree's page, end to end. In a two-process run with dev sign-in whose
 * servers are both this tree's (no `DISPATCH_E2E_BINARY_B`), the harness gives both servers
 * fixture RUM settings that forward to the round-robin proxy's loopback `POST /api/v2/rum`
 * receiver, never Datadog (`rumInputs`, e2e/harness-listeners.ts, and e2e/run-server.sh). The
 * receiver answers a batch that holds the SDK's Inbox view 202, and any other batch 204.
 *
 * Each row opens the Inbox with every request of its context pinned to one process, waits for the
 * real SDK to start the Inbox view, triggers the SDK's page-exit flush while the page is still
 * open, and requires that the process that served the page answered the SDK's same-origin forward
 * (`/api/v2/rum/forward`) with the receiver's 202. A browser's own POST to the receiver is refused,
 * and the SDK sends nothing off origin. B's row runs only where B also serves this tree's page
 * (`servesThisTree`, e2e/harness-processes.ts): a `DISPATCH_E2E_WEB_DIST_B` of another build puts
 * that build's page on B.
 */

const rumForwardPath = "/api/v2/rum/forward";

/** The page's window, with the global the RUM SDK sets once it starts. */
type RumWindow = Window & { DD_RUM?: DatadogRum };

test.skip(
  binaryB !== undefined || harnessSignIn !== "dev",
  "the harness gives the servers fixture RUM settings only under dev sign-in with both servers " +
    "this tree's (no DISPATCH_E2E_BINARY_B)"
);

// The reset is the `test` this file imports (e2e/test.ts); the proxy's own log is not in the
// database, so it is cleared here.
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
        (url.pathname.startsWith("/api/v2/rum") || url.hostname.startsWith("browser-intake-")),
      (route) => {
        offOriginRum.add(new URL(route.request().url()).origin);
        return route.abort();
      }
    );
    const page = await context.newPage();
    /** The status of each forward the page sent, by its path and query. */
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
      // Trigger the SDK's own page-exit flush, keeping the page alive to read the forward's answer.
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
