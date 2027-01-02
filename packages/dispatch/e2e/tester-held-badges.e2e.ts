/** @stack real each row seeds its own issue; the case holds one write of a badge and measures the badge while it runs. */
import { createIssue, createPriority, createProject, patchIssue } from "./api";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

async function holdPatch(page: Page, key: string) {
  const gate = Promise.withResolvers<void>();
  const sent: string[] = [];
  await page.route(new RegExp(`/issues/${key}$`, "u"), async (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    sent.push(route.request().postData() ?? "");
    await gate.promise;
    return route.continue();
  });
  await untilRoutesSeeRequests(page);
  return { gate, sent };
}

const measure = (control: Locator) =>
  control.evaluate((node) => {
    const range = document.createRange();
    range.selectNodeContents(node);
    const marks = [...range.getClientRects()].filter((rect) => rect.width > 1 && rect.height > 1);
    const box = node.getBoundingClientRect();
    const words = {
      bottom: Math.max(...marks.map((rect) => rect.bottom)),
      left: Math.min(...marks.map((rect) => rect.left)),
      right: Math.max(...marks.map((rect) => rect.right)),
      top: Math.min(...marks.map((rect) => rect.top)),
    };
    let opacity = 1;
    for (let each: Element | null = node; each !== null; each = each.parentElement)
      opacity *= Number(getComputedStyle(each).opacity);
    for (const each of node.querySelectorAll("*"))
      if ((each.textContent ?? "").trim() !== "")
        opacity = Math.min(opacity, opacity * Number(getComputedStyle(each).opacity));
    let clip: Element | null = node.parentElement;
    while (
      clip !== null &&
      !/(?:hidden|clip|auto|scroll)/u.test(getComputedStyle(clip).overflowX) &&
      clip !== document.body
    )
      clip = clip.parentElement;
    const frame = clip?.getBoundingClientRect();
    const group = node.closest("[data-testid=issue-advances]") ?? node.parentElement?.parentElement;
    const overlaps = [...(group?.querySelectorAll<HTMLElement>("a, button, [role=alert]") ?? [])]
      .filter((each) => each !== node && !each.contains(node) && !node.contains(each))
      .filter((each) => {
        const other = each.getBoundingClientRect();
        return (
          other.width > 0 &&
          other.left < words.right - 1 &&
          other.right > words.left + 1 &&
          other.top < words.bottom - 1 &&
          other.bottom > words.top + 1
        );
      })
      .map((each) => (each.textContent ?? "").trim().slice(0, 30));
    return {
      box: [box.left, box.top, box.width, box.height].map(Math.round),
      held: node.getAttribute("aria-disabled"),
      inFrame:
        frame === undefined || (words.left >= frame.left - 1 && words.right <= frame.right + 1),
      inWindow: words.left >= 0 && words.right <= window.innerWidth + 1,
      lines: new Set(marks.map((rect) => Math.round(rect.top / 6))).size,
      name: node.getAttribute("aria-label"),
      opacity: Math.round(opacity * 100) / 100,
      overlaps,
      pageWider: document.documentElement.scrollWidth - window.innerWidth,
      text: (node.textContent ?? "").replace(/\s+/gu, " ").trim(),
      words: [words.left, words.top, words.right - words.left, words.bottom - words.top].map(
        Math.round
      ),
    };
  });

for (const which of ["new", "old"] as const)
  for (const width of [390, 1440] as const)
    // SLOW(>=2s): one page whose write is held for a moment.
    for (const had of [0, 2] as const)
      test(`own badge: priorities on the ${which} page at ${width} px, ${had} there before, while it saves: on one line, inside its frame, over nothing, held and faded once`, async ({
        browser,
      }, info) => {
        test.setTimeout(90_000);
        await createProject({ key: "CORE", name: "Core" });
        const titles = [
          "Ship the daemon",
          "Hang the lanterns in every window of the long hall",
          "Paint the gate",
        ];
        const made: string[] = [];
        for (const title of titles) made.push((await createPriority({ title })).id);
        const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
        if (had > 0)
          await patchIssue(issue.key, {
            advances: made.slice(0, had),
            advances_revision: issue.advances_revision,
          });
        const phone = width === 390;
        const context = await asUser(browser, "alice", {
          hasTouch: phone,
          isMobile: phone,
          viewport: { height: 844, width },
        });
        if (which === "new") await withIssuePage(context, "alice");
        try {
          const page = await context.newPage();
          await page.goto(`/issues/${issue.key}`);
          await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
          const details = await (which === "new"
            ? openDetails(page).then(() => page.locator("main"))
            : openIssueDetails(page));
          const control = page
            .getByRole("button", { name: /priorit(?:y to|ies)/iu })
            .filter({ visible: true })
            .first();
          await expect(control, "STEP the badge is drawn").toBeVisible();
          const node = await control.elementHandle();
          const idle = await measure(control);
          const { gate, sent } = await holdPatch(page, issue.key);
          await control.focus();
          await page.keyboard.press("Enter");
          const option = page.getByRole("option", { name: /Paint the gate/u }).first();
          await expect(option, "STEP the list is open").toBeVisible();
          if (phone) await option.tap();
          else await option.click();
          await page.keyboard.press("Escape");
          await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
          await afterPress(page);
          await page.waitForTimeout(400);
          const saving = page
            .getByRole("button", { name: /saving/iu })
            .filter({ visible: true })
            .first();
          await expect(saving, "STEP the badge says that it saves").toBeVisible();
          const busy = await measure(saving);
          const focus = await at(page);
          const row = await saving.evaluate((each) => {
            const box = (
              each.closest("[data-testid=issue-advances]") ??
              each.parentElement?.parentElement ??
              each
            ).getBoundingClientRect();
            return { height: box.height, width: box.width, x: box.x, y: box.y };
          });
          const picture = await page.screenshot({
            clip: {
              height: Math.min(row.height + 60, 300),
              width: Math.min(width, row.width + 60),
              x: Math.max(0, row.x - 30),
              y: Math.max(0, row.y - 30),
            },
            quality: 55,
            type: "jpeg",
          });
          console.log(`SHOT ${which}-${width}-${had} ${picture.toString("base64")}`);
          gate.resolve();
          await expect(saving, "STEP the save ends").toHaveCount(0);
          await page.waitForTimeout(800);
          const end = await at(page);
          console.log(
            `READ BADGE ${which} ${width} ${had}: idle ${JSON.stringify(idle)} | busy ${JSON.stringify(busy)} | focus ${focus} > ${end} | ${info.project.name}`
          );
          expect(node, "STEP the badge has an element").not.toBeNull();
          expect(details, "STEP Details is open").toBeTruthy();
          expect.soft(busy.lines, "its words stand on one line").toBe(1);
          expect.soft([busy.inFrame, busy.inWindow], "its words are inside").toEqual([true, true]);
          expect.soft(busy.overlaps, "its words cover no neighbour").toEqual([]);
          expect
            .soft(busy.pageWider, "the page grows no wider")
            .toBeLessThanOrEqual(Math.max(0, idle.pageWider));
          expect.soft(busy.held, "it is held").toBe("true");
          expect.soft(busy.opacity, "it is faded at most once").toBeGreaterThanOrEqual(0.45);
          expect.soft(focus, "the focus stays on it").toMatch(/saving/iu);
          expect(end, "the focus is not on the page body").not.toBe("BODY");
        } finally {
          await context.close();
        }
      });
