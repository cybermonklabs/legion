/** @stack real What a finger can reach on a phone: the bar from the navigation drawer and from the
 *  outline issue page's own Search, the tap target around a tick and around Stop, the Close of a
 *  bar with no run, and Enter on a plan longer than the screen, on a phone and at two sizes. */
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

interface Spot {
  readonly bottom: number;
  readonly id: string;
  readonly top: number;
}

interface Spots {
  readonly bottom: number;
  readonly rows: readonly Spot[];
  readonly scrolled: number;
  readonly top: number;
}

interface Reading {
  readonly look: () => Promise<Spots>;
  readonly seen: () => number;
  readonly unseen: () => string | undefined;
}

interface Span {
  readonly from: number;
  readonly to: number;
}

const WHOLE: readonly Span[] = [{ from: Number.NEGATIVE_INFINITY, to: Number.POSITIVE_INFINITY }];

function withSpan(marks: readonly Span[], from: number, to: number): readonly Span[] {
  if (to <= from) return marks;
  const apart = marks.filter((span) => span.to < from - 1 || span.from > to + 1);
  const joined = marks.filter((span) => !apart.includes(span));
  return [
    ...apart,
    {
      from: Math.min(from, ...joined.map((span) => span.from)),
      to: Math.max(to, ...joined.map((span) => span.to)),
    },
  ];
}

function readingOf(card: Locator): Reading {
  const marks = new Map<string, readonly Span[]>();
  const heights = new Map<string, number>();
  let ids: readonly string[] = [];
  const seen = (id: string) =>
    (marks.get(id) ?? []).some((span) => span.from <= 1 && span.to >= (heights.get(id) ?? 0) - 1);
  return {
    look: async () => {
      const spots = await card.evaluate((view) => {
        const plan = view.querySelector("[data-plan-now]");
        const shown = view.getBoundingClientRect();
        const foot = plan?.querySelector("[data-plan-foot]")?.getBoundingClientRect();
        return {
          bottom: Math.min(shown.bottom, foot?.top ?? shown.bottom),
          rows: [...(plan?.querySelectorAll("[data-plan-row]") ?? [])].map((row) => {
            const at = row.getBoundingClientRect();
            return { bottom: at.bottom, id: row.getAttribute("data-plan-row") ?? "", top: at.top };
          }),
          scrolled: view.scrollTop,
          top: shown.top,
        };
      });
      const shows = (y: number) => y >= spots.top - 1 && y <= spots.bottom + 1;
      const room = spots.bottom - spots.top;
      ids = spots.rows.map((row) => row.id);
      for (const row of spots.rows) {
        const height = row.bottom - row.top;
        heights.set(row.id, height);
        const was = marks.get(row.id) ?? [];
        marks.set(
          row.id,
          height <= room + 1
            ? seen(row.id) || (shows(row.top) && shows(row.bottom))
              ? WHOLE
              : was
            : withSpan(
                was,
                Math.max(spots.top, row.top) - row.top,
                Math.min(spots.bottom, row.bottom) - row.top
              )
        );
      }
      return spots;
    },
    seen: () => ids.filter(seen).length,
    unseen: () => ids.find((id) => !seen(id)),
  };
}

function hintOf(page: Page): Locator {
  return bar(page)
    .locator("p")
    .filter({ hasText: /^Enter to / });
}

function viewsOf(spots: Spots): number {
  const first = spots.rows[0];
  const last = spots.rows.at(-1);
  if (first === undefined || last === undefined) return 0;
  return Math.ceil((last.bottom - Math.min(first.top, spots.top)) / (spots.bottom - spots.top));
}

