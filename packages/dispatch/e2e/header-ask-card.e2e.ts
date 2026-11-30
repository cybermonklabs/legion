/**
 * The header and the ask card in the reviewed design (dispatch://INFRA-6758, c-fixes and
 * c-quality): one row for each clause of R2 (rows 1 to 6; rows 7 to 9, the owner's choices of R3,
 * come once he has chosen), the row that the audits open every surface of R1, the eight audits of
 * the design's Part 5 (22.3), and the two rows that the header's refusals are the page's word
 * list's. Each row seeds its own (`header-ask-card-seed.ts`) and reads with a mouse at 1440, 1024
 * and 390 px unless it names fewer; a row that reads with a finger opens a context with touch.
 * Each row and audit that reads 390 px carries `@phone`, and the `iphone` project reads it at
 * 390 px alone, with touch (`widths`).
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

/** Row 1's constants (the plan's "Row 1's constants"), measured with a mouse at
 *  a61053b6a1e38f567a821b41aa4c97c44a05e3cb, INFRA-6757's head (`main` at 7844ebbb with
 *  INFRA-6757's commits), on the seed `seedOpenAsk({ replies: 0 })`; the record, with its spec
 *  and every line it printed, is dispatch://INFRA-6758/artifact/row1-constants-a61053b6-md.
 *  `head`: the space from the top of the Inbox item's surface (the reading view below the
 *  Inbox's split, else the pane) to the top of the ask body, 52 px at 390 px with touch too.
 *  `controls`: the height of Filter, View and the search box at 1440 and 1024 px, and at 390 px
 *  of the phone bar's Inbox search and Inbox options. */
const MAIN = {
  controls: { 390: 44, 1024: 44, 1440: 44 },
  head: { 390: 52, 1024: 128, 1440: 100 },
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
  // With replies, `main` draws the thread above the ask body, so the space above the body would
  // count the thread; with none, both sides measure the head alone (the plan's "Row 1's
  // constants").
  const seed = await seedOpenAsk({ replies: 0 });
  const inboxHead: Partial<Record<(typeof WIDTHS)[number], number>> = {};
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
    expect(head, `the head at ${width} px`).toBeLessThan(MAIN.head[width]);
    inboxHead[width] = head;
  }
  // Threads, which the owner named the worst, at 1440 and 1024 px (ruling 3,
  // dispatch://INFRA-6758/comment/626396e7-3106-499c-8ce4-3347092eea6c): build (b) draws a
  // question's record as the card, whose head - from the top of the record to the top of the
  // card's ask body - is below main's Inbox head at the same width and within 1 px of the card's
  // head in the Inbox at that width. The phone project reads no Threads.
  for (const width of widths().filter((each) => each !== 390)) {
    await at(page, width);
    await page.goto(`/issues/${seed.issueKey}/threads/${seed.askId}?issue_page=new`);
    const body = page
      .locator(`[data-thread-record] [data-ask-card="${seed.askId}"] [data-ask-body]`)
      .first();
    await expect(body, `the Threads record draws the card at ${width} px`).toBeVisible();
    const threadsHead = await body.evaluate(
      (element) =>
        element.getBoundingClientRect().top -
        (element.closest("[data-thread-record]")?.getBoundingClientRect().top ?? 0)
    );
    expect(threadsHead, `the Threads head at ${width} px`).toBeLessThan(MAIN.head[width]);
    expect(
      Math.abs(threadsHead - (inboxHead[width] ?? Number.NaN)),
      `the Threads head at ${width} px, beside the Inbox's ${inboxHead[width]} px`
    ).toBeLessThanOrEqual(1);
  }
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

