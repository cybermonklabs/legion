/** @stack real What a finger can reach on a phone: the bar from the navigation drawer and from the
 *  outline issue page's own Search, the tap target around a tick and around Stop, the Close of a
 *  bar with no run, and Enter on a plan longer than the screen. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, box, issuesOf, needsStandIns, openBar, planReviews } from "./going-plan-helpers";
import { expect, type Locator, type Page, test } from "./test";

function headerOverlaps(): {
  readonly clipped: number;
  readonly left: number;
  readonly over: number;
  readonly pairs: readonly string[];
} | null {
  const details = document.querySelector('[data-testid="issue-details-control"]');
  const row = details?.parentElement;
  if (!(details instanceof HTMLElement) || row === null || row === undefined) return null;
  const controls = [...row.querySelectorAll<HTMLElement>("a, button")];
  const named = (node: Element) =>
    node.getAttribute("aria-label") ?? node.textContent?.trim() ?? node.tagName;
  const pairs = new Map<string, number>();
  for (const control of controls) {
    const drawn = control.getBoundingClientRect();
    for (let x = drawn.x + 1; x < drawn.right - 1; x += 3) {
      for (let y = drawn.y + 1; y < drawn.bottom - 1; y += 3) {
        const hit = document.elementFromPoint(x, y);
        const owner = controls.find(
          (one) =>
            one !== control && one.contains(hit) && !one.contains(control) && !control.contains(one)
        );
        if (owner !== undefined) {
          const pair = `${named(owner)} over ${named(control)}`;
          pairs.set(pair, (pairs.get(pair) ?? 0) + 1);
        }
      }
    }
  }
  const drawn = details.getBoundingClientRect();
  return {
    clipped: details.scrollWidth - details.clientWidth,
    left: drawn.left,
    over: drawn.right - window.innerWidth,
    pairs: [...pairs].map(([pair, points]) => `${pair}: ${points} points`),
  };
}

async function tapBeside(page: Page, target: Locator, byX: number, byY: number): Promise<void> {
  const at = await target.boundingBox();
  if (at === null) throw new Error("the control has no box on screen");
  await page.touchscreen.tap(at.x + at.width / 2 + byX, at.y + at.height / 2 + byY);
}

test("on a phone the default issue page opens the bar from the navigation drawer @phone-only", async ({
  page,
}) => {
  await createProject({ key: "TAPS", name: "Taps" });
  const net = (await createIssue({ project: "TAPS", title: "Gangway net" })).key;
  await page.goto(`/issues/${net}`);
  await expect(page.getByRole("heading", { name: /Gangway net/u }).first()).toBeVisible();
  await expect(bar(page), "the bar before the taps").toBeHidden();
  await expect(
    page.getByRole("button", { name: "Search and actions" }),
    "a Search in the default issue page's header"
  ).toHaveCount(0);

  await page
    .getByRole("button", { name: /^(Menu|Open navigation)$/u })
    .first()
    .tap();
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  await drawer.getByRole("button", { name: /^Search/u }).tap();
  await expect(bar(page), "the bar after the drawer's Search").toBeVisible();
  await expect(box(page), "the box of the bar the drawer opened").toBeFocused();
});

test("on a phone one tap on the outline issue page's own Search opens the bar @phone-only", async ({
  page,
}) => {
  await createProject({ key: "DECK", name: "Decks" });
  const plank = (await createIssue({ project: "DECK", title: "Deck plank seam" })).key;
  await page.goto(`/issues/${plank}?issue_page=new`);
  await expect(page.locator('[data-testid="issue-details-control"]')).toBeVisible();
  await expect(bar(page), "the bar before the tap").toBeHidden();

  await page.getByRole("button", { name: "Search and actions" }).first().tap();
  await expect(bar(page), "the bar after one tap on the issue page's Search").toBeVisible();
  await expect(box(page), "the box of the bar one tap opened").toBeFocused();
});

test("on a phone a tap beside a tick turns it off, and every tick carries a finger-sized target @phone-only", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "FIST", name: "Fists" });
  const cleat = (await createIssue({ project: "FIST", title: "Cleat bolts" })).key;
  const winch = (await createIssue({ project: "FIST", title: "Winch pawl" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto("/projects/FIST/issues");
  await expect(page.getByRole("link", { name: /Winch pawl/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${cleat} and ${winch} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  const first = plan.locator('[data-plan-tick="0"]');
  await expect(first, "the first row's tick").toBeChecked();
  await tapBeside(page, first, -13, 13);
  await expect(first, "the first row's tick after a tap 13 px beside its middle").not.toBeChecked();

  const second = plan.locator('[data-plan-tick="1"]');
  const secondId = await second.getAttribute("id");
  const reach = await plan.locator(`label[for="${secondId}"]`).evaluate((node) => {
    const drawn = node.getBoundingClientRect();
    const x = drawn.x + drawn.width / 2;
    const holds = (y: number) => node.contains(document.elementFromPoint(x, y));
    let top = drawn.y;
    let bottom = drawn.bottom;
    for (let y = drawn.y - 1; y > drawn.y - 40 && holds(y); y -= 1) top = y;
    for (let y = drawn.bottom + 1; y < drawn.bottom + 40 && holds(y); y += 1) bottom = y;
    return { bottom, drawn: drawn.height, top };
  });
  const drawnTick = await second.evaluate((node) => node.getBoundingClientRect().height);
  expect(drawnTick, "the height the second row's tick box is drawn").toBeLessThan(44);
  expect(
    reach.bottom - reach.top + 1,
    "the height a finger can hit around that tick's label"
  ).toBeGreaterThanOrEqual(44);
});

test("on a phone Enter on a plan longer than the screen scrolls through it with a line kept, and approves only at its end and 600 ms after the last scroll @phone-only", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "LASH", name: "Lashings" });
  const keys = await issuesOf(
    "LASH",
    Array.from({ length: 14 }, (_, at) => `Lashing strap ${at + 1}`)
  );
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  await page.goto("/projects/LASH/issues");
  await expect(page.getByRole("link", { name: /Lashing strap 14/u })).toBeVisible();
  await openBar(page);
  const reviews = planReviews(page);
  await ask(page, `set ${keys.join(", ")} to P1`);
  await expect(
    bar(page).getByRole("button", { name: "Approve 14 changes" }),
    "Approve once the plan can be read"
  ).toBeEnabled();
  const card = bar(page).getByTestId("plan-run");
  const hint = bar(page)
    .locator("p")
    .filter({ hasText: /^Enter to / });
  const place = () =>
    card.evaluate((view) => {
      const plan = view.querySelector("[data-plan-now]");
      const rows = [...(plan?.querySelectorAll("[data-plan-row]") ?? [])];
      const shown = view.getBoundingClientRect();
      const foot = plan?.querySelector("[data-plan-foot]")?.getBoundingClientRect();
      const bottom = Math.min(shown.bottom, foot?.top ?? shown.bottom);
      const last = rows.at(-1)?.getBoundingClientRect();
      return {
        end: last !== undefined && last.bottom <= bottom + 1,
        scrolled: view.scrollTop,
        seen: rows
          .filter((row) => {
            const at = row.getBoundingClientRect();
            return at.bottom > shown.top && at.top < bottom;
          })
          .map((row) => row.getAttribute("data-plan-row") ?? ""),
      };
    });
  await box(page).focus();
  let now = await place();
  expect(now.end, "the end of the plan in view before any Enter").toBe(false);
  await expect(hint, "the hint before any Enter").toHaveText("Enter to see the rest of the plan");
  const seen = new Set(now.seen);
  for (let presses = 1; !now.end && presses <= 20; presses += 1) {
    const before = now;
    await page.keyboard.press("Enter");
    now = await place();
    expect(now.scrolled, `the view after Enter ${presses}`).toBeGreaterThan(before.scrolled);
    expect(
      now.seen.filter((row) => before.seen.includes(row)),
      `the rows still in view after Enter ${presses}`
    ).not.toEqual([]);
    for (const row of now.seen) seen.add(row);
    expect(reviews, `the reviews sent by Enter ${presses}`).toEqual([]);
  }
  expect(now.end, "the end of the plan in view after the presses").toBe(true);
  expect(seen.size, "the rows that passed through the view").toBe(14);
  await expect(hint, "the hint at the end of the plan").toHaveText("Enter to approve");
  await page.keyboard.press("Enter");
  await page.waitForTimeout(200);
  expect(reviews, "the reviews sent by an Enter just after the last scroll").toEqual([]);
  await page.waitForTimeout(700);
  await page.keyboard.press("Enter");
  await expect
    .poll(() => reviews.length, { message: "the reviews sent 600 ms after the last scroll" })
    .toBe(1);
});

test("on a phone Close shuts a bar with no run open @phone-only", async ({ page }) => {
  await createProject({ key: "SHUT", name: "Shutters" });
  await createIssue({ project: "SHUT", title: "Shutter hinge" });
  await page.goto("/projects/SHUT/issues");
  await expect(page.getByRole("link", { name: /Shutter hinge/u })).toBeVisible();
  await openBar(page);
  const close = bar(page).locator("[data-bar-close]").getByRole("button", { name: "Close" });
  await expect(close, "the Close of a bar with no run open").toBeVisible();
  await close.tap();
  await expect(bar(page), "the bar after Close").toBeHidden();
});

test("on a phone no control of the outline issue page's header answers for another, and Details stays whole @phone-only", async ({
  page,
}) => {
  for (const project of ["HDS", "HDWXIZTQRV"]) {
    await createProject({ key: project, name: `Headroom under ${project}` });
    const issue = (await createIssue({ project, title: "Davit swivel pin" })).key;
    for (const width of [320, 360, 390]) {
      const at = `${issue} at ${width} px`;
      await page.setViewportSize({ height: 780, width });
      await page.goto(`/issues/${issue}?issue_page=new`);
      await expect(
        page.locator('[data-testid="issue-details-control"]'),
        `the Details of ${at}`
      ).toBeVisible();
      await expect(
        page.getByRole("button", { name: "Search and actions" }).first(),
        `the Search of ${at}`
      ).toBeVisible();

      const read = await page.evaluate(headerOverlaps);
      expect(read, `the reading of ${at}`).not.toBeNull();
      expect.soft(read?.pairs, `the controls that answer for points of another, ${at}`).toEqual([]);
      expect.soft(read?.left, `the left edge of Details, ${at}`).toBeGreaterThanOrEqual(0);
      expect.soft(read?.over, `how far Details lies past the window, ${at}`).toBeLessThan(1);
      expect.soft(read?.clipped, `how much of Details is cut off, ${at}`).toBeLessThan(1);
    }
  }
});

test("a wide page offers no Close in the bar", async ({ page }) => {
  await createProject({ key: "WIDE", name: "Wide" });
  await createIssue({ project: "WIDE", title: "Mainsheet block" });
  await page.goto("/projects/WIDE/issues");
  await expect(page.getByRole("link", { name: /Mainsheet block/u })).toBeVisible();
  await openBar(page);
  await expect(
    bar(page).locator("[data-bar-close]"),
    "the Close of the bar on a wide page"
  ).toBeHidden();
});
