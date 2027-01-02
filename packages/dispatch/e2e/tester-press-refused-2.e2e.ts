/** @stack real every write is the server's; the case refuses one read from the moment the write goes out and lets every other request through. */
import { type DashboardSeed, READER, seedDashboard, type WaitingItem } from "./dashboard-seed";
import { drawEveryItem, itemOf, waitingOf } from "./dashboard-support";
import { expiredCredentialRequest, setPendingCredentialRequests } from "./fake-broker-helpers";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

type Watched = Window & { focusPlaces?: { at: number; place: string }[] };

const watchFocus = (page: Page) =>
  page.evaluate(() => {
    const places: { at: number; place: string }[] = [];
    (window as Watched).focusPlaces = places;
    const look = () => {
      const own = document.activeElement;
      const place =
        own === null || own === document.body
          ? "BODY"
          : `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 34)}`;
      if (places.at(-1)?.place !== place) places.push({ at: Math.round(performance.now()), place });
      requestAnimationFrame(look);
    };
    look();
  });

const placesOf = (page: Page) =>
  page.evaluate(() => {
    const places = (window as Watched).focusPlaces ?? [];
    const end = Math.round(performance.now());
    return places.map(({ at, place }, index) => ({
      lasted: (places[index + 1]?.at ?? end) - at,
      place,
    }));
  });

