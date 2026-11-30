/**
 * The header and the ask card in the reviewed design (dispatch://INFRA-6758, c-fixes and
 * c-quality): one row for each clause of R2 (rows 1 to 6; rows 7 to 9, the owner's choices of R3,
 * come once he has chosen), the four audits of the design's Part 5, and the two rows that the
 * header's refusals are the page's word list's. Each row seeds its own (`header-ask-card-seed.ts`)
 * and reads with a mouse at 1440, 1024 and 390 px unless it names fewer; a row that reads with a
 * finger opens a context with touch. Each row and audit that reads 390 px carries `@phone`, and
 * the `iphone` project reads it at 390 px alone, with touch (`widths`).
 */
import { CONTROL_LABELS, STATE_LINES } from "../web/src/features/issue-page/page-words";
import { statusLabel } from "../web/src/features/project/board-model";
import {
  forgetSeedProject,
  type R1Seeds,
  seedApprovalWithReplies,
  seedEachStatus,
  seedOpenAsk,
  seedR1Shapes,
  seedRootIssue,
} from "./header-ask-card-seed";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { signIn } from "./users";

test.beforeEach(() => forgetSeedProject());

/** Row 1's constants, measured on `main` with a mouse. `controls` and `head`, at
 *  7844ebbb1cfd3d6bcd8f26db6156b32658851f98 (INFRA-6757 was not on main then): the space from the
 *  top of the Inbox item's surface to the top of the ask body, and the height of Filter, View and
 *  the search box, or at 390 px of the phone bar's controls. `threadsHead1440`, at
 *  90ad50882409448363e47ad2dabbdcff7c44044c: in the new page's Threads, the space from the top of
 *  a question's record to the top of its ask body, at 1440 px (it was 34.5 px at 1024 px too). */
const MAIN = {
  controls: { 390: 44, 1024: 44, 1440: 44 },
  head: { 390: 52, 1024: 140, 1440: 76 },
  threadsHead1440: 34.5,
} as const;

/** The design language's control height for a width (Part 3, 15.1). */
function controlHeight(width: number): number {
  return width < 768 ? 36 : 28;
}

const WIDTHS = [1440, 1024, 390] as const;

/** The widths a row reads in the running project: the three with a mouse, and on the `iphone`
 *  project, which takes the rows tagged `@phone`, the phone's 390 px alone, with touch
 *  (dispatch://INFRA-6758 c-fixes: each row at 390 px is tagged `@phone`). No row of this file
 *  carries `@pr`: the pull-request lane is at its cap of real-stack rows
 *  (`e2e/__tests__/pull-request-lane.test.ts`; INFRA-6758's Verification v11). */
function widths(): readonly (typeof WIDTHS)[number][] {
  return test.info().project.name === "iphone" ? [390] : WIDTHS;
}

async function at(page: Page, width: number): Promise<void> {
  await page.setViewportSize({ height: 900, width });
}

/** Opens the Inbox on `askId` as the page draws it, at any width: the address names the item,
 *  and where the page draws no reading column beside its list, so `opened` does not stand once
 *  the page has read, the row is pressed to open it in place of the list. `opened` is what
 *  stands once the item is open. */
async function openInboxAt(page: Page, askId: string, opened: Locator): Promise<void> {
  await page.goto(`/?item=${askId}&assignee=everyone`);
  const row = page.locator(`[data-inbox-row="${askId}"]`).filter({ visible: true }).first();
  // Below the reading column's width the address opens the item in place of the list, which
  // stays in the page hidden, so whichever of the two is drawn stands first.
  await expect(row.or(opened).first()).toBeVisible();
  await page.waitForLoadState("networkidle");
  if (!(await opened.isVisible())) await row.locator("time").first().click();
  await expect(opened).toBeVisible();
}

