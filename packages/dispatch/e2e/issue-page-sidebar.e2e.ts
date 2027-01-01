/** @stack real each row signs in with the new page on and reads an issue, a comment and its
 *  reply box that the server seeded */
import { createComment, createIssue, createProject } from "./api";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect, type Locator } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

const BESIDE_THE_BODY = [
  { height: 900, width: 1440 },
  { height: 720, width: 1280 },
] as const;

async function seedConversation(): Promise<{ readonly comment: string; readonly key: string }> {
  await createProject({ key: "SDB", name: "Sidebar" });
  const { key } = await createIssue({ project: "SDB", title: "The drawer beside the body" });
  const { id } = await createComment(key, { body: "Does the drawer leave the reply box alone?" });
  return { comment: id, key };
}

async function coveredPoints(parts: Readonly<Record<string, Locator>>) {
  const covered: string[] = [];
  let sampled = 0;
  for (const [name, part] of Object.entries(parts)) {
    await expect(part, `${name} is not drawn`).toBeVisible();
    const hits = await part.evaluate((element) => {
      const drawer = document.querySelector('[data-testid="desktop-margin-shell"]');
      const box = element.getBoundingClientRect();
      const under: string[] = [];
      let seen = 0;
      const bottom = Math.min(box.bottom, window.innerHeight);
      for (let x = box.left + 2; x < box.right - 1; x += 16) {
        for (let y = Math.max(box.top + 2, 0); y < bottom - 1; y += 16) {
          seen += 1;
          const hit = document.elementFromPoint(x, y);
          if (hit !== null && drawer?.contains(hit))
            under.push(`${Math.round(x)},${Math.round(y)}`);
        }
      }
      return { seen, under };
    });
    sampled += hits.seen;
    covered.push(...hits.under.map((point) => `${name} at ${point}`));
  }
  return { covered, sampled };
}

for (const viewport of BESIDE_THE_BODY) {
  test(`at ${viewport.width}x${viewport.height} with Details open no point of the body, of a reply box or of the tabs lies under Details`, async ({
    page,
  }) => {
    const { comment, key } = await seedConversation();
    await page.setViewportSize(viewport);
    await gotoIssue(page, `/issues/${key}/conversation`);
    const column = page.getByTestId("issue-column");
    const turn = page.locator(`[data-turn="comment:${comment}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    const replyBox = turn
      .locator(`[data-margin-item="${comment}"]`)
      .getByRole("textbox", { name: "Reply" });
    await expect(replyBox, "the reply box did not open").toBeVisible();
    await openDetails(page);
    await expect(marginShell(page)).toBeVisible();
    const { covered, sampled } = await coveredPoints({
      "the body column": column,
      "the reply box": replyBox,
      "the tabs": page.getByTestId("issue-presets"),
    });
    expect(sampled, "no point was sampled").toBeGreaterThan(100);
    expect(covered, `${covered.length} of ${sampled} points lie under Details`).toEqual([]);
  });
}
