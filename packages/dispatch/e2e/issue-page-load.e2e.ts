/** @stack real checks the decoded responses and drawn turns of an issue seeded in PostgreSQL. */
import { type LargeConversation, seedLargeConversation } from "./conversation-large-seed";
import { resetDatabase } from "./reset";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

let seed: LargeConversation;

test.use({
  // biome-ignore lint/correctness/noEmptyPattern: this suite seeds once before its row.
  freshDatabase: async ({}, use) => {
    await use(undefined);
  },
});

test.beforeAll(async () => {
  test.setTimeout(300_000);
  await resetDatabase();
  seed = await seedLargeConversation();
});

// SLOW(>=2s): waits for the first load's quiet window on the real stack.
test("Conversation reads one page of each thread type before scrolling", async ({ browser }) => {
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const held = Promise.withResolvers<void>();
    const olderSent = Promise.withResolvers<void>();
    const page = await context.newPage();
    const traffic = watchApiRequests(page);
    let recording = false;
    let socketBytes = 0;
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        if (recording) socketBytes += Buffer.byteLength(payload);
      });
    });
    const reads: Promise<{ path: string; bytes: number; startedAt: number }>[] = [];
    page.on("response", (response) => {
      if (!recording) return;
      const { pathname, search } = new URL(response.url());
      if (!pathname.startsWith("/api/") && !pathname.startsWith("/auth/")) return;
      const path = pathname + search;
      const startedAt = response.request().timing().startTime;
      reads.push(
        response.status() === 304 || (response.status() >= 300 && response.status() < 400)
          ? Promise.resolve({ path, startedAt, bytes: 0 })
          : response.body().then((body) => ({ path, startedAt, bytes: body.length }))
      );
    });
    const prefix = `/api/v1/issues/${encodeURIComponent(seed.key)}/`;
    await page.route(
      (url) =>
        (url.pathname === `${prefix}comments` || url.pathname === `${prefix}asks`) &&
        url.searchParams.has("before"),
      async (route) => {
        if (!recording) {
          olderSent.resolve();
          await held.promise;
        }
        await route.continue();
      }
    );
    await page.goto(`/issues/${seed.key}`);
    const tab = page.getByRole("tab", { name: "Conversation" });
    await expectQueriesSettled(page, traffic, () => expect(tab).toBeVisible());
    recording = true;
    const pressedAt = await tab.evaluate((element: HTMLElement) => {
      const at = performance.timeOrigin + performance.now();
      element.click();
      return at;
    });
    const turns = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
    await expectQueriesSettled(page, traffic, () => expect(turns.first()).toBeVisible());
    recording = false;
    const observed = await Promise.all(reads);
    const answers = observed.filter(({ startedAt }) => startedAt >= pressedAt);
    const threads = answers.filter(({ path }) => {
      if (!path.startsWith(prefix)) return false;
      const [route, query] = path.slice(prefix.length).split("?");
      const params = new URLSearchParams(query);
      return (
        (route === "comments" &&
          ["activity", "conversation"].includes(params.get("order") ?? "")) ||
        (route === "asks" && params.get("thread") === "1")
      );
    });
    const json = answers.reduce((total, read) => total + read.bytes, 0);
    const turnsDrawn = await turns.evaluateAll((cards) =>
      cards.map((card) => card.getAttribute("data-turn"))
    );
    const seededTurns = new Set([
      ...seed.roots.map((id) => `comment:${id}`),
      ...seed.asks.map((id) => `ask:${id}`),
      ...seed.messages.map((id) => `message:${id}`),
      ...seed.handoffs.map((id) => `handoff:${id}`),
    ]);
    console.log(
      `page-reads view=Conversation trigger=press width=1440 total=${json + socketBytes} json=${json} socket=${socketBytes} reads=${answers.length} threads=${threads.length} thread_bytes=${threads.reduce((n, read) => n + read.bytes, 0)} cards=${turnsDrawn.length}`
    );
    console.log(
      JSON.stringify({
        answers: answers.map(({ path, bytes }) => ({ path, bytes })),
        alreadyInFlight: observed
          .filter(({ startedAt }) => startedAt < pressedAt)
          .map(({ path, bytes }) => ({ path, bytes })),
      })
    );
    expect(turnsDrawn.length).toBeGreaterThan(0);
    expect(new Set(turnsDrawn).size).toBe(turnsDrawn.length);
    expect(turnsDrawn.every((id) => id !== null && seededTurns.has(id))).toBe(true);
    expect(
      threads
        .map(({ path }) => {
          const [route, query] = path.slice(prefix.length).split("?");
          return [route, new URLSearchParams(query).get("limit")];
        })
        .sort()
    ).toEqual([
      ["asks", "25"],
      ["comments", "25"],
    ]);
    expect(json + socketBytes).toBeLessThanOrEqual(625_000);

    try {
      await page.getByRole("button", { name: "Load older conversations" }).scrollIntoViewIfNeeded();
      await olderSent.promise;
      await expect
        .poll(() =>
          page.evaluate(() =>
            [...document.querySelectorAll("[data-turn-deferred]")].every((node) => {
              const box = node.getBoundingClientRect();
              return box.bottom <= 0 || box.top >= window.innerHeight;
            })
          )
        )
        .toBe(true);
      const original = await turns.nth(turnsDrawn.length - 1).elementHandle();
      if (original === null) throw new Error("the first page has no oldest turn");
      const before = await original.evaluate((node) => node.getBoundingClientRect().top);
      held.resolve();
      await expect.poll(async () => (await turns.count()) > turnsDrawn.length).toBe(true);
      const after = await original.evaluate((node) => ({
        connected: node.isConnected,
        top: node.getBoundingClientRect().top,
      }));
      expect(after.connected).toBe(true);
      expect(Math.abs(after.top - before)).toBeLessThanOrEqual(1);
      expect(
        await turns.evaluateAll(
          (cards, length) => cards.slice(0, length).map((card) => card.getAttribute("data-turn")),
          turnsDrawn.length
        )
      ).toEqual(turnsDrawn);
    } finally {
      held.resolve();
    }
  } finally {
    await context.close();
  }
});