/** Opens the Inbox on the question `askId`, its card drawn. */
async function openInboxItem(page: Page, askId: string): Promise<void> {
  await openInboxAt(
    page,
    askId,
    page.locator(`[data-ask-card="${askId}"] [data-ask-body]`).first()
  );
}

/** The space above the ask body: from the item's surface (the reading view below 1280 px, the
 *  pane above it, or a Threads record) to the top of the body. */
async function headSpace(page: Page, askId: string): Promise<number> {
  return page.evaluate((id) => {
    const top = (selector: string) => document.querySelector(selector)?.getBoundingClientRect().top;
    const surface =
      top('[data-testid="inbox-reading-view"]') ??
      top("[data-thread-record]") ??
      top('[data-testid="inbox-pane"]') ??
      top(`[data-ask-card="${id}"]`) ??
      0;
    const body = top(`[data-ask-card="${id}"] [data-ask-body]`) ?? 0;
    return body - surface;
  }, askId);
}

async function heightOf(page: Page, selector: string): Promise<number | null> {
  const element = page.locator(selector).first();
  if ((await element.count()) === 0 || !(await element.isVisible())) return null;
  return (await element.boundingBox())?.height ?? null;
}

test("row 1: the card head and the Inbox controls are lower than on main @phone", async ({
  page,
}) => {
  const seed = await seedOpenAsk({ replies: 2 });
  for (const width of widths()) {
    await at(page, width);
    await page.goto("/?assignee=everyone");
    await expect(page.locator(`[data-inbox-row="${seed.askId}"]`).first()).toBeVisible();
    const controls =
      width < 768
        ? [
            "[data-inbox-phone-bar] button[aria-label='Inbox search']",
            "[data-inbox-phone-bar] button[aria-label='Inbox options']",
          ]
        : ["[data-inbox-filter]", "[data-inbox-view]", "input[aria-label='Search asks']"];
    for (const selector of controls) {
      const height = await heightOf(page, selector);
      expect(height, `${selector} at ${width}`).not.toBeNull();
      expect(height ?? 0, `${selector} at ${width}`).toBeLessThan(MAIN.controls[width]);
      expect(height ?? 0, `${selector} at ${width}`).toBeGreaterThanOrEqual(controlHeight(width));
    }
    await openInboxItem(page, seed.askId);
    const head = await headSpace(page, seed.askId);
    if (width === 390) expect(head, "the head at 390 px").toBeLessThanOrEqual(MAIN.head[390]);
    else expect(head, `the head at ${width} px`).toBeLessThan(MAIN.head[width]);
  }
  // The thread view, which the owner named the worst: a question's record, at its address
  // `/threads/<ask id>`, draws the ask body itself (`ThreadRecord`), not the ask card, so its head
  // is the space from the record's top to the body's. Main's constant is a desktop's, at 1440 px,
  // which the phone project does not read.
  if (!widths().includes(1440)) return;
  await at(page, 1440);
  await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
  await expect(page.locator("[data-thread-record] [data-ask-body]").first()).toBeVisible();
  const threadsHead = await page.evaluate(() => {
    const top = (selector: string) =>
      document.querySelector(selector)?.getBoundingClientRect().top ?? 0;
    return top("[data-thread-record] [data-ask-body]") - top("[data-thread-record]");
  });
  console.log(`ROW1 threads head at 1440: ${threadsHead}`);
  expect(threadsHead, "the Threads head at 1440 px").toBeLessThan(MAIN.threadsHead1440);
});

test("row 2: the header title is drawn at the page title size @phone", async ({ page }) => {
  const key = await seedRootIssue();
  for (const address of [`/issues/${key}`, `/issues/${key}?issue_page=new`]) {
    for (const width of widths()) {
      await at(page, width);
      await page.goto(address);
      const title = page.getByRole("heading", { level: 1 }).first();
      await expect(title).toBeVisible();
      // Read as assertions that retry, so a heading the page draws again (the sidebar's slot
      // mounting) is read once it stands.
      await expect(title, `${address} at ${width}`).toHaveCSS("font-size", "20px");
      await expect(title, `${address} at ${width}`).toHaveCSS("line-height", "28px");
      await expect(title, `${address} at ${width}`).toHaveCSS("font-weight", "600");
    }
  }
});

