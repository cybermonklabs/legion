/** @stack real the section draws the children the issue read gives it. */
import type { Browser, Locator, Page } from "@playwright/test";

import { claimIssue, createIssue, createProject, getIssue, patchIssue } from "./api";
import { gotoIssue, phase, viewportAt } from "./issue-page";
import { childrenSection } from "./issue-page-i";
import { expect, test } from "./test";
import { asUser } from "./users";

test.use({ conversation: "rule" });

const PROJECT = "KIDS";

interface Seeded {
  readonly blocker: string;
  readonly done: readonly string[];
  readonly lone: string;
  readonly many: string;
  readonly manyKeys: readonly string[];
  readonly open: readonly string[];
  readonly parent: string;
}

async function write(title: string, parent?: string): Promise<string> {
  const created = await createIssue({ force: true, parent, project: PROJECT, title });
  return created.key;
}

async function seedChildren(): Promise<Seeded> {
  await createProject({ key: PROJECT, name: "Kids" });
  const parent = await write("Ship the release");
  const blocker = await write("Approve the legal review");
  const running = await write("Write the rollout plan", parent);
  const pinned = await write("Pin the toolchain", parent);
  const signing = await write("Sign the packages", parent);
  const announced = await write("Announce the release", parent);
  const rotated = await write("Rotate the signing key", signing);
  await write("Publish the checksums", signing);
  await patchIssue(running, {
    blocked_by: [blocker],
    external_links: [
      { kind: "github_pr", url: "https://github.com/acme/widgets/pull/7" },
      { kind: "url", url: "https://docs.example.com/widgets/rollout" },
    ],
    status: "in_progress",
  });
  await claimIssue(running);
  for (const key of [pinned, announced, rotated]) await patchIssue(key, { status: "done" });
  const many = await write("Translate every page");
  const manyKeys: string[] = [];
  for (let index = 1; index <= 25; index += 1) {
    manyKeys.push(await write(`Translate page ${index}`, many));
  }
  const lone = await write("Fix the typo on the front page");
  return {
    blocker,
    done: [pinned, announced],
    lone,
    many,
    manyKeys,
    open: [signing, running],
    parent,
  };
}

function rows(page: Page): Locator {
  return childrenSection(page).locator("[data-child-row]");
}

function rowKeys(page: Page): Promise<string[]> {
  return rows(page).evaluateAll((all) =>
    all.map((row) => row.getAttribute("data-child-row") ?? "")
  );
}

function focusedChild(page: Page): Promise<string | null> {
  return page.evaluate(
    () =>
      document.activeElement?.closest("[data-child-row]")?.getAttribute("data-child-row") ?? null
  );
}

function doneToggle(page: Page): Locator {
  return childrenSection(page).locator("[data-children-done-toggle]");
}

async function openConversation(page: Page, key: string): Promise<void> {
  await page.goto(`/issues/${key}/conversation`);
  await expect(
    childrenSection(page),
    `${key}'s Conversation drew no children's section`
  ).toBeVisible();
}

async function tabUntil(page: Page, wanted: string, most = 120): Promise<void> {
  for (let left = most; left > 0; left -= 1) {
    if (
      await page.evaluate((selector) => document.activeElement?.matches(selector) === true, wanted)
    ) {
      return;
    }
    await page.keyboard.press("Tab");
  }
  throw new Error(`Tab never reached ${wanted}`);
}

interface TodayRow {
  readonly done: string;
  readonly external: string[];
  readonly href: string | null;
  readonly key: string;
  readonly time: string | null;
  readonly title: string;
}

