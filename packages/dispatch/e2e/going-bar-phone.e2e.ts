/** @stack real What a finger can reach on a phone: the header's Search, the tap target around a
 *  tick and around Stop, and the Close of a bar with no run. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, box, needsStandIns, openBar } from "./going-plan-helpers";
import { expect, type Locator, type Page, test } from "./test";

async function tapBeside(page: Page, target: Locator, byX: number, byY: number): Promise<void> {
  const at = await target.boundingBox();
  if (at === null) throw new Error("the control has no box on screen");
  await page.touchscreen.tap(at.x + at.width / 2 + byX, at.y + at.height / 2 + byY);
}

test("on a phone one tap on the header's Search opens the bar @phone-only", async ({ page }) => {
  await createProject({ key: "TAPS", name: "Taps" });
  await createIssue({ project: "TAPS", title: "Gangway net" });
  await page.goto("/projects/TAPS/issues");
  await expect(page.getByRole("link", { name: /Gangway net/u })).toBeVisible();
  await expect(bar(page), "the bar before the tap").toBeHidden();

  await page.getByRole("button", { name: "Search and actions" }).tap();
  await expect(bar(page), "the bar after one tap on the header's Search").toBeVisible();
  await expect(box(page), "the box of the bar one tap opened").toBeFocused();
});

test("on a phone one tap on the issue page's own Search opens the bar @phone-only", async ({
  page,
}) => {
  await createProject({ key: "DECK", name: "Decks" });
  const plank = (await createIssue({ project: "DECK", title: "Deck plank seam" })).key;
  await page.goto(`/issues/${plank}`);
  await expect(page.getByRole("heading", { name: /Deck plank seam/u }).first()).toBeVisible();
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

test("on a phone the outline issue page keeps Details whole beside Search @phone-only", async ({
  page,
}) => {
  await createProject({ key: "HDWXIZ", name: "Headroom under a long key" });
  const long = (await createIssue({ project: "HDWXIZ", title: "Davit swivel pin" })).key;
  await page.goto(`/issues/${long}?issue_page=new`);
  const details = page.locator('[data-testid="issue-details-control"]');
  const search = page.getByRole("button", { name: "Search and actions" }).first();
  await expect(details, "the Details of the outline issue page").toBeVisible();
  await expect(search, "the Search of the outline issue page").toBeVisible();

  const read = await search.evaluate((node) => {
    const held = node.parentElement;
    const shown = document.querySelector('[data-testid="issue-details-control"]');
    if (held === null || shown === null) return null;
    const drawn = shown.getBoundingClientRect();
    let taken = 0;
    for (let x = drawn.x + 1; x < drawn.right - 1; x += 3) {
      for (let y = drawn.y + 1; y < drawn.bottom - 1; y += 3) {
        const at = document.elementFromPoint(x, y);
        if (at !== null && node.contains(at)) taken += 1;
      }
    }
    return {
      away: Math.abs(drawn.top - node.getBoundingClientRect().top),
      height: held.getBoundingClientRect().height,
      over: Math.max(0, drawn.right - window.innerWidth),
      taken,
    };
  });
  expect.soft(read?.away, "how far Details sits from Search down the page").toBeLessThan(1);
  expect.soft(read?.height, "the height of the identity row both sit in").toBeLessThan(40);
  expect.soft(read?.taken, "the points of Details the header's Search answers for").toBe(0);
  expect.soft(read?.over, "how far the right edge of Details lies past the window").toBeLessThan(1);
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