test("row 3: priority and urgency stand side by side in the card", async ({ page }) => {
  const seed = await seedOpenAsk({ priority: 1, urgency: "high" });
  for (const width of [1440, 1024]) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    const card = page.locator(`[data-ask-card="${seed.askId}"]`);
    const urgency = await card.locator("[data-ask-urgency]").boundingBox();
    const priority = await card.locator("[data-ask-priority]").boundingBox();
    expect(urgency).not.toBeNull();
    expect(priority).not.toBeNull();
    if (urgency === null || priority === null) return;
    const middle = (box: { y: number; height: number }) => box.y + box.height / 2;
    expect(
      Math.abs(middle(urgency) - middle(priority)),
      `one line at ${width}`
    ).toBeLessThanOrEqual(2);
    const gap = priority.x - (urgency.x + urgency.width);
    expect(gap, `adjacent at ${width}`).toBeGreaterThanOrEqual(0);
    expect(gap, `one spacing step at ${width}`).toBeLessThanOrEqual(8);
  }
});

test("row 4: each issue status draws one compact icon with no word", async ({ page }) => {
  const seeded = await seedEachStatus();
  for (const set of ["rings", "glyphs", "track"]) {
    await page.addInitScript((chosen) => {
      window.localStorage.setItem("dispatch.prototype.statusIcons", chosen);
    }, set);
    await at(page, 1440);
    await page.goto("/?assignee=everyone");
    const shapes = new Map<string, string>();
    for (const { issueKey, status } of seeded) {
      const icon =
        status === "done"
          ? await (async () => {
              await page.goto(`/issues/${issueKey}`);
              return page.locator("[data-header-status] [data-status-icon]").first();
            })()
          : page.locator(`[data-inbox-row] [data-status-icon="${status}"]`).first();
      await expect(icon, `${set}: ${status}`).toBeVisible();
      await expect(icon).toHaveAttribute("data-status-icon-set", set);
      await expect(icon).toHaveAttribute("aria-label", statusLabel(status as never));
      shapes.set(
        status,
        await icon.evaluate((svg) => svg.innerHTML.replace(/<title>.*?<\/title>/, ""))
      );
      // No word beside it: the icon's own box holds the only copy of the word, as its name, so
      // what its parent draws apart from the icon names no status.
      const beside = await icon.evaluate(
        (svg) => svg.parentElement?.textContent?.replace(svg.textContent ?? "", "") ?? ""
      );
      expect(beside, `${set}: ${status} draws no word`).not.toContain(statusLabel(status as never));
      if (status === "done") await page.goto("/?assignee=everyone");
    }
    expect(new Set(shapes.values()).size, `${set}: no two statuses share an icon`).toBe(9);
  }
});

test("row 5: an approval in the Inbox shows its thread under the request @phone", async ({
  page,
}) => {
  const seed = await seedApprovalWithReplies(3);
  for (const width of widths()) {
    await at(page, width);
    // An approval request draws no ask card: the pane draws its request and its document, so the
    // row is opened and the pane waited for.
    await openInboxAt(page, seed.askId, page.getByTestId("pane-approval-question"));
    const pane = page.getByTestId("inbox-pane");
    const thread = pane.getByTestId(`thread-${seed.askId}`);
    await expect(thread, `the thread at ${width}`).toBeVisible();
    await expect(thread.locator("[data-reply]")).toHaveCount(2);
    await expect(thread.locator("[data-thread-order]")).toBeVisible();
    await expect(thread.getByRole("button", { name: /Show 1 earlier reply/ })).toBeVisible();
    const request = await pane.getByTestId("pane-approval-question").boundingBox();
    const replies = await thread.boundingBox();
    expect((replies?.y ?? 0) > (request?.y ?? 0), `under the request at ${width}`).toBe(true);
  }
});