const said = (page: Page) =>
  page.evaluate(() =>
    document.body.innerText
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => /Could(?:n't|n’t| not) /u.test(line))
  );

interface Pressed {
  readonly control: (page: Page, seed: DashboardSeed) => Locator;
  readonly name: string;
  readonly path: (seed: DashboardSeed) => string;
  readonly prepare?: (page: Page, seed: DashboardSeed) => Promise<void>;
  readonly reads: RegExp;
}

const first = (seed: DashboardSeed): WaitingItem => ({
  id: seed.decisions.first.node,
  kind: "decision",
});
const inWords = (seed: DashboardSeed): WaitingItem => ({ id: seed.asks.inWords, kind: "question" });
const thread = (seed: DashboardSeed): WaitingItem => ({
  id: seed.threads.comment,
  kind: "thread",
});
const item = (page: Page, one: WaitingItem) => itemOf(waitingOf(page.locator("main").first()), one);
const dashboard = (seed: DashboardSeed) => `/issues/${seed.key}/dashboard`;
const ASKS = /\/issues\/[^/]+\/asks$/u;
const DECISIONS = /\/issues\/[^/]+\/decisions$/u;
const REPLIES = /\/me\/replies$/u;

const ACTS: readonly Pressed[] = [
  {
    control: (page, seed) =>
      item(page, inWords(seed)).getByRole("button", { exact: true, name: "Answer" }),
    name: "Answer on the Dashboard, the questions refused",
    path: dashboard,
    prepare: async (page, seed) => {
      const field = item(page, inWords(seed)).locator("[data-ask-answer]");
      await field.focus();
      await field.pressSequentially("Nothing waits on you.");
    },
    reads: ASKS,
  },
  {
    control: (page, seed) =>
      item(page, first(seed))
        .locator("[data-decision-card]")
        .getByRole("button", { exact: true, name: "Keep" }),
    name: "Keep on the Dashboard, the decisions refused",
    path: dashboard,
    reads: DECISIONS,
  },
  {
    control: (page, seed) =>
      item(page, thread(seed)).getByRole("button", { exact: true, name: "Send" }),
    name: "Send of a reply on the Dashboard, the reader's replies refused",
    path: dashboard,
    prepare: async (page, seed) =>
      item(page, thread(seed)).getByRole("textbox", { name: "Reply" }).fill("Thank you."),
    reads: REPLIES,
  },
];

const OUTLINE_ACTS: readonly Pressed[] = [
  {
    control: (page) =>
      page.locator("main").getByRole("button", { exact: true, name: "Keep" }).first(),
    name: "Keep in the Decisions view, the decisions refused",
    path: (seed) => `/issues/${seed.key}/decisions`,
    reads: DECISIONS,
  },
];

const INBOX_ACTS: readonly Pressed[] = [
  {
    control: (page) => page.getByRole("button", { name: /^Dismiss expired secret request/u }),
    name: "Dismiss of a credential request, the list refused",
    path: () => "/",
    reads: /\/api\/v1\/credential-requests$/u,
  },
];

const ROWS: readonly (readonly ["new" | "old" | "Inbox", Pressed])[] = [
  ...ACTS.map((act) => ["new", act] as const),
  ...ACTS.map((act) => ["old", act] as const),
  ...OUTLINE_ACTS.map((act) => ["new", act] as const),
  ...INBOX_ACTS.map((act) => ["Inbox", act] as const),
];

// SLOW(>=2s): the whole Dashboard seed, then one press whose read is refused.
for (const [where, act] of ROWS)
  for (const status of [403, 410] as const)
    test(`own press refused 2: ${where}: ${act.name} with ${status}: the focus lands on a control or part that stays, not on the page body`, async ({
      browser,
    }) => {
      test.setTimeout(150_000);
      const seed = await seedDashboard();
      if (where === "Inbox")
        await setPendingCredentialRequests([
          expiredCredentialRequest(
            {
              approve_url: "https://secrets.internal.example/approve/record-retired",
              approver: READER,
              dispatch_scopes: null,
              identifiers: ["RETIRED_API_KEY"],
              kind: "agent_secret",
              reason: "",
              record_id: "record-retired",
              requested_at: new Date(Date.now() - 7_200_000).toISOString(),
              session: { enrollment: null, request: null },
            },
            new Date(Date.now() - 3_600_000).toISOString()
          ),
        ]);
      const context = await asUser(browser, READER, { viewport: { height: 900, width: 1440 } });
      if (where === "new") await withIssuePage(context, READER);
      try {
        const page = await context.newPage();
        let wrote = 0;
        let refused = 0;
        await page.route("**/api/**", (route) => {
          const { pathname } = new URL(route.request().url());
          if (route.request().method() !== "GET") {
            wrote += 1;
            return route.fallback();
          }
          if (wrote === 0 || !watching || !act.reads.test(pathname)) return route.fallback();
          refused += 1;
          return route.fulfill({
            json: { code: "REFUSED", error: "Not for you." },
            status,
          });
        });
        let watching = false;
        await page.goto(act.path(seed));
        if (act.path === dashboard)
          await drawEveryItem(waitingOf(page.locator("main").first()), seed);
        await act.prepare?.(page, seed);
        const control = act.control(page, seed);
        await expect(control, "STEP the control is drawn").toBeVisible({ timeout: 25_000 });
        await page.waitForTimeout(1_500);
        await control.focus();
        await watchFocus(page);
        wrote = 0;
        watching = true;
        await page.keyboard.press("Enter");
        await expect.poll(() => wrote, { message: "STEP a write goes out" }).toBeGreaterThan(0);
        await expect
          .poll(() => refused, { message: "STEP the read after it is refused", timeout: 20_000 })
          .toBeGreaterThan(0);
        await page.waitForTimeout(4_000);
        const places = await placesOf(page);
        const lines = await said(page);
        console.log(
          `SAID press refused 2 ${where} ${act.name} ${status}: refused ${refused} | ${places.map(({ lasted, place }) => `${place} ${lasted}`).join(" > ")} | ${JSON.stringify(lines)}`
        );
        expect.soft(lines.length, "an error says that the read was refused").toBeGreaterThan(0);
        expect
          .soft(
            Math.max(
              0,
              ...places.filter(({ place }) => place === "BODY").map(({ lasted }) => lasted)
            ),
            "ms on the page body"
          )
          .toBeLessThan(200);
        expect(places.at(-1)?.place).not.toBe("BODY");
      } finally {
        await context.close();
      }
    });
