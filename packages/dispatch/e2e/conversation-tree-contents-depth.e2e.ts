/** @stack real the Contents list of the Conversation outline draws each entry at its depth among
 *  the entries, with a faint guide for each level above it, four levels at most, and keeps the
 *  words readable in its narrowest column */

import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "DEPTH";

async function send(path: string, body: object): Promise<string> {
  const response = await fetch(new URL(path, baseUrl), {
    body: JSON.stringify(body),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `${path}: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

/** The Contents list: the column beside the outline from 600 px, the block above it below that,
    opened first. */
async function contentsOf(page: Page, width: number): Promise<Locator> {
  const tab = page.getByTestId("tree-tab");
  if (width >= 600) return tab.locator("aside").getByRole("navigation", { name: "Contents" });
  const toggle = tab.getByRole("button", { exact: true, name: "Contents" });
  if ((await toggle.getAttribute("aria-expanded")) !== "true") await toggle.click();
  return tab.getByRole("navigation", { name: "Contents" });
}

const SIZES = [
  { height: 900, width: 1440 },
  { height: 900, width: 800 },
  { height: 844, width: 390 },
] as const;

test.beforeEach(async () => {
  await createProject({ key: PROJECT, name: "Contents at its depth" });
});

for (const size of SIZES) {
  // SLOW(>=2s): a chain of eleven posts and asks, a page load and a measure of each entry.
  test(`tree-contents-depth at ${size.width} px: each entry stands one step in from the entry above it, with a guide for each level, never past four steps; posts that are no entry add no step; the deepest words stay readable`, async ({
    page,
  }) => {
    const key = (await createIssue({ project: PROJECT, title: "Asks under asks" })).key;
    const top = await send(`/api/v2/issues/${key}/comments`, {
      body: "The first post: how the log keeps order.",
      under: `dispatch://${key}`,
    });
    /** Five asks, each under a reply to the ask above it: entries one to five steps in. */
    const asks: string[] = [];
    let under = `dispatch://${key}/comment/${top}`;
    for (let index = 1; index <= 5; index += 1) {
      const ask = await send(`/api/v2/issues/${key}/asks`, {
        options: [],
        question: `Ask ${index} steps in: which store keeps the order of the log?`,
        under,
      });
      asks.push(ask);
      const reply = await send(`/api/v2/issues/${key}/comments`, {
        body: `A reply under ask ${index}, which is no entry.`,
        under: `dispatch://${key}/ask/${ask}`,
      });
      under = `dispatch://${key}/comment/${reply}`;
    }
    const last = await send(`/api/v2/issues/${key}/comments`, {
      body: "The last post: another branch.",
      under: `dispatch://${key}`,
    });

    await page.setViewportSize(size);
    await page.goto(`/issues/${key}/conversation?conversation=tree`);
    await expect(
      page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${last}"]`)
    ).toBeVisible();
    const contents = await contentsOf(page, size.width);
    await expect(contents.locator("[data-tree-map]")).toHaveCount(7);

    const ids = [`comment/${top}`, ...asks.map((ask) => `ask/${ask}`), `comment/${last}`];
    const steps = [0, 1, 2, 3, 4, 4, 0];
    for (const [index, id] of ids.entries()) {
      const entry = contents.locator(`[data-tree-map="${id}"]`);
      const drawn = await entry.evaluate((link) => {
        const box = link.getBoundingClientRect();
        return {
          guides: [...link.querySelectorAll("[data-tree-map-guide]")].map((guide) => {
            const each = guide.getBoundingClientRect();
            return {
              colour: getComputedStyle(guide).backgroundColor,
              height: each.height,
              left: each.left - box.left,
              width: each.width,
            };
          }),
          height: box.height,
          inset: Number.parseFloat(getComputedStyle(link).paddingLeft),
        };
      });
      const step = steps[index] ?? 0;
      expect(drawn.inset, `${size.width} px: ${id} stands ${step} steps in`).toBe(8 + 16 * step);
      expect(
        drawn.guides.map((guide) => Math.round(guide.left)),
        `${size.width} px: the guides of ${id}`
      ).toEqual(Array.from({ length: step }, (_, level) => 10 + 16 * level));
      for (const guide of drawn.guides) {
        expect(guide.width).toBe(1);
        expect(guide.height).toBe(drawn.height);
        expect(guide.colour).not.toBe("rgba(0, 0, 0, 0)");
      }
    }
    const deepest = contents.locator(`[data-tree-map="ask/${asks[4]}"] [data-tree-map-words]`);
    const words = await deepest.boundingBox();
    /** About thirteen letters of the list's type, the first words of a question. */
    expect(
      words?.width ?? 0,
      `${size.width} px: the deepest words are not readable`
    ).toBeGreaterThan(90);
    if (size.width === 800) {
      const column = await page.getByTestId("tree-tab").locator("aside").boundingBox();
      expect(column?.width, "the narrowest Contents column").toBe(240);
    }
  });
}
