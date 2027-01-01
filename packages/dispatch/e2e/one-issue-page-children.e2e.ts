/** @stack real each row reads issues, their children and a conversation tree that the server seeded,
 *  on the one issue page, and one row takes a child away through the server while the page is open */
import { claimIssue, createIssue, createProject, patchIssue } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { onBody } from "./keyboard-issue";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";
import { assertPageFits } from "./unclipped";

const PROJECT = "KIDONE";

const DESKTOP = { height: 900, width: 1440 };

const PHONE = { height: 844, width: 390 };

const LINES = 40;

const LAST_LINE = `Line ${LINES} of the log.`;

const UNBROKEN_PATH =
  "packages/dispatch/web/src/features/issue/useIssueHeaderWrites.ts/and/one/more/segment/to/pass/one/hundred.ts";

const WITH_CHILDREN = ["conversation", "spec", "verification", "decisions", "plan"];

const WITHOUT_CHILDREN = ["dashboard", "threads", "artifacts"];

const OLD_LINK_BLUE = "rgb(0, 105, 168)";

async function write(title: string, parent?: string): Promise<string> {
  return (await createIssue({ force: true, parent, project: PROJECT, title })).key;
}

async function writeLines(key: string): Promise<void> {
  for (let line = 1; line <= LINES; line += 1) {
    await comment(key, `dispatch://${key}`, `Line ${line} of the log.`, false);
  }
}

interface Family {
  readonly key: string;
  readonly lone: string;
}

async function seedFamily(): Promise<Family> {
  await createProject({ key: PROJECT, name: "Children on the one page" });
  const key = await write("Ship the release");
  const blocker = await write("Approve the legal review");
  const running = await write("Write the rollout plan", key);
  await write("Pin the toolchain", key);
  await write("Sign the packages", key);
  await patchIssue(running, { blocked_by: [blocker], status: "in_progress" });
  await claimIssue(running);
  await writeLines(key);
  const lone = await write("Fix the typo on the front page");
  await comment(lone, `dispatch://${lone}`, "The typo is in the second heading.", false);
  return { key, lone };
}

async function open(page: Page, key: string, tab: string): Promise<void> {
  await page.goto(`/issues/${key}/${tab}?conversation=tree&issue_page=new`);
  await expect(
    page.locator("[data-issue-page]"),
    `${key}/${tab} is not the one issue page`
  ).toHaveCount(1);
  await expect(page.getByTestId("issue-tabs"), `${key}/${tab} drew no row of tabs`).toBeVisible();
}

function section(page: Page): Locator {
  return page.getByTestId("issue-children");
}

function blurToBody(page: Page): Promise<void> {
  return page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
}

async function expectLandedOn(
  page: Page,
  link: Locator,
  child: string,
  how: string
): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(
          () =>
            document.activeElement?.closest("[data-child-row]")?.getAttribute("data-child-row") ??
            null
        ),
      { message: `${how} does not focus the first child` }
    )
    .toBe(child);
  await expect
    .poll(
      () =>
        link.evaluate((element) => {
          const [first] = element.getClientRects();
          if (first === undefined || first.width === 0 || first.height === 0) return false;
          if (first.top < 0 || first.bottom > window.innerHeight) return false;
          if (first.left < 0 || first.right > document.documentElement.clientWidth) return false;
          const hit = document.elementFromPoint(
            first.left + first.width / 2,
            first.top + first.height / 2
          );
          return hit !== null && element.contains(hit);
        }),
      { message: `${how} leaves the first child off screen or under another part of the page` }
    )
    .toBe(true);
}

async function keysListSays(page: Page, chord: string): Promise<(string | null)[]> {
  await page.keyboard.press("?");
  const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(keys, "? opened no Keys list").toBeVisible();
  const lines = await keys.evaluate(
    (dialog, wanted) =>
      [...dialog.querySelectorAll("li[data-enabled]")]
        .filter(
          (line) =>
            [...line.querySelectorAll("kbd")]
              .map((kbd) => (kbd.textContent ?? "").trim())
              .join(" ") === wanted
        )
        .map((line) => line.getAttribute("data-enabled")),
    chord
  );
  await page.keyboard.press("Escape");
  await expect(keys, "Escape left the Keys list open").toBeHidden();
  return lines;
}

function linesOutside(target: Locator): Promise<string[]> {
  return target.evaluate((element) => {
    const right = document.documentElement.clientWidth;
    const found: string[] = [];
    const own = element.getBoundingClientRect();
    if (own.left < -0.5 || own.right > right + 0.5) {
      found.push(`the row stands from ${own.left} to ${own.right} px`);
    }
    const words = document.createRange();
    words.selectNodeContents(element);
    for (const line of words.getClientRects()) {
      if (line.width === 0) continue;
      if (line.left < -0.5 || line.right > right + 0.5) {
        found.push(`a line stands from ${line.left} to ${line.right} px`);
      }
    }
    return found;
  });
}