/** Every design control inside the header, the card's head and the Inbox bar that is visible. */
async function designControls(page: Page) {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>(".ds-control")]
      .filter((element) => element.tagName !== "LABEL" && element.getClientRects().length > 0)
      .map((element) => {
        const overlay = element.classList.contains("ds-overlay");
        const box = (
          overlay ? (element.parentElement ?? element) : element
        ).getBoundingClientRect();
        const target = element.getBoundingClientRect();
        return {
          height: Math.round(box.height),
          name: element.getAttribute("aria-label") ?? element.textContent?.trim().slice(0, 30),
          target: { height: target.height, width: target.width, x: target.x, y: target.y },
        };
      })
  );
}

/** Whether a press 22 px each way from a control's centre lands on it: its hit target is at
 *  least 44 by 44 px. Each control is brought to the middle of the window first: a press can
 *  only land on a point the window shows, and on a phone the sidebar stands after the body. */
async function hitTargetsOf(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const misses: string[] = [];
    for (const element of document.querySelectorAll<HTMLElement>(".ds-control")) {
      if (element.tagName === "LABEL" || element.getClientRects().length === 0) continue;
      element.scrollIntoView({ block: "center", inline: "nearest" });
      const box = element.getBoundingClientRect();
      const x = box.x + box.width / 2;
      const y = box.y + box.height / 2;
      for (const [dx, dy] of [
        [-21, 0],
        [21, 0],
        [0, -21],
        [0, 21],
      ]) {
        const hit = document.elementFromPoint(x + dx, y + dy);
        const owner = element.closest("label.ds-control") ?? element;
        if (hit === null || !(owner.contains(hit) || hit.contains(owner))) {
          misses.push(
            `${element.getAttribute("aria-label") ?? element.textContent?.trim()} ${dx},${dy}`
          );
        }
      }
    }
    return misses;
  });
}

/** No page scrolls sideways (`assertPageFits`), and no part of the header, the card, the sidebar
 *  or the Inbox bar stands past the window's edge: an ancestor that clips its overflow hides
 *  such a box rather than let the page scroll, so the page's scroll alone does not show it. A
 *  box cut inside one of these parts, by an ancestor of its own there that stands within the
 *  window (a truncated title, whose whole text is its tooltip), is a cut line, not an overflow. */
async function assertFits(page: Page): Promise<void> {
  await assertPageFits(page);
  const past = await page.evaluate(() => {
    const width = document.documentElement.clientWidth;
    const inside = (box: DOMRect) => box.left >= -1 && box.right <= width + 1;
    const found: string[] = [];
    const roots = document.querySelectorAll<HTMLElement>(
      "[data-issue-header], [data-ask-card], [data-issue-sidebar], [data-inbox-bar]"
    );
    for (const root of roots) {
      for (const element of [root, ...root.querySelectorAll<HTMLElement>("*")]) {
        const box = element.getBoundingClientRect();
        if (box.width === 0 || box.height === 0 || inside(box)) continue;
        let clipped = false;
        for (
          let up = element.parentElement;
          up !== null && root.contains(up);
          up = up.parentElement
        ) {
          if (getComputedStyle(up).overflowX !== "visible" && inside(up.getBoundingClientRect())) {
            clipped = true;
            break;
          }
        }
        if (!clipped) {
          found.push(`${element.tagName} from ${Math.round(box.left)} to ${Math.round(box.right)}`);
        }
      }
    }
    return found.slice(0, 10);
  });
  expect(past, `${page.url()}: boxes past the window's edge`).toEqual([]);
}

