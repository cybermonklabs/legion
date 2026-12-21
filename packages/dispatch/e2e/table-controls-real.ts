/** Live seeds and control measurements shared by the two real-stack table-controls specs. */
import { expect, type Locator, type Page } from "@playwright/test";
import { seedAgents } from "./agents";
import { seedDeliveryFixture } from "./delivery-seed";
import { functionInPage } from "./function-in-page";
import { sql } from "./psql";
import { MORE_CHIPS } from "./table-controls";

/** The window the delivery fixture's two pull requests were merged in, with the list drawn. */
export const DELIVERY_WINDOW = "from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";

/** The seed the Agents and Delivery surfaces are read over.
 *
 *  The Delivery page's freshness rows are pinned to the verdict a reconcile pass reaches here,
 *  as `delivery.e2e.ts` and `review-seed.ts` pin them. The fake GitHub holds no App
 *  installation for acme/widgets, so every pass the server runs on its own five-minute tick
 *  fails with exactly the error written below, and the page's live socket carries that error to
 *  the PRs, Deploy runs and PR CI rows. Unpinned, a pass that landed between two reads moved
 *  the first row with no act of the row's own: at 1440x900 the Source freshness block grew from
 *  one line to two, 16 px to 36 px, between the narrowing's read and the panel's read, and the
 *  first row went from 681 px to 701 px. With the verdict written here, the page shows the same
 *  rows whether or not a pass has run. */
export async function seedRealStackSurfaces(): Promise<{
  deliveryQuery: string;
  issue: string;
  project: string;
}> {
  const issue = await seedAgents();
  await seedDeliveryFixture();
  await sql(
    `UPDATE delivery_settings
       SET last_error = 'the GitHub App is not installed on acme/widgets'
     WHERE singleton`
  );
  return { deliveryQuery: DELIVERY_WINDOW, issue, project: "CORE" };
}

/** The boxes of the control row `row`, the row's own among them, that a reader can scroll
 *  sideways: each whose `overflow-x` is auto or scroll and that holds more than its own width,
 *  named by its tag, its `data-` attributes and the two widths. */
export function sidewaysScrollers(row: Element): string[] {
  return [row, ...row.querySelectorAll("*")].flatMap((box) => {
    const { overflowX } = getComputedStyle(box);
    if (overflowX !== "auto" && overflowX !== "scroll") return [];
    if (box.scrollWidth <= box.clientWidth + 1) return [];
    const marks = [...box.attributes]
      .filter((mark) => mark.name.startsWith("data-"))
      .map((mark) => `[${mark.name}]`)
      .join("");
    return [`${box.tagName.toLowerCase()}${marks} (${box.scrollWidth}px in ${box.clientWidth}px)`];
  });
}

/** How much of `element` the reader can see: its box cut by every box above it that clips
 *  sideways, and by the window. */
export function shownOf(element: Element): {
  left: number;
  right: number;
  width: number;
  shown: number;
} {
  const own = element.getBoundingClientRect();
  let left = 0;
  let right = window.innerWidth;
  for (let box = element.parentElement; box !== null; box = box.parentElement) {
    if (getComputedStyle(box).overflowX === "visible") continue;
    const clip = box.getBoundingClientRect();
    left = Math.max(left, clip.left);
    right = Math.min(right, clip.right);
  }
  return {
    left: own.left,
    right: own.right,
    width: own.width,
    shown: Math.max(0, Math.min(own.right, right) - Math.max(own.left, left)),
  };
}

/** The names of the narrowings' chips `within` draws, `Remove <label> filter` as `filterChips`
 *  names each, in their order: the chips line's, or the panel's that `+N more` opens. */
export function chipNames(within: Locator): Promise<string[]> {
  return within
    .getByRole("button", { name: /^Remove .* filter$/ })
    .evaluateAll((all) => all.map((chip) => chip.getAttribute("aria-label") ?? ""));
}

/** The controls of the chips line of the control row `row` that the reader does not see whole
 *  (`shown`, `shownOf` as a handle in the page, `functionInPage`): each chip, `+N more` and Clear
 *  filters, by its name. */
export function cutInChipsLine(row: Element, shown: typeof shownOf): string[] {
  const line = row.lastElementChild;
  return [...(line?.querySelectorAll("a[href], button") ?? [])].flatMap((control) => {
    // The chip count has settled; compare visible and full widths in one layout read.
    const reading = shown(control);
    if (reading.shown >= reading.width - 1) return [];
    const name = (control.getAttribute("aria-label") ?? control.textContent ?? "").trim();
    return [`"${name}" (${Math.round(reading.shown)} of ${Math.round(reading.width)}px shown)`];
  });
}

/** The chips line of the control row `row` once it stands for the `count` narrowings that are on:
 *  the chips it draws, by name and in their order, and how many its `+N more` names (`left`). The
 *  line is read until its chips and that number add up to `count`. A chip the line draws in part
 *  is in neither place for the reader, so a control the line cuts fails the row by its name
 *  (`cutInChipsLine`). The panel of `+N more` is not opened. */