// SLOW(>=2s): five issues and forty-one posts seeded, twenty cold loads at two sizes, and two chords
test("the children's section stands under Conversation and the document views and under no other, t h and /children bring its first child into view with the focus on it, and an issue with no children offers no t h @phone", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const family = await seedFamily();

  for (const size of [DESKTOP, PHONE]) {
    const at = `at ${size.width} px`;
    await page.setViewportSize(size);
    for (const tab of WITH_CHILDREN) {
      await open(page, family.key, tab);
      await expect(section(page), `${tab} draws no children's section ${at}`).toBeVisible();
    }
    for (const tab of WITHOUT_CHILDREN) {
      await open(page, family.key, tab);
      await expect(section(page), `${tab} draws the children's section ${at}`).toHaveCount(0);
    }

    await open(page, family.key, "conversation");
    const rows = section(page).locator("[data-child-row]");
    await expect(rows, `the section does not draw the three children ${at}`).toHaveCount(3);
    const first = (await rows.first().getAttribute("data-child-row")) ?? "";
    const link = section(page).locator(`[data-child-row="${first}"] a[data-child-link]`);
    if (size === DESKTOP) {
      const colours = await section(page)
        .locator("a[data-child-link]")
        .evaluateAll((all) =>
          all.map((each) => {
            const probe = document.createElement("span");
            probe.style.color = "var(--color-page-ink)";
            each.parentElement?.append(probe);
            const ink = getComputedStyle(probe).color;
            probe.remove();
            return { drawn: getComputedStyle(each).color, ink };
          })
        );
      expect(colours, "the section draws no child's link").toHaveLength(3);
      for (const { drawn, ink } of colours) {
        expect(drawn, "a child's link is drawn in the old application's blue").not.toBe(
          OLD_LINK_BLUE
        );
        expect(drawn, "a child's link is not drawn in the page's link colour, its ink").toBe(ink);
      }
      expect(
        await keysListSays(page, "t h"),
        "the Keys list does not draw t h as on for an issue with children"
      ).toEqual(["true"]);
    }
    await expect(
      page.getByTestId("tree-tab").getByRole("treeitem").filter({ hasText: LAST_LINE }),
      `the tree does not draw its last post ${at}`
    ).toHaveCount(1);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await blurToBody(page);
    await expect(
      link,
      `the page at its foot still shows the first child ${at}, so t h has nothing to bring`
    ).not.toBeInViewport();
    await page.keyboard.press("t");
    await page.keyboard.press("h");
    await expect(page).toHaveURL(new RegExp(`/issues/${family.key}/children\\?`));
    await expectLandedOn(page, link, first, `t h from the foot of the page ${at}`);

    await open(page, family.key, "children");
    await expectLandedOn(page, link, first, `/children ${at}`);
  }

  await page.setViewportSize(DESKTOP);
  await open(page, family.lone, "conversation");
  await expect(page.getByTestId("tree-tab").getByRole("treeitem").first()).toBeVisible();
  await expect(section(page)).toHaveCount(0);
  await blurToBody(page);
  expect(
    await keysListSays(page, "t h"),
    "the Keys list does not draw t h as off for an issue with no children"
  ).toEqual(["false"]);
  await blurToBody(page);
  const address = page.url();
  await page.keyboard.press("t");
  await page.keyboard.press("h");
  await nextFrames(page);
  await nextFrames(page);
  expect(page.url(), "t h moved the page on an issue with no children").toBe(address);
  expect(await onBody(page), "t h moved the focus on an issue with no children").toBe(true);
  await expect(section(page), "t h drew a children's section on an issue with none").toHaveCount(0);
});

// SLOW(>=2s): two issues seeded and three cold loads, one at each width
test("a child whose title holds an unbroken run keeps the page inside its viewport @phone", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Children on the one page" });
  const key = await write("A child of this issue names a long path");
  const child = await write(`Draw ${UNBROKEN_PATH}`, key);
  for (const width of [320, 390, 1440]) {
    await page.setViewportSize({ height: width < 1024 ? PHONE.height : DESKTOP.height, width });
    await open(page, key, "conversation");
    const row = section(page).locator(`[data-child-row="${child}"]`);
    await expect(row, `the section draws no row for ${child} at ${width} px`).toBeVisible();
    await expect(row, `the child's row draws none of its title at ${width} px`).toContainText(
      UNBROKEN_PATH
    );
    await assertPageFits(page);
    expect(
      await linesOutside(row),
      `the child's row stands past the viewport at ${width} px`
    ).toEqual([]);
  }
});

// SLOW(>=2s): an issue, its child and forty posts seeded, a load, and the child moved out by another login
test("a live update that takes away the child the reader is on leaves the focus on the body and scrolls nothing", async ({
  page,
}) => {
  await createProject({ key: PROJECT, name: "Children on the one page" });
  const key = await write("An issue whose child moves away");
  const child = await write("The child the reader is on", key);
  await writeLines(key);
  await page.setViewportSize(DESKTOP);
  await open(page, key, "conversation");
  await expect(
    page.getByTestId("tree-tab").getByRole("treeitem").filter({ hasText: LAST_LINE }),
    "the tree does not draw its last post"
  ).toHaveCount(1);
  const row = section(page).locator(`[data-child-row="${child}"]`);
  const link = row.locator("a[data-child-link]");
  await link.focus();
  await expect(link, "the child's link does not take the focus").toBeFocused();
  await page.keyboard.press("Shift");
  await expect(link, "a key moved the focus off the child's link").toBeFocused();
  await nextFrames(page);
  const offsets = await scrollOffsets(page);
  const before = await offsets();

  await patchIssue(child, { parent: null }, { login: "bob" });
  await expect(row, "the live update did not take the child's row away").toHaveCount(0);
  await expectStillOnBody(page, offsets, before, "a live update took the child away");
});
