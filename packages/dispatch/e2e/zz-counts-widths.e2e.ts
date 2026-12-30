import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, openDetails } from "./issue-page";
import { phase } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { expect, type Page, test } from "./test";

const readings: string[] = [];

async function font(page: Page, px: number): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: px } });
}

async function read(page: Page, where: string): Promise<void> {
  const lines = await page.evaluate(() => {
    const boxes = [
      document.querySelector<HTMLElement>('[data-testid="desktop-margin-shell"]'),
      document.documentElement,
    ];
    return boxes.flatMap((top) => {
      if (top === null || !top.checkVisibility()) return [];
      let box: HTMLElement = top;
      for (const one of top.querySelectorAll<HTMLElement>("*")) {
        if (top !== document.documentElement && one.scrollWidth - one.clientWidth > 2 && getComputedStyle(one).overflowX !== "visible") { box = one; break; }
      }
      const over = box.scrollWidth - box.clientWidth;
      if (over <= 0) return [`${box.tagName} fits`];
      const right = box.getBoundingClientRect().left + box.clientWidth;
      const past = [...box.querySelectorAll<HTMLElement>("*")].filter((one) => {
        if (!one.checkVisibility() || one.getBoundingClientRect().right <= right + 1) return false;
        for (let at = one.parentElement; at !== null && at !== box; at = at.parentElement) {
          if (getComputedStyle(at).overflowX !== "visible") return false;
          if (getComputedStyle(at).position === "fixed") return false;
        }
        return getComputedStyle(one).position !== "fixed";
      });
      const leaves = past.filter((one) => !past.some((other) => other !== one && one.contains(other)));
      return [`${box.tagName} over ${over}`, ...leaves.slice(0, 6).map((one) => `  ${(one.getBoundingClientRect().right - right).toFixed(0)} ${one.tagName} "${(one.textContent ?? "").slice(0, 40)}" ${one.closest("[data-details-property]")?.getAttribute("data-details-property") ?? ""} in ${one.closest("section")?.getAttribute("aria-label") ?? one.closest("section")?.getAttribute("data-testid") ?? one.closest("header")?.tagName ?? ""} button ${one.closest("button") !== null}`)];
    });
  });
  for (const line of lines) readings.push(`${where} | ${line}`);
}

const SHAPES: readonly { readonly details: number | undefined; readonly width: number }[] = [
  { details: undefined, width: 800 },
  { details: undefined, width: 360 },
  { details: undefined, width: 320 },
];

async function shape(
  page: Page,
  { details, width }: (typeof SHAPES)[number],
  px: number,
  open: () => Promise<void>
): Promise<string> {
  await page.setViewportSize({ height: 900, width });
  await font(page, px);
  await page.evaluate((margin) => {
    localStorage.setItem("dispatch.shell.margin-width:alice", String(margin));
  }, details ?? 384);
  await open();
  if (details !== undefined) await openDetails(page).catch(() => readings.push("no details"));
  return `w${width} d${details ?? "-"} f${px}`;
}

test("ZZ what runs past", async ({ browser }) => {
  test.setTimeout(600_000);
  readings.length = 0;
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    for (const one of [
      { details: 280, width: 1440 },
      { details: 384, width: 1440 },
      { details: undefined, width: 360 },
    ]) {
      const where = await shape(page, one, 32, () => gotoIssue(page, `/issues/${seeded.key}/activity`));
      await page.locator("[data-testid=issue-history] [data-history-entry]").first().waitFor();
      await read(page, `${where} activity`);
    }
    for (const width of [1440, 360]) {
      const where = await shape(page, { details: undefined, width }, 32, () =>
        openPreset(page, seeded.key, "verification")
      );
      await page.locator("[data-verification-check]").first().waitFor();
      await read(page, `${where} verification`);
    }
  });
  expect(readings.join("\n")).toBe("");
});