test("row 3: priority and urgency stand side by side in the card @phone", async ({ page }) => {
  const seed = await seedOpenAsk({ priority: 1, urgency: "high" });
  for (const width of widths()) {
    await at(page, width);
    await openInboxItem(page, seed.askId);
    // On a phone the card's own actions line holds the urgency word and then the priority, so
    // the two stand side by side in one place of the card (R2's heights); from 768 px up the
    // card's head holds them.
    const card = page.locator(`[data-ask-card="${seed.askId}"]`);
    const line = width < 768 ? card.locator("[data-ask-card-actions]") : card;
    const urgencyWord = line.locator("[data-ask-urgency]");
    const priorityControl = line.locator("[data-ask-priority]");
    await expect(urgencyWord, `the urgency at ${width}`).toBeVisible();
    await expect(priorityControl, `the priority at ${width}`).toBeVisible();
    const urgency = await urgencyWord.boundingBox();
    const priority = await priorityControl.boundingBox();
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

test("row 4: each issue status draws one compact icon with no word @phone", async ({ page }) => {
  // Three icon sets at each of three widths: nine Inbox pages and nine issue pages, three times
  // the work of the row when it read 1440 px alone.
  test.slow();
  const seeded = await seedEachStatus();
  for (const set of ["rings", "glyphs", "track"]) {
    await page.addInitScript((chosen) => {
      window.localStorage.setItem("dispatch.prototype.statusIcons", chosen);
    }, set);
    for (const width of widths()) {
      await at(page, width);
      // On a phone the Inbox draws its phone rows, which carry the issue's status icon too.
      await page.goto("/?assignee=everyone");
      const shapes = new Map<string, string>();
      // The done issue comes last (`STATUSES`): its header is read after the Inbox's rows.
      for (const { issueKey, status } of seeded) {
        const icon =
          status === "done"
            ? await (async () => {
                await page.goto(`/issues/${issueKey}`);
                return page.locator("[data-header-status] [data-status-icon]").first();
              })()
            : page
                .locator(`[data-inbox-row] [data-status-icon="${status}"]`)
                .filter({ visible: true })
                .first();
        await expect(icon, `${set} at ${width}: ${status}`).toBeVisible();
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
        expect(beside, `${set} at ${width}: ${status} draws no word`).not.toContain(
          statusLabel(status as never)
        );
      }
      expect(
        new Set(shapes.values()).size,
        `${set} at ${width}: no two statuses share an icon`
      ).toBe(9);
    }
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

/** The parts of a page the audits hold to the design language (the plan's implementing round 1,
 *  step 1; the design's Part 5, 22.3): the whole header, the whole card, the sidebar, the Inbox
 *  bar and its phone bar, and the Inbox rows; besides them the parts the audits read before (the
 *  card's head, its thread's head, the header's status) and every design control wherever it
 *  stands. */
const ROOTS = [
  "[data-issue-header]",
  "[data-ask-card]",
  "[data-issue-sidebar]",
  "[data-inbox-bar]",
  "[data-inbox-phone-bar]",
  "[data-inbox-row]",
  "[data-ask-card-head]",
  "[data-thread-head]",
  "[data-header-status]",
  ".ds-control",
] as const;

const AUDITED = ROOTS.join(", ");

/** What the audits count as a control: each a person presses or types into. */
const CONTROLS = "button, a[role='button'], select, input, [role='button']";

/** Every control the height audit reads: each design control, and each control inside the roots
 *  that is not one, so a control the part did not restyle is read too. */
const AUDITED_CONTROLS = [
  ".ds-control",
  ...ROOTS.flatMap((root) => [`${root} :is(${CONTROLS})`, `${root}:is(${CONTROLS})`]),
].join(", ");

/** Each drawn control that `selector` names, with the height of its box: a select laid invisibly
 *  over a design control's box (`ds-overlay`) is that box, and a field inside a design control's
 *  label (the Inbox's search box) is the label, which carries the box. A control a screen reader
 *  alone reaches stands in a 1 px box (`sr-only`) and draws nothing, so it is not read. */
async function controlsOf(page: Page, selector: string) {
  return page.evaluate(
    (controls) =>
      [...document.querySelectorAll<HTMLElement>(controls)]
        .filter((element) => {
          const own = element.getBoundingClientRect();
          return (
            element.tagName !== "LABEL" &&
            element.getClientRects().length > 0 &&
            (own.width > 1 || own.height > 1)
          );
        })
        .map((element) => {
          const box = (
            element.classList.contains("ds-overlay")
              ? (element.parentElement ?? element)
              : (element.closest<HTMLElement>("label.ds-control") ?? element)
          ).getBoundingClientRect();
          const label = element.getAttribute("aria-label") ?? element.textContent?.trim();
          return {
            height: Math.round(box.height),
            name: `${element.tagName.toLowerCase()} "${(label ?? "").slice(0, 30)}"`,
          };
        }),
    selector
  );
}

/** Whether a press 22 px each way from the centre of each control `selector` names lands on it:
 *  its hit target is at least 44 by 44 px. A press on the label around a control reaches the
 *  control, as the Inbox's search box and an option's radio take it. Each control is brought to
 *  the middle of the window first: a press can only land on a point the window shows, and on a
 *  phone the sidebar stands after the body. A control under an open dialog (the Inbox drawer)
 *  takes no press while the dialog stands over it, so it is not read there. */
async function hitTargetsOf(page: Page, selector: string): Promise<string[]> {
  return page.evaluate((controls) => {
    const misses: string[] = [];
    const dialog = document.querySelector('[aria-modal="true"]');
    for (const element of document.querySelectorAll<HTMLElement>(controls)) {
      if (element.tagName === "LABEL" || element.getClientRects().length === 0) continue;
      if (dialog !== null && !dialog.contains(element)) continue;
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
        const owner = element.closest("label") ?? element;
        if (hit === null || !(owner.contains(hit) || hit.contains(owner))) {
          misses.push(
            `${element.tagName.toLowerCase()} "${element.getAttribute("aria-label") ?? element.textContent?.trim()}" ${dx},${dy}`
          );
        }
      }
    }
    return misses;
  }, selector);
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
      for (const control of await controlsOf(page, ".ds-control")) {
        expect(control.height, `${control.name} with touch ${touch}`).toBe(28);
      }
      if (touch) expect(await hitTargetsOf(page, ".ds-control")).toEqual([]);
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

const SCALE = [0, 2, 4, 8, 12, 16, 24, 32];
const SIZES = ["12px", "14px", "20px"];

/** One landmark of a surface: the element the plan's surface inventory names there, drawn (the
 *  default), or only in the page (`attached`: today's sidebar, folded to a line from 761 to
 *  1279 px, an accepted departure of the rulings), or in the window (`in view`: a document
 *  opened at its block). */
interface Landmark {
  selector: string;
  state?: "attached" | "in view";
}

/** One surface of R1: how it is opened, and its landmarks at a width. */
interface Surface {
  landmarks: (width: number) => Landmark[];
  name: string;
  /** Opens the surface at the window's width, and waits for what today's page draws there. */
  open: () => Promise<void>;
}

/** Every surface of R1 (the plan's surface inventory), as `seedR1Shapes` made them, which each
 *  audit reads and the inventory row holds to its landmarks. A card's landmark is its head inside
 *  it, which asserts both: below 768 px the Inbox's reading view draws the card's own actions
 *  line as its head, the strip above holding the kind and the title (R2's heights), and an ask
 *  block's card draws no head, since the block's own frame draws the kind and the question (the
 *  design's 9.1). */
function surfaces(page: Page, seeds: R1Seeds): Surface[] {
  const { anchored, approval, approvalOfTwo, decision, question, root } = seeds;
  const head = "[data-ask-card-head]";
  const paneHead = (card: string, width: number) =>
    `${card} :is(${width < 768 ? `${head}, [data-ask-card-actions]` : head})`;
  const sidebar = (width: number): Landmark[] =>
    width > 760 && width < 1280
      ? [
          { selector: "[data-issue-sidebar]", state: "attached" },
          { selector: "[data-sidebar-fold]" },
        ]
      : [{ selector: "[data-issue-sidebar]" }];
  const issuePage = async (address: string) => {
    await page.goto(address);
    await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  };
  const pane = '[data-testid="inbox-pane"]';
  const block = `[data-dispatch-ask-block="${decision.blockId}"]`;
  return [
    {
      landmarks: (width) => [
        { selector: "[data-inbox-row]" },
        { selector: width < 768 ? "[data-inbox-phone-bar]" : "[data-inbox-bar]" },
      ],
      name: "the Inbox list",
      open: async () => {
        await page.goto("/?assignee=everyone");
        await expect(
          page.locator(`[data-inbox-row="${question.askId}"]`).filter({ visible: true }).first()
        ).toBeVisible();
      },
    },
    {
      landmarks: (width) => [{ selector: paneHead(`[data-ask-card="${question.askId}"]`, width) }],
      name: "the reading pane on a question",
      open: () => openInboxItem(page, question.askId),
    },
    // An approval request stands in the card's frame, with its head, once build (c) draws it so.
    ...[approval, approvalOfTwo].map(
      (seed, index): Surface => ({
        landmarks: (width) => [
          {
            selector: paneHead(
              `[data-ask-card="${seed.askId}"]:has([data-testid="pane-approval-question"])`,
              width
            ),
          },
        ],
        name:
          index === 0
            ? "the reading pane on an approval"
            : "the reading pane on an approval of two documents",
        open: () => openInboxAt(page, seed.askId, page.getByTestId("pane-approval-question")),
      })
    ),
    {
      landmarks: () => [{ selector: `${pane} ${block}`, state: "in view" }],
      name: "the reading pane on a decision block",
      open: () => openInboxAt(page, decision.askId, page.locator(`${pane} ${block}`).first()),
    },
    {
      landmarks: () => [{ selector: `[data-testid="inbox-drawer"] [data-ask-card] ${head}` }],
      name: "the Inbox drawer",
      open: async () => {
        await issuePage(`/issues/${root}`);
        await page.waitForLoadState("networkidle");
        await page.keyboard.press("i");
        await expect(
          page.locator('[data-testid="inbox-drawer"] [data-inbox-row]').first()
        ).toBeVisible();
      },
    },
    {
      landmarks: () => [
        { selector: `[data-thread-record] [data-ask-card="${question.askId}"] ${head}` },
      ],
      name: "Threads",
      open: async () => {
        await page.goto(`/issues/${question.issueKey}/threads/${question.askId}?issue_page=new`);
        await expect(page.locator("[data-thread-record]").first()).toBeVisible();
      },
    },
    {
      landmarks: (width) => [{ selector: "[data-issue-header]" }, ...sidebar(width)],
      name: "today's issue page",
      open: () => issuePage(`/issues/${root}`),
    },
    {
      landmarks: () => [
        { selector: "[data-issue-header]" },
        { selector: `[data-ask-card="${question.askId}"] ${head}` },
      ],
      name: "today's Conversation",
      open: () => issuePage(`/issues/${question.issueKey}/conversation`),
    },
    {
      landmarks: (width) => [{ selector: "[data-issue-header]" }, ...sidebar(width)],
      name: "the new issue page",
      open: () => issuePage(`/issues/${root}?issue_page=new`),
    },
    ...["", "?issue_page=new"].map(
      (query): Surface => ({
        landmarks: () => [{ selector: `[data-ask-card="${question.askId}"] ${head}` }],
        name: query === "" ? "today's Dashboard" : "the new page's Dashboard",
        open: () => issuePage(`/issues/${question.issueKey}/dashboard${query}`),
      })
    ),
    {
      landmarks: () => [
        { selector: `[data-margin-item="${anchored.askId}"] [data-ask-card] ${head}` },
      ],
      name: "a document's comments margin",
      open: async () => {
        await issuePage(`/issues/${anchored.issueKey}/spec`);
        await expect(page.locator(`[data-margin-item="${anchored.askId}"]`).first()).toBeAttached();
        // Below 1280 px the margin is a sheet at the foot of the screen, folded until the reader
        // opens it with its toggle; from 1280 px up it is a column, with no toggle.
        const sheet = page.getByTestId("margin-sheet");
        const toggle = sheet.getByRole("button", { name: /^Open review panel/ });
        if ((await toggle.count()) > 0) {
          await toggle.click();
          await expect(sheet).toHaveAttribute("data-expanded", "true");
        }
      },
    },
    {
      landmarks: () => [{ selector: `${block} [data-ask-card]` }],
      name: "an ask block in a document",
      open: async () => {
        await page.goto(`/issues/${decision.issueKey}/artifacts/${decision.documentSlug}`);
        await expect(page.locator(block).first()).toBeVisible();
      },
    },
  ];
}

/** Opens `surface` and waits until the page has gone quiet, so that what it draws is read whole:
 *  a page still loading draws neither the header nor the card, and so holds no box to read. */
async function settle(page: Page, surface: Surface): Promise<void> {
  await surface.open();
  await page.waitForLoadState("networkidle");
}

/** How long a surface that has loaded and gone quiet is given to draw a landmark: one it has not
 *  drawn by then it does not draw, and each landmark a build has still to draw would otherwise
 *  hold the row for the whole of an expectation's wait. */
const LANDMARK_WAIT = 3_000;

test("audit: the audits open every surface of R1 @phone", async ({ page }) => {
  // Fourteen surfaces at each of three widths, each loaded and let go quiet, and each landmark a
  // build has still to draw waits LANDMARK_WAIT: five times the work of a row of the budget.
  test.setTimeout(300_000);
  const seeds = await seedR1Shapes();
  for (const width of widths()) {
    await at(page, width);
    for (const surface of surfaces(page, seeds)) {
      await settle(page, surface);
      for (const { selector, state } of surface.landmarks(width)) {
        const named = `${surface.name} at ${width} px: ${selector}`;
        if (state === "attached") {
          const landmark = page.locator(selector).first();
          await expect.soft(landmark, named).toBeAttached({ timeout: LANDMARK_WAIT });
          continue;
        }
        // A page may hold a copy it does not draw (a fold, a sheet), so the drawn copy is read.
        const landmark = page.locator(selector).filter({ visible: true }).first();
        if (state === "in view") {
          await expect.soft(landmark, named).toBeInViewport({ timeout: LANDMARK_WAIT });
        } else {
          await expect.soft(landmark, named).toBeVisible({ timeout: LANDMARK_WAIT });
        }
      }
    }
  }
});

/** A script check of the design's Part 5 (22.3) that reads every element of the audited parts. */
type ScriptCheck = "dots" | "glued" | "icons" | "overflow" | "spacing" | "type";

/** What `check` finds off the design language in the parts the audits read (`AUDITED`): one line
 *  for each element, naming it, the part of the page it stands in and the value it breaks the
 *  rule with; the same line found more than once says how many times. */
async function findings(page: Page, check: ScriptCheck): Promise<string[]> {
  return page.evaluate(
    ({ check, controls, roots, scale, sizes }) => {
      const counts = new Map<string, number>();
      const report = (line: string) => counts.set(line, (counts.get(line) ?? 0) + 1);
      // What a screen reader alone reads stands in a 1 px box that clips it (`sr-only`): it is in
      // the page but draws nothing, and nor does anything inside it.
      const hidden = new Map<Element, boolean>();
      const clipped = (element: Element | null): boolean => {
        if (element === null) return false;
        const known = hidden.get(element);
        if (known !== undefined) return known;
        const box = element.getBoundingClientRect();
        const own =
          box.width <= 1 && box.height <= 1 && getComputedStyle(element).overflow !== "visible";
        const answer = own || clipped(element.parentElement);
        hidden.set(element, answer);
        return answer;
      };
      const drawn = (element: Element) => element.getClientRects().length > 0 && !clipped(element);
      const parts = [
        "[data-ask-card-head]",
        "[data-ask-card-actions]",
        "[data-thread-head]",
        "[data-reply]",
        "[data-sidebar-row]",
        "[data-inbox-row]",
        "[data-inbox-bar]",
        "[data-inbox-phone-bar]",
        "[data-header-status]",
        "[data-issue-header]",
        "[data-issue-sidebar]",
        "[data-ask-body]",
        "[data-ask-card]",
      ];
      // An element as the reader of a failure finds it: its tag, its first two data, role or
      // label attributes (else its first classes), its first words, and the part it stands in.
      const nameOf = (element: Element) => {
        const marks = [...element.attributes]
          .filter(
            ({ name }) => name.startsWith("data-") || name === "role" || name === "aria-label"
          )
          .slice(0, 2)
          .map(({ name, value }) =>
            value === "" ? `[${name}]` : `[${name}="${value.slice(0, 24)}"]`
          )
          .join("");
        const classes =
          marks === ""
            ? [...element.classList]
                .slice(0, 3)
                .map((token) => `.${token}`)
                .join("")
            : "";
        const words = (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 32);
        const part = element.parentElement?.closest(parts.join(", "));
        const partName = parts.find((selector) => part?.matches(selector) === true);
        return `${element.tagName.toLowerCase()}${marks}${classes}${words === "" ? "" : ` "${words}"`}${partName === undefined ? "" : ` in ${partName}`}`;
      };
      const tops = [...document.querySelectorAll(roots)].filter(
        (root) => (root.parentElement?.closest(roots) ?? null) === null
      );
      const elements = new Set<Element>();
      for (const root of tops) {
        elements.add(root);
        for (const element of root.querySelectorAll("*")) elements.add(element);
      }
      const range = document.createRange();

      if (check === "spacing") {
        const properties = [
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
        ] as const;
        for (const element of elements) {
          if (!drawn(element)) continue;
          const style = getComputedStyle(element);
          for (const [property, side] of properties) {
            // A margin Tailwind sets to `auto` pushes the element to the line's end: its used
            // width is the room left, not a step of the scale.
            const auto =
              side !== "" &&
              (element.classList.contains(`m${side}-auto`) ||
                element.classList.contains(`m${side === "l" || side === "r" ? "x" : "y"}-auto`));
            const value = style[property];
            if (auto || value === "normal" || value === "auto") continue;
            if (!scale.includes(Math.abs(Math.round(Number.parseFloat(value))))) {
              report(`${nameOf(element)}: ${property} ${value}`);
            }
          }
        }
      }

      if (check === "type") {
        for (const element of elements) {
          const text = [...element.childNodes].some(
            (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
          );
          if (!text || !drawn(element)) continue;
          const size = getComputedStyle(element).fontSize;
          if (!sizes.includes(size)) report(`${nameOf(element)}: font-size ${size}`);
        }
      }

      if (check === "icons") {
        for (const element of elements) {
          if (!(element instanceof SVGSVGElement) || element.ownerSVGElement !== null) continue;
          if (!drawn(element)) continue;
          const box = element.getBoundingClientRect();
          const width = Math.round(box.width);
          const height = Math.round(box.height);
          // Rule 1's named marks: the 20 px kind mark and an avatar.
          const named =
            width === 20 &&
            height === 20 &&
            element.closest("[data-ask-kind], [data-avatar], [class*='avatar' i]") !== null;
          if ((width !== 16 || height !== 16) && !named) {
            report(`${nameOf(element)}: ${width} by ${height} px`);
          }
        }
      }

      if (check === "glued") {
        // A space, or a punctuation mark: "·", "…", a comma, a bracket, a dash.
        const spaced = /[\s\p{P}]/u;
        for (const root of tops) {
          let before: { node: Node; rect: DOMRect; text: string } | undefined;
          const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const text = node.textContent ?? "";
            const parent = node.parentElement;
            if (text.trim() === "" || parent === null || !drawn(parent)) continue;
            if (parent.closest("svg, option, script, style, textarea") !== null) continue;
            range.selectNodeContents(node);
            const rects = [...range.getClientRects()].filter(
              (rect) => rect.width > 0 && rect.height > 0
            );
            const first = rects.at(0);
            const last = rects.at(-1);
            if (first === undefined || last === undefined) continue;
            // Two text nodes side by side in one element draw one run of words (React writes
            // `P{priority}` as "P" and "1"): two runs meet only at an element's edge.
            if (before !== undefined && node.previousSibling !== before.node) {
              const gap = first.left - before.rect.right;
              const shared =
                Math.min(first.bottom, before.rect.bottom) - Math.max(first.top, before.rect.top);
              const oneLine = shared > Math.min(first.height, before.rect.height) / 2;
              if (
                oneLine &&
                Math.abs(gap) < 2 &&
                !spaced.test(before.text.slice(-1)) &&
                !spaced.test(text.charAt(0))
              ) {
                report(
                  `"${before.text.trim().slice(-24)}" and "${text.trim().slice(0, 24)}" drawn ${gap.toFixed(1)} px apart: ${nameOf(parent)}`
                );
              }
            }
            before = { node, rect: last, text };
          }
        }
      }

      if (check === "dots") {
        // The source line of each ask body and of an approval, each reply's byline and each
        // sidebar value. A body's source line and a reply's byline are the line that holds its
        // time; a body's own time stands outside the replies of its thread.
        const lines = new Set<Element>();
        for (const element of elements) {
          if (element.matches("[data-approval-source]")) lines.add(element);
          if (element.matches("[data-sidebar-row]") && element.lastElementChild !== null) {
            lines.add(element.lastElementChild);
          }
          if (element.matches("[data-reply], [data-ask-body]")) {
            const reply = element.matches("[data-reply]");
            const time = [...element.querySelectorAll("time")].find(
              (each) => reply || each.closest("[data-reply]") === null
            );
            const line = time?.closest("p, div");
            if (line !== null && line !== undefined && element.contains(line)) lines.add(line);
          }
        }
        for (const line of lines) {
          const characters: { character: string; rect: DOMRect }[] = [];
          const walker = document.createTreeWalker(line, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            const parent = node.parentElement;
            if (parent === null || parent.closest("svg") !== null || !drawn(parent)) continue;
            const text = node.textContent ?? "";
            for (let index = 0; index < text.length; index += 1) {
              if (text.charAt(index).trim() === "") continue;
              range.setStart(node, index);
              range.setEnd(node, index + 1);
              const rect = [...range.getClientRects()].find(
                (each) => each.width > 0 && each.height > 0
              );
              if (rect !== undefined) characters.push({ character: text.charAt(index), rect });
            }
          }
          // The line boxes: the characters whose middles stand within 6 px of each other.
          const boxes: { members: typeof characters; middle: number }[] = [];
          for (const each of characters) {
            const middle = each.rect.top + each.rect.height / 2;
            const box = boxes.find((candidate) => Math.abs(candidate.middle - middle) < 6);
            if (box === undefined) boxes.push({ members: [each], middle });
            else box.members.push(each);
          }
          boxes.sort((one, other) => one.middle - other.middle);
          for (const [index, { members }] of boxes.entries()) {
            members.sort((one, other) => one.rect.left - other.rect.left);
            if (members.at(0)?.character === "·") {
              report(`${nameOf(line)}: line ${index + 1} starts with "·"`);
            }
            if (members.at(-1)?.character === "·") {
              report(`${nameOf(line)}: line ${index + 1} ends with "·"`);
            }
          }
        }
      }

      if (check === "overflow") {
        // How far right what an element draws reaches: its drawn children, their own drawn
        // content where they let it overflow, and its words. The scroll width counts a design
        // control's touch target too, an invisible `::after` of at least 44 by 44 px centred on
        // it (styles.css), which draws nothing, so the reach is read from what is drawn.
        const reach = (element: Element): number => {
          let right = Number.NEGATIVE_INFINITY;
          for (const child of element.childNodes) {
            if (child instanceof Element) {
              const contents = getComputedStyle(child).display === "contents";
              if (!contents && !drawn(child)) continue;
              if (!contents) right = Math.max(right, child.getBoundingClientRect().right);
              if (child instanceof SVGElement) continue;
              if (contents || getComputedStyle(child).overflowX === "visible") {
                right = Math.max(right, reach(child));
              }
            } else if (
              child.nodeType === Node.TEXT_NODE &&
              (child.textContent ?? "").trim() !== ""
            ) {
              range.selectNodeContents(child);
              for (const rect of range.getClientRects()) right = Math.max(right, rect.right);
            }
          }
          return right;
        };
        for (const element of elements) {
          if (element instanceof SVGElement || !drawn(element)) continue;
          if (element.scrollWidth - element.clientWidth <= 1) continue;
          const edge = element.getBoundingClientRect().left + element.clientLeft;
          const over = Math.round(reach(element) - (edge + element.clientWidth));
          if (over <= 1) continue;
          const style = getComputedStyle(element);
          // A cut line: it ends in "…", and its whole text is its tooltip (rule 4), on the line
          // itself, around it, or on what it holds.
          const words = (element.textContent ?? "").replace(/\s+/g, " ").trim();
          const tooltips = [element.closest("[title]"), ...element.querySelectorAll("[title]")]
            .map((each) => (each?.getAttribute("title") ?? "").replace(/\s+/g, " "))
            .filter((tooltip) => tooltip.includes(words));
          if (
            style.textOverflow === "ellipsis" &&
            style.overflowX !== "visible" &&
            words !== "" &&
            tooltips.length > 0
          ) {
            continue;
          }
          // A code block that scrolls in its own box (rule 10).
          const code = element.closest("pre");
          if (code !== null && ["auto", "scroll"].includes(getComputedStyle(code).overflowX)) {
            continue;
          }
          // A head row may lend its last control the 8 px optical margin of rule 1, no more.
          const last = [...element.querySelectorAll(controls)].filter(drawn).at(-1);
          if (over <= 8 && last !== undefined) {
            const lastRight = Math.max(last.getBoundingClientRect().right, reach(last));
            if (lastRight >= edge + element.clientWidth + over - 0.5) continue;
          }
          report(
            `${nameOf(element)}: draws ${over} px past its box ${element.clientWidth} px wide`
          );
        }
      }

      const found = [...counts].map(([line, count]) =>
        count === 1 ? line : `${line} (${count} times)`
      );
      return found.length > 40 ? [...found.slice(0, 40), `and ${found.length - 40} more`] : found;
    },
    { check, controls: CONTROLS, roots: AUDITED, scale: SCALE, sizes: SIZES }
  );
}

/** The script checks that read every element of the audited parts: c-quality's gap and text-size
 *  audits, and the four of the plan's "Part 5's script checks, all of them". */
const SCRIPT_CHECKS = [
  ["audit: every gap and padding is on the spacing scale", "spacing"],
  ["audit: every text size is one of the design language's", "type"],
  ["audit: every icon is 16 px", "icons"],
  ["audit: no two words are drawn with no space between them", "glued"],
  ["audit: no byline line starts or ends with a middle dot", "dots"],
  ["audit: no box's content runs past its own box", "overflow"],
] as const;

for (const width of WIDTHS) {
  // The audits at 390 px run on the phone project too, with touch (c-quality: "with touch at
  // 390 px").
  const tags = width === 390 ? " @phone" : "";
  test(`audit: every control's height is the design language's control height for its width at ${width}${tags}`, async ({
    page,
  }) => {
    // Fourteen surfaces, each loaded and let go quiet before it is read.
    test.slow();
    const seeds = await seedR1Shapes();
    await at(page, width);
    const touch = test.info().project.use.hasTouch === true;
    for (const surface of surfaces(page, seeds)) {
      await settle(page, surface);
      const off = (await controlsOf(page, AUDITED_CONTROLS))
        .filter((control) => control.height !== controlHeight(width))
        .map((control) => `${control.name}: ${control.height} px`);
      expect
        .soft(off, `${surface.name} at ${width} px: controls not ${controlHeight(width)} px tall`)
        .toEqual([]);
      // With touch, each control's hit target is read apart: at least 44 by 44 px.
      if (touch) {
        expect
          .soft(
            await hitTargetsOf(page, AUDITED_CONTROLS),
            `${surface.name} at ${width} px: presses beside a control that miss it`
          )
          .toEqual([]);
      }
    }
  });

  for (const [title, check] of SCRIPT_CHECKS) {
    test(`${title} at ${width}${tags}`, async ({ page }) => {
      // Fourteen surfaces, each loaded and let go quiet before it is read.
      test.slow();
      const seeds = await seedR1Shapes();
      await at(page, width);
      for (const surface of surfaces(page, seeds)) {
        await settle(page, surface);
        expect.soft(await findings(page, check), `${surface.name} at ${width} px`).toEqual([]);
      }
    });
  }

  test(`audit: no surface scrolls sideways at ${width}${tags}`, async ({ page }) => {
    // Fourteen surfaces, each loaded and let go quiet before it is read.
    test.slow();
    const seeds = await seedR1Shapes();
    await at(page, width);
    for (const surface of surfaces(page, seeds)) {
      await settle(page, surface);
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