async function readsThrough(
  page: Page,
  reading: Reading,
  count: number,
  reviews: readonly string[],
  what: string
): Promise<void> {
  let now = await reading.look();
  const views = viewsOf(now);
  let presses = 0;
  while (reading.unseen() !== undefined && presses < count * 2) {
    presses += 1;
    const next = reading.unseen() ?? "";
    await expect(hintOf(page), `${what}: the hint before Enter ${presses}`).toHaveText(
      reading.seen() === 0 ? "Enter to see the plan" : "Enter to see the rest of the plan"
    );
    const before = now;
    await page.keyboard.press("Enter");
    now = await reading.look();
    expect(now.scrolled, `${what}: the view after Enter ${presses}`).not.toBe(before.scrolled);
    const row = now.rows.find((one) => one.id === next);
    expect(
      row !== undefined && row.bottom > now.top && row.top < now.bottom,
      `${what}: row ${next}, the first not yet in view, after Enter ${presses}`
    ).toBe(true);
    expect(reviews, `${what}: the reviews sent by Enter ${presses}`).toEqual([]);
  }
  expect(reading.unseen(), `${what}: a row never in view after ${presses} presses`).toBeUndefined();
  expect(reading.seen(), `${what}: the rows that were in view`).toBe(count);
  expect(presses, `${what}: the presses to see a plan ${views} views long`).toBeLessThanOrEqual(
    views + 1
  );
  if (presses > 0) await page.keyboard.press("Enter");
  await expect(hintOf(page), `${what}: the hint once every row was in view`).toHaveText(
    "Enter to approve"
  );
  expect(reviews, `${what}: the reviews sent by an Enter just after the last scroll`).toEqual([]);
  await page.keyboard.press("Enter");
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]"),
    `${what}: the foot once the changes landed`
  ).toContainText(`Made ${count} changes`, { timeout: 15_000 });
  expect(reviews, `${what}: the reviews sent`).toHaveLength(1);
}

async function longPlan(page: Page, project: string, count: number): Promise<string[]> {
  needsStandIns();
  await createProject({ key: project, name: `Straps of ${project}` });
  const keys = await issuesOf(
    project,
    Array.from({ length: count }, (_, at) => `Strap ${at + 1}`)
  );
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  await page.goto(`/projects/${project}/issues`);
  await expect(page.getByRole("link", { name: /Strap 1\b/u })).toBeVisible();
  await openBar(page);
  const reviews = planReviews(page);
  await ask(page, `set ${keys.join(", ")} to P1`);
  await expect(
    bar(page).getByRole("button", { name: `Approve ${count} changes` }),
    "Approve once the plan can be read"
  ).toBeEnabled();
  await box(page).focus();
  return reviews;
}

test("on a phone Enter brings in each row of a plan longer than the screen before it approves, and the hint says what the next Enter does @phone-only", async ({
  page,
}) => {
  const reviews = await longPlan(page, "LASH", 14);
  const reading = readingOf(bar(page).getByTestId("plan-run"));
  await readsThrough(page, reading, 14, reviews, "a phone with 14 changes");
});

for (const [width, height, count, project] of [
  [390, 844, 24, "LSB"],
  [1280, 720, 18, "LSC"],
] as const) {
  test(`at ${width}x${height} Enter on a plan of ${count} changes under their steps brings in every row before it approves, and the hint says what the next Enter does`, async ({
    page,
  }) => {
    await page.setViewportSize({ height, width });
    const reviews = await longPlan(page, project, count);
    const reading = readingOf(bar(page).getByTestId("plan-run"));
    await readsThrough(page, reading, count, reviews, `${width}x${height}, ${count} changes`);
  });
}

test("after ArrowUp to the last row of a long plan, Enter brings in the first row not yet in view and approves nothing", async ({
  page,
}) => {
  await page.setViewportSize({ height: 720, width: 1280 });
  const reviews = await longPlan(page, "LSUP", 18);
  const reading = readingOf(bar(page).getByTestId("plan-run"));
  await reading.look();
  await page.keyboard.press("ArrowUp");
  await expect(bar(page).locator("[data-plan-tick]").last(), "the last row's tick").toBeFocused();
  const jumped = await reading.look();
  const next = reading.unseen();
  expect(next, "a row not yet in view after ArrowUp").toBeDefined();
  await expect(hintOf(page), "the hint after ArrowUp").toHaveText(
    reading.seen() === 0 ? "Enter to see the plan" : "Enter to see the rest of the plan"
  );
  await page.keyboard.press("Enter");
  const after = await reading.look();
  expect(after.scrolled, "the view after Enter on the last row").not.toBe(jumped.scrolled);
  const row = after.rows.find((one) => one.id === next);
  expect(
    row !== undefined && row.bottom > after.top && row.top < after.bottom,
    `row ${next ?? ""}, the first not yet in view, after Enter on the last row`
  ).toBe(true);
  expect(reviews, "the reviews sent by Enter on the last row").toEqual([]);
  await readsThrough(page, reading, 18, reviews, "after ArrowUp");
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