test("row 6: at 1024 px the header and the card fit", async ({ browser }) => {
  const seeds = await seedR1Shapes();
  for (const touch of [false, true]) {
    const context = await browser.newContext({
      hasTouch: touch,
      viewport: { height: 900, width: 1024 },
    });
    await signIn(context, "alice");
    const page = await context.newPage();
    try {
      for (const address of [`/issues/${seeds.root}`, `/issues/${seeds.root}?issue_page=new`]) {
        await page.goto(address);
        await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
        await assertFits(page);
      }
      await openInboxItem(page, seeds.question.askId);
      await assertFits(page);
      for (const control of await designControls(page)) {
        expect(control.height, `${control.name} with touch ${touch}`).toBe(28);
      }
      if (touch) expect(await hitTargetsOf(page)).toEqual([]);
    } finally {
      await context.close();
    }
  }
});

// The owner's finding of 2026-11-30 01:39Z, item 4 (plan v10): on a phone the card's own actions
// stand in the card, and the reading view's More neither holds them all nor repeats the title.
test("on a phone the card holds its own actions and More repeats no title @phone", async ({
  page,
}) => {
  const title = "The mirror waits a week behind the ledger";
  const seed = await seedOpenAsk({ replies: 2, title });
  await at(page, 390);
  await openInboxItem(page, seed.askId);
  const card = page.locator(`[data-ask-card="${seed.askId}"]`);
  const actions = card.locator("[data-ask-card-actions]");
  await expect(actions, "the card's own actions stand in the card").toBeVisible();
  await expect(actions.locator("[data-ask-priority]")).toBeVisible();
  await expect(actions.locator("[data-inbox-snooze]")).toBeVisible();
  await page.locator("[data-inbox-more]").click();
  const menu = page.locator("[data-inbox-more-menu]");
  await expect(menu).toBeVisible();
  await expect(menu, "More repeats the title").not.toContainText(title);
  await expect(menu.locator("[data-inbox-snooze]"), "More holds the card's Snooze").toHaveCount(0);
  await expect(menu.locator("[data-ask-priority]"), "More holds the card's priority").toHaveCount(
    0
  );
});

/** The head's badges that overlap its title: each drawn element of `head` that is neither the
 *  title, nor inside it, nor around it, whose box shares more than a pixel with the title's drawn
 *  words. The words are read where they are drawn, cut to the boxes that clip them on their way
 *  up to the head, so a title that runs past its own box under a badge is read there too. */
async function overTheTitle(page: Page, head: string, title: string): Promise<string[]> {
  return page.evaluate(
    ({ headSelector, titleSelector }) => {
      const root = document.querySelector(headSelector);
      const titleNode = root?.querySelector(titleSelector);
      if (root === null || root === undefined || titleNode === null || titleNode === undefined) {
        return [`no ${titleSelector} in ${headSelector}`];
      }
      const clips: DOMRect[] = [];
      for (let up: Element | null = titleNode; up !== null && up !== root; up = up.parentElement) {
        if (getComputedStyle(up).overflowX !== "visible") clips.push(up.getBoundingClientRect());
      }
      const words = document.createRange();
      words.selectNodeContents(titleNode);
      const drawn = [...words.getClientRects()].map((rect) => {
        let { bottom, left, right, top } = rect;
        for (const clip of clips) {
          left = Math.max(left, clip.left);
          right = Math.min(right, clip.right);
          top = Math.max(top, clip.top);
          bottom = Math.min(bottom, clip.bottom);
        }
        return { bottom, left, right, top };
      });
      const found: string[] = [];
      for (const element of root.querySelectorAll<HTMLElement>("*")) {
        if (element === titleNode || titleNode.contains(element) || element.contains(titleNode)) {
          continue;
        }
        if (element.getClientRects().length === 0) continue;
        const box = element.getBoundingClientRect();
        const over = drawn.some(
          (part) =>
            Math.min(box.right, part.right) - Math.max(box.left, part.left) > 1 &&
            Math.min(box.bottom, part.bottom) - Math.max(box.top, part.top) > 1
        );
        if (over)
          found.push(`${element.tagName} "${element.textContent?.trim().slice(0, 30) ?? ""}"`);
      }
      return found;
    },
    { headSelector: head, titleSelector: title }
  );
}

