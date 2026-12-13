/** @stack real the base web bundle must open every Inbox thread kind against the candidate server, including its live socket and authenticated reads. */
import { readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { baseUrl } from "./api";
import { apiPinCookie, binaryB, pagePinCookie } from "./harness-processes";
import { PRESS_KINDS } from "./inbox-open-press-seed";
import { inboxPane } from "./inbox-pane";
import { seedThreadParity } from "./inbox-thread-parity-seed";
import { openParityThread, writeParity } from "./inbox-thread-parity-snapshot";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { expect, test } from "./test";
import { signIn } from "./users";

const BASE = "d74020d5b382d8832dd4d0c84ea2475bffa7722f";

test.setTimeout(180_000);
test.use({ trace: "off" });
for (const kind of PRESS_KINDS) {
  // SLOW(>=2s): the historical bundle loads in an isolated context, reads one real seeded thread and opens its live subscriptions against A.
  test(`the base client opens ${kind} against the candidate server`, async ({ browser }, info) => {
    test.skip(
      binaryB === undefined,
      "only the old-client command of e2e/acceptance/README.md runs this, with the frozen base build"
    );
    if (binaryB === undefined) return;
    const commit = (await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim();
    expect(
      commit.startsWith(BASE),
      "B must be the frozen parity base, not another historical client"
    ).toBe(true);
    const context = await browser.newContext();
    try {
      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "b" },
        { name: apiPinCookie, url: baseUrl, value: "a" },
      ]);
      await signIn(context, "alice");
      const seed = await seedThreadParity(context, baseUrl);
      const page = await context.newPage();
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(error.message));
      const failedReads: string[] = [];
      page.on("response", (response) => {
        if (new URL(response.url()).pathname.startsWith("/api/") && response.status() >= 400)
          failedReads.push(`${response.status()} ${new URL(response.url()).pathname}`);
      });
      await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
      await page.goto("/?assignee=everyone");
      const surface = await openParityThread(page, seed, seed.threads[kind]);
      expect(surface.turns.length).toBeGreaterThan(0);
      await expect(inboxPane(page)).not.toContainText(/Could not load|Something went wrong/);
      await expect
        .poll(async () => {
          const sockets = (await (
            await fetch(new URL("/_proxy/sockets", baseUrl))
          ).json()) as ProxiedSocket[];
          return sockets.some(
            (socket) => socket.upstream === "a" && socket.path.startsWith("/ws/live")
          );
        })
        .toBe(true);
      const requests = (await (
        await fetch(new URL("/_proxy/requests", baseUrl))
      ).json()) as ProxiedRequest[];
      const pages = requests.filter(
        (request) => request.path.startsWith("/?") || request.path.startsWith("/assets/")
      );
      const api = requests.filter(
        (request) => request.path.startsWith("/api/") || request.path.startsWith("/auth")
      );
      expect(pages.length).toBeGreaterThan(0);
      expect(pages.every((request) => request.upstream === "b")).toBe(true);
      expect(api.length).toBeGreaterThan(0);
      expect(api.every((request) => request.upstream === "a")).toBe(true);
      expect(errors).toEqual([]);
      expect(failedReads).toEqual([]);
      await writeParity(info, [
        {
          key: `old-client/${kind}`,
          surface,
          evidence: { base: commit, api: "a", page: "b", errors, failedReads },
        },
      ]);
    } finally {
      await context.close();
    }
  });
}
