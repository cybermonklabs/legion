import { createIssue, createMessage, recordCheckResult } from "./api";
import { seedReplyNesting, seedWholeIssue } from "./issue-layout-seed";
import { HEAD_SHA, PROJECT } from "./issue-layout-seed-support";
import { gotoIssue, openDetails } from "./issue-page";
import { phase } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { asRecorder } from "./issue-page-v";
import { expect, type Page, test } from "./test";

const readings: string[] = [];

async function font(page: Page, px: number): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: px } });
}

async function read(page: Page, where: string, selector: string, room: string): Promise<void> {
  for (const number of [undefined, "1,234"]) {
    const lines = await page.evaluate(
      ({ number, room, selector }) => {
        const all = [...document.querySelectorAll<HTMLElement>(selector)].filter((one) =>
          one.checkVisibility()
        );
        return all.slice(0, 2).map((button) => {
          const mark = button.querySelector("[data-author-text]");
          const held = mark?.textContent ?? "";
          if (number !== undefined && mark !== null && mark.firstChild !== null) {
            (mark.firstChild as Text).data = number;
          }
          const holder = button.closest(room) as HTMLElement;
          const style = getComputedStyle(holder);
          const box = holder.getBoundingClientRect();
          const right = box.right - Number.parseFloat(style.paddingRight);
          const at = button.getBoundingClientRect();
          let scroller: HTMLElement | null = button.parentElement;
          while (scroller !== null && getComputedStyle(scroller).overflowX === "visible") {
            scroller = scroller.parentElement;
          }
          const words = document.createRange();
          words.selectNodeContents(button);
          const drawn = words.getBoundingClientRect();
          const line = [
            `"${button.textContent}"`,
            `${at.width.toFixed(1)}x${at.height.toFixed(1)}`,
            `room ${(right - at.left).toFixed(1)}`,
            `over ${(Math.max(at.right, drawn.right) - right).toFixed(1)}`,
            `scroller ${scroller?.tagName ?? "none"} ${scroller === null ? 0 : scroller.scrollWidth - scroller.clientWidth}`,
            `page ${document.documentElement.scrollWidth - document.documentElement.clientWidth}`,
          ].join(" | ");
          if (mark !== null && mark.firstChild !== null) (mark.firstChild as Text).data = held;
          return line;
        });
      },
      { number, room, selector }
    );
    for (const line of lines.length === 0 ? ["NOTHING DRAWN"] : lines) {
      readings.push(`${where} | ${line}`);
    }
  }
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

test("ZZ the check's line", async ({ browser }) => {
  test.setTimeout(600_000);
  readings.length = 0;
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    for (const nth of [1, 2]) {
      await recordCheckResult(
        seeded.key,
        {
          check: seeded.checks.passed,
          commit: HEAD_SHA,
          failed: 0,
          negative_control: "Removed the row's state and the run failed.",
          observed: `${nth} passed`,
          role: "tester",
          run: "bun run e2e -- e2e/issue-page-v.e2e.ts",
          surface: "browser",
          verdict: "pass",
        },
        asRecorder
      );
    }
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    for (const px of [16, 32]) {
      for (const one of SHAPES) {
        const where = await shape(page, one, px, () => openPreset(page, seeded.key, "verification"));
        await page.locator("[data-verification-earlier]").first().waitFor();
        await read(page, `${where} check`, "[data-verification-earlier]", "[class*='py-[11px]']");
      }
    }
  });
  expect(readings.join("\n")).toBe("");
});

test("ZZ the deeper branch", async ({ browser }) => {
  test.setTimeout(600_000);
  readings.length = 0;
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    for (const px of [16, 32]) {
      for (const one of SHAPES) {
        const where = await shape(page, one, px, async () => {
          await gotoIssue(page, `/issues/${seeded.key}/conversation`);
          const folds = page
            .locator("[data-node-row]")
            .getByRole("button", { exact: true, name: "Unfold" });
          await page.locator("[data-node-row]").first().waitFor();
          for (let pressed = 0; pressed < 20 && (await folds.count()) > 0; pressed += 1) {
            await folds.first().click();
          }
        });
        await page.locator("[data-branch-more]").first().waitFor({ timeout: 10_000 }).catch(() => undefined);
        await read(page, `${where} branch`, "[data-branch-more] button", "[data-branch-more]");
      }
    }
  });
  expect(readings.join("\n")).toBe("");
});

const LISTS = [
  { details: 280, width: 1440 },
  { details: 384, width: 1440 },
  { details: undefined, width: 360 },
] as const;

test("ZZ the history", async ({ browser }) => {
  test.setTimeout(600_000);
  readings.length = 0;
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    for (let index = 0; index < 30; index += 1) {
      await createMessage(
        seeded.key,
        { body: `Message ${index}` },
        { actor: { id: "legion-daemon:CORE", kind: "session" }, as: "agent" }
      );
    }
    for (let index = 0; index < 23; index += 1) {
      await createIssue({ blocked_by: [seeded.key], force: true, project: PROJECT, title: `Waits ${index}` });
    }
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    for (const px of [16, 32]) {
      for (const one of LISTS) {
        const where = await shape(page, one, px, () =>
          gotoIssue(page, `/issues/${seeded.key}/activity`)
        );
        const more = page.locator("[data-testid=issue-history] button:has([data-history-left])");
        await more.waitFor({ timeout: 15_000 }).catch(() => undefined);
        await read(
          page,
          `${where} history`,
          "[data-testid=issue-history] button:has([data-history-left])",
          "[data-testid=issue-history]"
        );
        await read(
          page,
          `${where} blocks`,
          "[data-details-property=Blocks] button:has([data-author-text])",
          "[data-details-property=Blocks]"
        );
      }
    }
  });
  expect(readings.join("\n")).toBe("");
});