async function todayRows(browser: Browser, key: string): Promise<TodayRow[]> {
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${key}/children`);
    const cards = page.locator("#issue-children-panel > ul > li");
    await expect(cards.first(), "today's Children tab drew no row").toBeVisible();
    return await cards.evaluateAll((all) =>
      all.map((card) => {
        const link = card.querySelector("a");
        const words = link?.textContent ?? "";
        return {
          done:
            /(\d+)\/(\d+) done/
              .exec(card.textContent ?? "")
              ?.slice(1, 3)
              .join(" of ") ?? "",
          external: [...card.querySelectorAll<HTMLAnchorElement>('a[href^="https://"]')].map(
            (one) => one.href
          ),
          href: link?.getAttribute("href") ?? null,
          key: words.split(" · ")[0] ?? "",
          time: card.querySelector("time")?.getAttribute("datetime") ?? null,
          title: words,
        };
      })
    );
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): thirty-four issues written through the API, and today's page and the new one drawn.
test("each row of the section draws every fact today's Children tab draws for the same child, open children first and the done ones behind one row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedChildren, async (page, seeded) => {
    const today = await todayRows(browser, seeded.parent);
    expect(today.map((row) => row.key).sort()).toEqual([...seeded.open, ...seeded.done].sort());

    await openConversation(page, seeded.parent);
    await expect
      .poll(() => rowKeys(page), {
        message: "the open children do not stand first, nearest to done at the top",
      })
      .toEqual(seeded.open);
    await expect(doneToggle(page)).toHaveText("2 done");
    await expect(doneToggle(page)).toHaveAttribute("aria-expanded", "false");
    await doneToggle(page).click();
    await expect.poll(() => rowKeys(page)).toEqual([...seeded.open, ...seeded.done]);

    for (const card of today) {
      const row = childrenSection(page).locator(`[data-child-row="${card.key}"]`);
      const link = row.locator("a[data-child-link]");
      await expect(link, `the row of ${card.key} names it otherwise`).toHaveText(card.title);
      expect(await link.getAttribute("href"), `the row of ${card.key} opens another page`).toBe(
        card.href
      );
      await expect(
        row.locator("[data-child-done]"),
        `the row of ${card.key} counts otherwise`
      ).toHaveText(`${card.done} done`);
      expect(
        await row.locator("[data-child-active] time").getAttribute("datetime"),
        `the row of ${card.key} gives another last activity`
      ).toBe(card.time);
      const drawn = await row
        .locator('a[href^="https://"]')
        .evaluateAll((all) => all.map((one) => (one as HTMLAnchorElement).href));
      for (const href of card.external) {
        expect(drawn, `the row of ${card.key} lost a link`).toContain(href);
      }
      expect(
        await row.locator("[data-child-facts]").getAttribute("data-child-status"),
        `the row of ${card.key} names another status`
      ).toBe((await getIssue(card.key)).status);
    }
    const running = seeded.open[1] ?? "";
    const runningRow = (
      await childrenSection(page).locator(`[data-child-row="${running}"]`).innerText()
    ).replace(/\s+/g, " ");
    expect(runningRow, "the running child's row does not name what blocks it").toContain(
      `Blocked by ${seeded.blocker}`
    );
    expect(runningRow, "the running child's row does not say who holds it").toMatch(
      /Claimed by \S/
    );

    await page.reload();
    await expect(childrenSection(page)).toBeVisible();
    await expect(doneToggle(page), "the done row's choice was lost on a reload").toHaveAttribute(
      "aria-expanded",
      "true"
    );
  });
});

// SLOW(>=2s): thirty-four issues written, then the section read and folded by keyboard alone.
test("by keyboard alone the section pages its rows, folds and stays folded after a reload, and t h and /children bring the reader to it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedChildren, async (page, seeded) => {
    await openConversation(page, seeded.many);
    await expect(rows(page)).toHaveCount(20);
    console.log(
      "PROBE-BEFORE",
      await page.evaluate(() => {
        const a = document.activeElement;
        return `${a?.tagName} role=${a?.getAttribute("role")} label=${a?.getAttribute("aria-label")} text=${a?.textContent?.slice(0, 30)}`;
      })
    );
    await page.keyboard.press("t");
    await page.keyboard.press("h");
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.many}/children$`));
    for (const wait of [0, 100, 400, 1500]) {
      await page.waitForTimeout(wait);
      console.log(
        "PROBE-TH",
        wait,
        await page.evaluate(() => {
          const a = document.activeElement;
          return `${a?.tagName} role=${a?.getAttribute("role")} label=${a?.getAttribute("aria-label")} child=${a?.closest("[data-child-row]")?.getAttribute("data-child-row")} text=${a?.textContent?.slice(0, 30)}`;
        })
      );
    }
    await expect
      .poll(() => focusedChild(page), { message: "t h did not reach the first row" })
      .toBe(seeded.manyKeys[0] ?? "");
    await tabUntil(page, '[data-testid="issue-children"] button[data-design-inline="show-more"]');
    await expect(page.locator(":focus")).toHaveText("Show more (5 left)");
    await page.keyboard.press("Enter");
    await expect(rows(page)).toHaveCount(25);
    await expect
      .poll(() => focusedChild(page), { message: "the rest drew with the focus elsewhere" })
      .toBe(seeded.manyKeys[20] ?? "");

    await page.keyboard.press("t");
    await page.keyboard.press("h");
    await expect.poll(() => focusedChild(page)).toBe(seeded.manyKeys[0] ?? "");
    await page.keyboard.press("Shift+Tab");
    await expect(page.locator(":focus")).toHaveAttribute("data-children-toggle", "");
    await page.keyboard.press("Enter");
    await expect(rows(page)).toHaveCount(0);
    await expect(childrenSection(page).locator("[data-children-bar]")).toBeVisible();
    await expect(childrenSection(page).locator("h2")).toContainText("Children 0 of 25");
    await expect(childrenSection(page).locator("h2")).toContainText("All under it 0 of 25");

    await openConversation(page, seeded.many);
    await expect(rows(page), "the fold was lost on a reload").toHaveCount(0);
    await page.goto(`/issues/${seeded.many}/children`);
    await expect
      .poll(() => focusedChild(page), { message: "/children did not open the folded section" })
      .toBe(seeded.manyKeys[0] ?? "");
    await openConversation(page, seeded.many);
    await expect(rows(page), "/children changed the reader's fold").toHaveCount(0);

    await gotoIssue(page, `/issues/${seeded.lone}/conversation`);
    await expect(childrenSection(page)).toHaveCount(0);
    await page.goto(`/issues/${seeded.lone}/children`);
    const none = childrenSection(page).getByRole("heading", { name: "No child issues" });
    await expect(none).toBeFocused();
  });
});

// SLOW(>=2s): thirty-four issues written, then the section drawn and pictured at three widths.
test("the section fits 1440, 800 and 390 px with no sideways scroll @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await phase(browser, seedChildren, async (page, seeded) => {
    await openConversation(page, seeded.parent);
    await doneToggle(page).click();
    for (const width of [1440, 800, 390]) {
      await page.setViewportSize(viewportAt(width));
      await openConversation(page, seeded.parent);
      await expect(rows(page)).toHaveCount(4);
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth),
        `the page scrolls sideways at ${width} px`
      ).toBeLessThanOrEqual(0);
      const box = await childrenSection(page).boundingBox();
      expect(box?.x ?? -1, `the section starts off screen at ${width} px`).toBeGreaterThanOrEqual(
        0
      );
      expect(
        (box?.x ?? 0) + (box?.width ?? 0),
        `the section ends off screen at ${width} px`
      ).toBeLessThanOrEqual(width);
      await page.screenshot({ path: testInfo.outputPath(`children-${width}.png`) });
    }
  });
});