// The owner's finding of 2026-11-30 01:39Z, item 5 (plan v10): at every width no badge of the
// head, the approval's state among them, stands over the title.
test("no badge of the head overlaps the title @phone", async ({ page }) => {
  const question = await seedOpenAsk({ priority: 1, urgency: "high" });
  const approval = await seedApprovalWithReplies(1);
  for (const width of widths()) {
    await at(page, width);
    for (const seed of [question, approval]) {
      const isApproval = seed === approval;
      await openInboxAt(
        page,
        seed.askId,
        isApproval
          ? page.getByTestId("pane-approval-question")
          : page.locator(`[data-ask-card="${seed.askId}"] [data-ask-body]`).first()
      );
      // A phone's strip holds the title and the marks; on a wider screen the card's head holds
      // a question's, and the column's head an approval's.
      const [head, title] =
        width < 768
          ? ["[data-inbox-reading-bar]", "[data-inbox-reading-title]"]
          : isApproval
            ? ['[data-testid="inbox-pane"] header', "[data-inbox-owner]"]
            : [`[data-ask-card="${seed.askId}"] [data-ask-card-head]`, "[data-issue-unit]"];
      await expect(page.locator(`${head} ${title}`).first()).toBeVisible();
      await page.waitForLoadState("networkidle");
      expect(
        await overTheTitle(page, head, title),
        `${isApproval ? "the approval" : "the question"} at ${width}`
      ).toEqual([]);
    }
  }
});

const SCALE = new Set([0, 2, 4, 8, 12, 16, 24, 32]);
const SIZES = new Set(["12px", "14px", "20px"]);

/** The surfaces of R1 each audit reads, as the seed made them. */
async function surfaces(page: Page, seeds: R1Seeds) {
  return [
    async () => openInboxItem(page, seeds.question.askId),
    async () => page.goto(`/issues/${seeds.root}`),
    async () => page.goto(`/issues/${seeds.root}?issue_page=new`),
    async () =>
      page.goto(
        `/issues/${seeds.question.issueKey}/threads/${seeds.question.askId}?issue_page=new`
      ),
  ];
}

/** The parts of a page the audits hold to the design language: the header's status, the card's
 *  head, its thread's head, the Inbox bar and every design control. */
const AUDITED =
  "[data-ask-card-head], [data-thread-head], [data-inbox-bar], [data-header-status], .ds-control";

