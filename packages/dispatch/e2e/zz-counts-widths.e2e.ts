import { createIssue, createMessage, recordCheckResult } from "./api";
import { seedReplyNesting, seedWholeIssue } from "./issue-layout-seed";
import { HEAD_SHA, PROJECT } from "./issue-layout-seed-support";
import { gotoIssue } from "./issue-page";
import { openPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { asRecorder } from "./issue-page-v";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

const LOOKS = [
  { hasTouch: false, width: 1440 },
  { hasTouch: true, width: 1280 },
] as const;

async function font(page: Page, px: number): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: px } });
}

async function withLook(
  browser: Browser,
  look: { readonly hasTouch: boolean; readonly width: number; readonly details?: number },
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

const nameOf = (look: { readonly hasTouch: boolean; readonly width: number }) =>
  `w${look.width} ${look.hasTouch ? "touch" : "mouse"}`;

async function read(
  page: Page,
  selector: string,
  room: string,
  numbers: readonly (string | undefined)[]
): Promise<string[]> {
  const lines: string[] = [];
  for (const number of numbers) {
    lines.push(
      await page.evaluate(
        ({ number, room, selector }) => {
          const button = [...document.querySelectorAll<HTMLElement>(selector)].find((one) =>
            one.checkVisibility()
          );
          if (button === undefined) return "NOTHING DRAWN";
          button.scrollIntoView({ block: "center" });
          const mark = button.querySelector("[data-author-text]")?.firstChild as Text | null;
          const held = mark?.data ?? "";
          if (number !== undefined && mark) mark.data = number;
          const holder = button.closest(room) as HTMLElement;
          const box = holder.getBoundingClientRect();
          const inner = box.right - Number.parseFloat(getComputedStyle(holder).paddingRight);
          const at = button.getBoundingClientRect();
          const style = getComputedStyle(button);
          const before = getComputedStyle(button, "::before");
          const drawn = before.position === "absolute" && before.content !== "none";
          const across = Math.max(at.width, drawn ? Number.parseFloat(before.width) || 0 : 0);
          const down = Math.max(at.height, drawn ? Number.parseFloat(before.height) || 0 : 0);
          const x = at.left + at.width / 2;
          const y = at.top + at.height / 2;
          const over = (other: DOMRect) =>
            Math.min(x + across / 2, other.right) - Math.max(x - across / 2, other.left) > 0.5 &&
            Math.min(y + down / 2, other.bottom) - Math.max(y - down / 2, other.top) > 0.5;
          const met = new Set<string>();
          let within: HTMLElement = document.body;
          for (let up = button.parentElement; up !== null; up = up.parentElement) {
            if (getComputedStyle(up).overflowY !== "visible") {
              within = up;
              break;
            }
          }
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
          const line = [
            `"${button.textContent}"`,
            `${at.width.toFixed(1)}x${at.height.toFixed(1)}`,
            `row ${box.height.toFixed(1)}`,
            `column ${(inner - at.left).toFixed(1)}`,
            `past ${(at.right - inner).toFixed(1)}`,
            `within ${within.tagName} ${within.querySelectorAll("button").length} buttons`,
            `press ${across.toFixed(1)}x${down.toFixed(1)}`,
            `meets [${[...met].join("; ")}]`,
            `${style.fontSize} ${style.fontFamily.split(",")[0]} ${style.color} ${style.textDecorationLine}`,
          ].join(" | ");
          if (mark) mark.data = held;
          return line;
        },
        { number, room, selector }
      )
    );
  }
  return lines;
}

async function readBoth(
  page: Page,
  where: string,
  selector: string,
  room: string,
  numbers: readonly (string | undefined)[]
): Promise<string[]> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  const out: string[] = [];
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const canvas = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
    await page.waitForTimeout(1500);
    const settled = await page.evaluate(
      () => `${getComputedStyle(document.body).backgroundColor} ${document.documentElement.className}`
    );
    out.push(`ZZ ${where} ${colorScheme} canvas | ${canvas} -> ${settled}`);
    const lines = await read(page, selector, room, colorScheme === "light" ? numbers : [undefined]);
    out.push(...lines.map((line) => `ZZ ${where} ${colorScheme} | ${line}`));
  }
  await page.emulateMedia({ colorScheme: "light" });
  const freed = await page.evaluate((selector) => {
    const button = [...document.querySelectorAll<HTMLElement>(selector)].find((one) =>
      one.checkVisibility()
    );
    const line = button?.closest("[class*='xl:any-pointer-coarse:min-h-11']");
    for (const name of [...(line?.classList ?? [])]) {
      if (name.startsWith("xl:any-pointer-coarse:")) line?.classList.remove(name);
    }
    return line === null || line === undefined ? "no line found" : `freed ${line.tagName}`;
  }, selector);
  out.push(
    ...(await read(page, selector, room, [undefined])).map(
      (line) => `ZZ ${where} unreserved ${freed} | ${line}`
    )
  );
  const found = page.locator(selector).filter({ visible: true }).first();
  if ((await found.count()) > 0) {
    out.push(`ZZ ${where} name | ${(await found.ariaSnapshot()).split("\n")[0]}`);
  }
  await page.emulateMedia({ colorScheme: "light" });
  return out;
}

