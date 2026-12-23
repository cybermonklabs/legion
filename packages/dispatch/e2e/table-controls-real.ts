import { expect, type Locator, type Page } from "@playwright/test";
import { seedAgents } from "./agents";
import { seedDeliveryFixture } from "./delivery-seed";
import { functionInPage } from "./function-in-page";
import { sql } from "./psql";
import { MORE_CHIPS } from "./table-controls";

export const DELIVERY_WINDOW = "from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";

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

export function chipNames(within: Locator): Promise<string[]> {
  return within
    .getByRole("button", { name: /^Remove .* filter$/ })
    .evaluateAll((all) => all.map((chip) => chip.getAttribute("aria-label") ?? ""));
}

export function cutInChipsLine(row: Element, shown: typeof shownOf): string[] {
  const line = row.lastElementChild;
  return [...(line?.querySelectorAll("a[href], button") ?? [])].flatMap((control) => {
    const reading = shown(control);
    if (reading.shown >= reading.width - 1) return [];
    const name = (control.getAttribute("aria-label") ?? control.textContent ?? "").trim();
    return [`"${name}" (${Math.round(reading.shown)} of ${Math.round(reading.width)}px shown)`];
  });
}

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
  const shown = await functionInPage(row.page(), shownOf);
  const cut = await row.evaluate(cutInChipsLine, shown);
  expect(cut, `${where}: the chips line cuts ${cut.join(", ")}`).toEqual([]);
  return { left, line: await chipNames(row) };
}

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

export const WHEEL_STILL_FRAMES = 3;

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

export async function focusedRowOf(page: Page, rowAttribute: string): Promise<string | null> {
  return page.evaluate(
    (attribute) =>
      document.activeElement?.closest(`[${attribute}]`)?.getAttribute(attribute) ?? null,
    rowAttribute
  );
}
