import { createMessage } from "./api";
import { seedReplyNesting } from "./issue-layout-seed";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

interface Look {
  readonly details?: number;
  readonly hasTouch: boolean;
  readonly px: number;
  readonly width: number;
}

const LOOKS: readonly Look[] = [
  { hasTouch: false, px: 16, width: 1440 },
  { hasTouch: true, px: 16, width: 1280 },
  { hasTouch: true, px: 16, width: 390 },
  { hasTouch: true, px: 16, width: 1024 },
  { details: 280, hasTouch: false, px: 16, width: 1440 },
  { details: 280, hasTouch: true, px: 16, width: 1440 },
  { details: 280, hasTouch: false, px: 32, width: 1440 },
  { details: 280, hasTouch: true, px: 32, width: 1440 },
];

async function font(page: Page, px: number): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: px } });
}

async function withLook(
  browser: Browser,
  look: Look,
  body: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", {
    hasTouch: look.hasTouch,
    viewport: { height: 900, width: look.width },
  });
  try {
    await withIssuePage(context, "alice");
    if (look.details !== undefined) {
      await context.addInitScript((margin) => {
        localStorage.setItem("dispatch.shell.margin-width:alice", String(margin));
      }, look.details);
    }
    await body(await context.newPage());
  } finally {
    await context.close();
  }
}

const HISTORY = "[data-testid=issue-history] button:has([data-history-left])";

async function read(page: Page, number: string | undefined): Promise<string> {
  return page.evaluate(
    ({ number, selector }) => {
      const button = [...document.querySelectorAll<HTMLElement>(selector)].find((one) =>
        one.checkVisibility()
      );
      if (button === undefined) return "NOTHING DRAWN";
      button.scrollIntoView({ block: "center" });
      const mark = button.querySelector("[data-history-left]")?.firstChild as Text | null;
      const held = mark?.data ?? "";
      if (number !== undefined && mark) mark.data = number;
      const history = button.closest("[data-testid=issue-history]") as HTMLElement;
      const box = history.getBoundingClientRect();
      const at = button.getBoundingClientRect();
      const style = getComputedStyle(button);
      const before = getComputedStyle(button, "::before");
      const drawn = before.position === "absolute" && before.content !== "none";
      const own = Math.max(at.height, drawn ? Number.parseFloat(before.height) || 0 : 0);
      const x = at.left + at.width / 2;
      const y = at.top + at.height / 2;
      const within = history.parentElement?.parentElement ?? document.body;
      const meets = (across: number, down: number) => {
        const over = (other: DOMRect) =>
          Math.min(x + across / 2, other.right) - Math.max(x - across / 2, other.left) > 0.5 &&
          Math.min(y + down / 2, other.bottom) - Math.max(y - down / 2, other.top) > 0.5;
        const met = new Set<string>();
        for (const control of within.querySelectorAll("button, a[href], input, textarea")) {
          if (control === button || !control.checkVisibility()) continue;
          if (over(control.getBoundingClientRect())) {
            met.add(`control ${(control.textContent ?? "").trim().slice(0, 20)}`);
          }
        }
        const walker = document.createTreeWalker(within, NodeFilter.SHOW_TEXT);
        const range = document.createRange();
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const parent = node.parentElement;
          if (button.contains(node) || (node.textContent ?? "").trim() === "") continue;
          if (parent === null || !parent.checkVisibility() || parent.closest(".sr-only")) continue;
          range.selectNodeContents(node);
          if ([...range.getClientRects()].some(over)) {
            met.add(`words ${(node.textContent ?? "").trim().slice(0, 20)}`);
          }
        }
        return [...met].join("; ");
      };
      const line = [
        `"${button.textContent}"`,
        `${at.width.toFixed(1)}x${at.height.toFixed(1)}`,
        `left ${(at.left - box.left).toFixed(1)} under end ${(box.bottom - at.bottom).toFixed(1)}`,
        `history ${box.width.toFixed(1)}x${box.height.toFixed(1)}`,
        `past ${(at.right - box.right).toFixed(1)}`,
        `press ${own.toFixed(1)}`,
        `meets [${meets(at.width, own)}]`,
        `meets at 44 [${meets(Math.max(44, at.width), Math.max(44, own))}]`,
        `meets at 200 [${meets(at.width, 200) === "" ? "" : "yes"}]`,
        `${style.fontSize}/${style.lineHeight} ${style.fontWeight} ${style.color} ${style.textDecorationLine} ${style.cursor} opacity ${style.opacity}`,
      ].join(" | ");
      if (mark) mark.data = held;
      return line;
    },
    { number, selector: HISTORY }
  );
}

test("ZZ the history", async ({ browser }) => {
  test.setTimeout(900_000);
  test.info().annotations.push({ type: "measure", description: "4" });
  const readings: string[] = [];
  const seeded = await seedReplyNesting();
  for (let index = 0; index < 30; index += 1) {
    await createMessage(
      seeded.key,
      { body: `Message ${index}` },
      { actor: { id: "legion-daemon:CORE", kind: "session" }, as: "agent" }
    );
  }
  for (const look of LOOKS) {
    const where = `w${look.width} ${look.hasTouch ? "touch" : "mouse"} d${look.details ?? "-"} f${look.px}`;
    await withLook(browser, look, async (page) => {
      await font(page, look.px);
      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      const more = page.locator(HISTORY).filter({ visible: true }).first();
      await more.waitFor({ timeout: 20_000 });
      await page.evaluate(() => document.fonts.ready.then(() => undefined));
      for (const number of [undefined, "9", "1234", "12+"]) {
        readings.push(`ZZ ${where} | ${await read(page, number)}`);
      }
      if (look.width === 1440 && look.details === undefined) {
        await page.emulateMedia({ colorScheme: "dark" });
        await page.waitForTimeout(1500);
        readings.push(`ZZ ${where} dark | ${await read(page, undefined)}`);
        await page.emulateMedia({ colorScheme: "light" });
        await page.waitForTimeout(1500);
        await more.hover();
        readings.push(`ZZ ${where} hover | ${await read(page, undefined)}`);
        await page.mouse.move(0, 0);
        await page.keyboard.press("Shift");
        await more.focus();
        readings.push(
          `ZZ ${where} focus | ${await more.evaluate((button) => {
            const { outlineColor, outlineOffset, outlineStyle, outlineWidth } =
              getComputedStyle(button);
            return `${button.matches(":focus-visible")} ${outlineStyle} ${outlineWidth} ${outlineOffset} ${outlineColor}`;
          })}`
        );
        readings.push(`ZZ ${where} name | ${(await more.ariaSnapshot()).split("\n")[0]}`);
      }
    }).catch((error: unknown) => {
      readings.push(`ZZ ${where} | FAILED ${String(error).slice(0, 200)}`);
    });
  }
  expect(readings.join("\n")).toBe("");
});