const EARLIER = "[data-verification-earlier]";
const BRANCH = "[data-branch-more] button";
const HISTORY = "[data-testid=issue-history] button:has([data-history-left])";
const BLOCKS = "[data-details-property=Blocks] button:has([data-author-text])";

test("ZZ the check's line", async ({ browser }) => {
  test.setTimeout(900_000);
  test.info().annotations.push({ type: "measure", description: "2" });
  const readings: string[] = [];
  const seeded = await seedWholeIssue();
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
  const numbers = [undefined, "1,234"];
  for (const look of LOOKS) {
    await withLook(browser, look, async (page) => {
      await openPreset(page, seeded.key, "verification");
      await page.locator(EARLIER).first().waitFor();
      readings.push(
        ...(await readBoth(page, `${nameOf(look)} f16 check`, EARLIER, "[class*='py-[11px]']", numbers))
      );
      if (look.width === 1440 && !look.hasTouch) {
        const line = page.locator(EARLIER).first();
        await line.focus();
        const states = [await line.getAttribute("aria-expanded")];
        for (let down = 0; down < 3; down += 1) {
          await page.keyboard.down("Enter");
          states.push(await line.getAttribute("aria-expanded"));
        }
        await page.keyboard.up("Enter");
        readings.push(`ZZ held Enter on the check's line: expanded ${states.join(" -> ")}`);
      }
    });
  }
  for (const width of [] as number[]) {
    for (const px of [16, 32]) {
      await withLook(browser, { hasTouch: false, width }, async (page) => {
        await font(page, px);
        await openPreset(page, seeded.key, "verification");
        await page.locator(EARLIER).first().waitFor();
        readings.push(
          ...(await readBoth(page, `w${width} f${px} check`, EARLIER, "[class*='py-[11px]']", numbers))
        );
      });
    }
  }
  expect(readings.join("\n")).toBe("");
});

test("ZZ the deeper branch", async ({ browser }) => {
  test.setTimeout(900_000);
  test.info().annotations.push({ type: "measure", description: "2" });
  const readings: string[] = [];
  const seeded = await seedReplyNesting();
  const numbers = [undefined, "3", "1234"];
  const unfold = async (page: Page) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await page.locator("[data-node-row]").first().waitFor();
    const folds = page
      .locator("[data-node-row]")
      .getByRole("button", { exact: true, name: "Unfold" });
    await folds.first().waitFor({ timeout: 15_000 });
    for (let pressed = 0; pressed < 20 && (await folds.count()) > 0; pressed += 1) {
      await folds.first().click();
    }
    await page.locator("[data-branch-more]").first().waitFor({ timeout: 15_000 });
  };
  const reads: { look: { hasTouch: boolean; width: number }; px: number }[] = [
    ...LOOKS.map((look) => ({ look, px: 16 })),
    ...([] as number[]).flatMap((width) =>
      [16, 32].map((px) => ({ look: { hasTouch: false, width }, px }))
    ),
  ];
  for (const { look, px } of reads) {
    await withLook(browser, look, async (page) => {
      await font(page, px);
      await unfold(page)
        .then(async () => {
          readings.push(
            ...(await readBoth(
              page,
              `${nameOf(look)} f${px} branch`,
              BRANCH,
              "[data-branch-more]",
              numbers
            ))
          );
        })
        .catch((error: unknown) => {
          readings.push(`ZZ ${nameOf(look)} f${px} branch | FAILED ${String(error).slice(0, 160)}`);
        });
    });
  }
  expect(readings.join("\n")).toBe("");
});

test("ZZ the lists and the history", async ({ browser }) => {
  test.setTimeout(900_000);
  test.info().annotations.push({ type: "measure", description: "2" });
  const readings: string[] = [];
  const seeded = await seedReplyNesting();
  for (let index = 0; index < 30; index += 1) {
    await createMessage(
      seeded.key,
      { body: `Message ${index}` },
      { actor: { id: "legion-daemon:CORE", kind: "session" }, as: "agent" }
    );
  }
  for (let index = 0; index < 23; index += 1) {
    await createIssue({
      blocked_by: [seeded.key],
      force: true,
      project: PROJECT,
      title: `Waits ${index}`,
    });
  }
  const numbers = [undefined, "9", "12", "1234"];
  const reads: { look: { details?: number; hasTouch: boolean; width: number }; px: number }[] = [
    ...LOOKS.map((look) => ({ look, px: 16 })),
    { look: { details: 280, hasTouch: true, width: 1440 }, px: 16 },
  ];
  for (const { look, px } of reads) {
    await withLook(browser, look, async (page) => {
      await font(page, px);
      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      const where = `${nameOf(look)} d${look.details ?? "-"} f${px}`;
      await page.locator(HISTORY).first().waitFor({ timeout: 20_000 });
      readings.push(
        ...(await readBoth(page, `${where} history`, HISTORY, "[data-testid=issue-history]", [
          ...numbers,
          "12+",
        ]))
      );
      await page.locator(BLOCKS).first().waitFor({ timeout: 20_000 });
      readings.push(
        ...(await readBoth(page, `${where} blocks`, BLOCKS, "[data-details-property=Blocks]", numbers))
      );
    });
  }
  expect(readings.join("\n")).toBe("");
});