export async function settledChipsLine(
  row: Locator,
  count: number,
  where: string
): Promise<{ left: number; line: string[] }> {
  const more = row.getByRole("button", { name: MORE_CHIPS });
  let left = 0;
  await expect
    .poll(
      async () => {
        const [line, named] = await Promise.all([
          chipNames(row),
          more.evaluateAll((all) => all.map((chip) => chip.getAttribute("aria-label") ?? "")),
        ]);
        left = Number.parseInt(named[0] ?? "0", 10);
        return line.length + left;
      },
      {
        message: `${where}: the chips line and its +N more stand for another number of chips than the ${count} narrowings that are on`,
      }
    )
    .toBe(count);
  // Every chip was drawn when the poll above passed, and the line is laid out again only when its
  // room or a chip changes size, so what it cuts is read from a settled line.
  const shown = await functionInPage(row.page(), shownOf);
  const cut = await row.evaluate(cutInChipsLine, shown);
  expect(cut, `${where}: the chips line cuts ${cut.join(", ")}`).toEqual([]);
  return { left, line: await chipNames(row) };
}

/** The chips of the `count` narrowings that are on in the control row `row`, by name and in their
 *  order: the ones its chips line draws, then the ones its `+N more` lists in the panel it opens.
 *  The line is read once it stands for them all (`settledChipsLine`), and the panel is then opened
 *  by a pointer and shut by Escape, which hands the focus back to `+N more`. Another count, or a
 *  chip drawn twice, fails the row. */
export async function chipsInLineAndPanel(
  row: Locator,
  count: number,
  where: string
): Promise<{ line: string[]; panel: string[] }> {
  const page = row.page();
  const settled = await settledChipsLine(row, count, where);
  let { line } = settled;
  let listed: string[] = [];
  if (settled.left > 0) {
    await row.getByRole("button", { name: MORE_CHIPS }).click();
    const panel = page.getByRole("dialog", { name: MORE_CHIPS });
    await expect(panel, `${where}: +N more opened no panel named for it`).toBeVisible();
    // The panel lists the chips the line leaves out in the commit that draws it, which was waited
    // for above, so the line and the panel are read here as one split of the chips.
    line = await chipNames(row);
    listed = await chipNames(panel);
    await page.keyboard.press("Escape");
    await expect(panel, `${where}: Escape left the panel of +N more open`).toHaveCount(0);
  }
  const all = [...line, ...listed];
  expect(
    `${all.length} chips, ${new Set(all).size} of them named once`,
    `${where}: the line draws ${line.join(", ")}, and the panel of +N more lists [${listed.join(", ")}]`
  ).toBe(`${count} chips, ${count} of them named once`);
  return { line, panel: listed };
}

/** What holds the keyboard focus, as a press's outcome reads: the body (the focus is lost), or
 *  the focused control's name and whether the window shows it. */
export async function focusOutcome(
  page: Page
): Promise<{ lost: boolean; label: string; inView: boolean }> {
  return page.evaluate(() => {
    const element = document.activeElement;
    if (!(element instanceof HTMLElement) || element === document.body) {
      return { lost: true, label: element?.tagName ?? "nothing", inView: false };
    }
    const box = element.getBoundingClientRect();
    return {
      lost: false,
      label: (element.getAttribute("aria-label") ?? element.textContent ?? element.tagName)
        .trim()
        .slice(0, 60),
      inView:
        box.width > 0 &&
        box.height > 0 &&
        box.bottom > 0 &&
        box.top < window.innerHeight &&
        box.right > 0 &&
        box.left < window.innerWidth,
    };
  });
}

/** How many frames running a table's box or a panel holds still before its `scrollTop` is read
 *  (`settledScrollTop`): a wheel step's scroll lands over frames, and every hand-off of a loss
 *  runs within a frame and a task of it, so a box pulled back shows within three. */
export const WHEEL_STILL_FRAMES = 3;

/** Where the keyboard focus is, read once: the focused element's tag and name, whether it is the
 *  body, whether it stands inside an element `inside` matches (a CSS selector, or none), whether
 *  its box stands wholly inside the window, and where the window stands. */
export function focusPlace(
  page: Page,
  inside?: string
): Promise<{ body: boolean; inSight: boolean; inside: boolean; name: string; scrollY: number }> {
  return page.evaluate((inside) => {
    const scrollY = Math.round(window.scrollY);
    const focused = document.activeElement;
    if (!(focused instanceof HTMLElement) || focused === document.body) {
      return { body: true, inSight: false, inside: false, name: "the body", scrollY };
    }
    const own = focused.getBoundingClientRect();
    const words = (focused.getAttribute("aria-label") || focused.textContent || "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 40);
    return {
      body: false,
      inSight:
        own.top >= -1 &&
        own.bottom <= window.innerHeight + 1 &&
        own.left >= -1 &&
        own.right <= window.innerWidth + 1,
      inside: inside !== null && focused.closest(inside) !== null,
      name: `${focused.tagName.toLowerCase()} "${words}"`,
      scrollY,
    };
  }, inside ?? null);
}

/** The row holding the keyboard focus, by the value of `rowAttribute` it carries, or null where
 *  the focus is in no such row. */
export async function focusedRowOf(page: Page, rowAttribute: string): Promise<string | null> {
  return page.evaluate(
    (attribute) =>
      document.activeElement?.closest(`[${attribute}]`)?.getAttribute(attribute) ?? null,
    rowAttribute
  );
}