for (const width of WIDTHS) {
  // The audits at 390 px run on the phone project too, with touch (c-quality: "with touch at
  // 390 px").
  const tags = width === 390 ? " @phone" : "";
  test(`audit: every control's height is the design language's control height for its width at ${width}${tags}`, async ({
    page,
  }) => {
    const seeds = await seedR1Shapes();
    await at(page, width);
    const touch = test.info().project.use.hasTouch === true;
    for (const open of await surfaces(page, seeds)) {
      await open();
      await page.waitForLoadState("networkidle");
      for (const control of await designControls(page)) {
        expect(control.height, `${page.url()} ${control.name}`).toBe(controlHeight(width));
      }
      // With touch, each control's hit target is read apart: at least 44 by 44 px.
      if (touch) expect(await hitTargetsOf(page), page.url()).toEqual([]);
    }
  });

  test(`audit: every gap and padding is on the spacing scale at ${width}${tags}`, async ({
    page,
  }) => {
    const seeds = await seedR1Shapes();
    await at(page, width);
    for (const open of await surfaces(page, seeds)) {
      await open();
      await page.waitForLoadState("networkidle");
      const off = await page.evaluate((selector) => {
        const found: string[] = [];
        for (const root of document.querySelectorAll<HTMLElement>(selector)) {
          for (const element of [root, ...root.querySelectorAll<HTMLElement>("*")]) {
            if (element.getClientRects().length === 0) continue;
            const style = getComputedStyle(element);
            // A margin Tailwind sets to `auto` pushes the element to the line's end: its used
            // width is the room left, not a step of the scale.
            const auto = (side: string) =>
              element.classList.contains(`m${side}-auto`) ||
              element.classList.contains(`m${side === "l" || side === "r" ? "x" : "y"}-auto`);
            for (const [property, side] of [
              ["paddingTop", ""],
              ["paddingRight", ""],
              ["paddingBottom", ""],
              ["paddingLeft", ""],
              ["marginTop", "t"],
              ["marginRight", "r"],
              ["marginBottom", "b"],
              ["marginLeft", "l"],
              ["columnGap", ""],
              ["rowGap", ""],
            ] as const) {
              if (side !== "" && auto(side)) continue;
              const value = style[property];
              if (value === "normal" || value === "auto") continue;
              found.push(`${element.tagName}.${property}=${value}`);
            }
          }
        }
        return found;
      }, AUDITED);
      const bad = off.filter(
        (entry) => !SCALE.has(Math.abs(Math.round(Number.parseFloat(entry.split("=")[1] ?? "0"))))
      );
      expect(bad, page.url()).toEqual([]);
    }
  });

  test(`audit: every text size is one of the design language's at ${width}${tags}`, async ({
    page,
  }) => {
    const seeds = await seedR1Shapes();
    await at(page, width);
    for (const open of await surfaces(page, seeds)) {
      await open();
      await page.waitForLoadState("networkidle");
      const sizes = await page.evaluate((selector) => {
        const found: string[] = [];
        for (const root of document.querySelectorAll<HTMLElement>(selector)) {
          for (const element of [root, ...root.querySelectorAll<HTMLElement>("*")]) {
            const text = [...element.childNodes].some(
              (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
            );
            if (text && element.getClientRects().length > 0)
              found.push(getComputedStyle(element).fontSize);
          }
        }
        return found;
      }, AUDITED);
      expect(
        sizes.filter((size) => !SIZES.has(size)),
        page.url()
      ).toEqual([]);
    }
  });

  test(`audit: no surface scrolls sideways at ${width}${tags}`, async ({ page }) => {
    const seeds = await seedR1Shapes();
    await at(page, width);
    for (const open of await surfaces(page, seeds)) {
      await open();
      // The header and the card are read once they are drawn, as the other audits read them: a
      // page still loading draws neither, and so holds no box to read.
      await page.waitForLoadState("networkidle");
      await assertFits(page);
    }
  });
}

test("the header failure to pin draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await at(page, 1440);
  await page.route(`**/api/v1/me/issues/${key}/state`, (route) =>
    route.request().method() === "PUT"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await page.goto(`/issues/${key}?issue_page=new`);
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  await page.getByRole("button", { name: CONTROL_LABELS.issue_actions }).first().click();
  await page.locator('button[data-issue-action="pin"]').first().click();
  await expect(page.getByText(STATE_LINES.header_pin_failed, { exact: true })).toBeVisible();
});

test("the header failure to update the issue draws the word list sentence", async ({ page }) => {
  const key = await seedRootIssue();
  await at(page, 1440);
  await page.route(`**/api/v1/issues/${key}`, (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
      : route.continue()
  );
  await page.goto(`/issues/${key}?issue_page=new`);
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  // A title's write, which the header says refused in its own line; a status pick alone rolls
  // back in its control instead.
  await page.getByRole("button", { name: CONTROL_LABELS.edit_title }).first().click();
  const title = page.getByRole("textbox", { name: "Issue title" });
  await title.fill("A title the server refuses");
  await title.press("Enter");
  await expect(page.getByText(STATE_LINES.header_update_failed, { exact: true })).toBeVisible();
});
