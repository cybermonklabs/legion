/** @stack real one visit to an issue's page, on a phone by touch and on a wide screen: a person goes
 *  to a row from Contents, writes a new line, answers an agent's post at its own level, starts a
 *  branch under a row that is not the last, replaces the agent's post, and corrects saved words;
 *  after a reload every row stands under the parent it was written under, and the answer is
 *  replaced with the post. A Spec whose words were cut out and a write the server refused
 *  stand after a reload too. */

import { createIssue, createProject, getArtifact } from "./api";
import { documentEditor } from "./editor";
import { issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { childrenOf, comment, operate, readNodes, storedAt } from "./tree-store";

const PROJECT = "JOINED";

const SCREENS = [
  {
    at: "at 390 px by touch",
    use: { hasTouch: true, isMobile: true, viewport: { height: 844, width: 390 } },
  },
  { at: "at 1440 px", use: { viewport: { height: 900, width: 1440 } } },
] as const;

interface Hand {
  readonly page: Page;
  readonly touch: boolean;
}

function press({ touch }: Hand, target: Locator): Promise<void> {
  return touch ? target.tap() : target.click();
}

function treeTab(page: Page): Locator {
  return page.getByTestId("tree-tab");
}

function rowsOf(page: Page): Locator {
  return treeTab(page).locator("[data-tree-row]");
}

function rowOf(page: Page, id: string): Locator {
  return treeTab(page).locator(`[data-tree-row="comment/${id}"]`);
}

/** Opens the words of the person's own row: on a phone one tap does, and with a mouse the first
 *  press selects the row. */
async function openWords(hand: Hand, id: string, words: string): Promise<Locator> {
  const row = rowOf(hand.page, id);
  const text = row.getByText(words);
  await press(hand, text);
  if (!hand.touch) {
    await expect(row).toHaveAttribute("aria-selected", "true");
    await text.click();
  }
  const field = row.locator("[data-tree-editor]");
  await expect(field).toBeFocused();
  return field;
}

/** Leaves a field as the person does: Escape, or the Done key of a phone's keyboard, which only
 *  takes the focus away. */
async function leave({ touch }: Hand, field: Locator): Promise<void> {
  if (touch) await field.blur();
  else await field.press("Escape");
}

async function writeIn(hand: Hand, words: string): Promise<void> {
  const line = treeTab(hand.page).getByRole("textbox", { name: "Row words" });
  await expect(line).toBeFocused();
  await hand.page.keyboard.type(words);
  await leave(hand, line);
}

/** Answers another's post at the post's own level: the row is selected, and then Enter, or a second
 *  tap, opens a line after it. */
async function answerBeside(hand: Hand, id: string, words: string, answer: string): Promise<void> {
  const row = rowOf(hand.page, id);
  const text = row.getByText(words);
  await press(hand, text);
  await expect(row).toHaveAttribute("aria-selected", "true");
  if (hand.touch) await text.tap();
  else await hand.page.keyboard.press("Enter");
  await writeIn(hand, answer);
}

async function writeUnder(hand: Hand, id: string, words: string): Promise<void> {
  const menu = rowOf(hand.page, id).getByRole("button", { exact: true, name: "Menu of this row" });
  await press(hand, menu);
  await press(hand, hand.page.getByRole("menuitem", { name: /^Write under it/ }));
  await writeIn(hand, words);
}

/** Goes to a row from Contents: beside the tree an entry opens its row alone, and on a phone the
 *  list is a sheet and an entry brings its row on the screen. */
async function goFromContents(hand: Hand, id: string): Promise<void> {
  const { page, touch } = hand;
  if (touch) await page.getByTestId("issue-tabs").getByRole("button", { name: "Outline" }).tap();
  const list = touch ? page.getByTestId("issue-outline-sheet") : treeTab(page).locator("aside");
  await press(hand, list.locator(`[data-tree-map="comment/${id}"]`));
  if (touch) {
    await expect(list).toHaveCount(0);
    await expect(rowOf(page, id)).toBeInViewport();
    return;
  }
  const way = page.locator("[data-tree-crumbs]");
  await expect(way).toBeVisible();
  await expect(rowsOf(page).first()).toHaveAttribute("data-tree-row", `comment/${id}`);
  await way.getByRole("button", { exact: true, name: "Whole tree" }).click();
  await expect(way).toHaveCount(0);
}

/** Each drawn row as its own id and its parent's. */
function drawnPlaces(page: Page): Promise<string[]> {
  return rowsOf(page).evaluateAll((rows) =>
    rows.map((row) => {
      const { treeParent, treeRow } = (row as HTMLElement).dataset;
      return `${treeRow} under ${treeParent ?? "the issue"}`;
    })
  );
}

async function idOf(key: string, words: string): Promise<string> {
  const node = (await readNodes(key)).find((each) => each.text === words);
  if (node === undefined) throw new Error(`the server holds no row with "${words}"`);
  return node.id;
}

for (const { at, use } of SCREENS) {
  const touch = "hasTouch" in use;

  test.describe(() => {
    test.use({ conversation: "rule", ...use });

    test.beforeEach(async ({ context }) => {
      await createProject({ key: PROJECT, name: "One page for each act" });
      await withIssuePage(context, "alice");
    });

    // SLOW(>=2s): six seeded rows, two page loads, four stored writes and a mark.
    test(`joined-writes ${at}: a row opened from Contents, a new line, an answer beside a post, a branch, a replaced post and corrected words each keep their parent after a reload`, async ({
      page,
    }) => {
      const hand = { page, touch };
      const { key } = await createIssue({ project: PROJECT, title: "A log that keeps its order" });
      const issue = `dispatch://${key}`;
      const log = await comment(key, issue, "The log keeps each write in order.", "alice");
      const under = `${issue}/comment/${log}`;
      const older = await comment(key, under, "One writer at a time.", "session");
      const clock = await comment(
        key,
        `${issue}/comment/${older}`,
        "Two writers would need a clock.",
        "session"
      );
      const readers = await comment(key, under, "Readers never wait.", "alice");
      const last = await comment(key, under, "A late reader sees each write.", "session");
      const photos = await comment(key, issue, "Photos stay as they were taken.", "alice");

      await page.goto(`/issues/${key}/conversation`);
      await expect(issuePage(page), "the one page's new frame draws the issue").toHaveCount(1);
      await expect(rowsOf(page)).toHaveCount(6);

      await goFromContents(hand, log);
      await expect(rowsOf(page)).toHaveCount(6);

      const beside = "A reader opens the log at any time.";
      if (touch) await openWords(hand, readers, "Readers never wait.");
      else await rowOf(page, readers).getByText("Readers never wait.").click();
      await page.keyboard.press("Enter");
      await writeIn(hand, beside);
      await expect
        .poll(() => childrenOf(key, log), "the new line is stored after the row it was written at")
        .toEqual([
          "One writer at a time.",
          "Readers never wait.",
          beside,
          "A late reader sees each write.",
        ]);

      const answer = "One writer is slow on a busy log.";
      await answerBeside(hand, older, "One writer at a time.", answer);
      await expect
        .poll(() => childrenOf(key, log), "the answer is stored after the post it answers")
        .toEqual([
          "One writer at a time.",
          answer,
          "Readers never wait.",
          beside,
          "A late reader sees each write.",
        ]);

      const branch = "They read the newest whole write.";
      await writeUnder(hand, readers, branch);
      await expect.poll(() => storedAt(key, [branch])).toEqual([`comment/${readers}`]);

      const replacing = "One writer for each log.";
      await writeUnder(hand, log, replacing);
      await expect.poll(() => storedAt(key, [replacing])).toEqual([`comment/${log}`]);
      const mark = await operate(key, {
        kind: "supersession",
        op: "create",
        under: `${issue}/comment/${older}`,
      });
      await operate(key, { node: mark.address, op: "settle" }, "alice");

      const corrected = "Readers never wait for a writer.";
      const field = await openWords(hand, readers, "Readers never wait.");
      await field.press("End");
      await field.press("Backspace");
      await page.keyboard.type(" for a writer.");
      await leave(hand, field);
      await expect
        .poll(async () => (await readNodes(key)).find(({ id }) => id === readers)?.text)
        .toBe(corrected);

      const replacement = await idOf(key, replacing);
      const answered = await idOf(key, answer);
      const places = [
        `comment/${log} under the issue`,
        `comment/${older} under comment/${log}`,
        `comment/${clock} under comment/${older}`,
        `comment/${answered} under comment/${log}`,
        `comment/${readers} under comment/${log}`,
        `comment/${await idOf(key, branch)} under comment/${readers}`,
        `comment/${await idOf(key, beside)} under comment/${log}`,
        `comment/${last} under comment/${log}`,
        `comment/${replacement} under comment/${log}`,
        `comment/${photos} under the issue`,
      ];
      const written = await drawnPlaces(page);
      expect([...written].sort(), "before the reload").toEqual([...places].sort());

      await page.reload();
      await expect(rowsOf(page)).toHaveCount(places.length);
      expect(await drawnPlaces(page), "after the reload").toEqual(written);
      await expect(rowOf(page, replacement)).toContainText(replacing);
      await expect(rowOf(page, readers)).toContainText(corrected);
      const superseded = (await readNodes(key))
        .filter((node) => node.superseded?.state === "settled")
        .map(({ id }) => id);
      expect(
        superseded,
        "the older post, its branch and its answer are replaced, and nothing else"
      ).toEqual([older, clock, answered]);
    });

    // SLOW(>=2s): one issue, three page loads and a save of a live document.
    test(`joined-refusals ${at}: a Spec whose words were cut out keeps its page and its versions after a reload, and words the server refused replace nothing`, async ({
      page,
    }) => {
      const hand = { page, touch };
      const words = "The log keeps each write in the place it was written.";
      const { key, primary_artifact_id: spec } = await createIssue({
        project: PROJECT,
        spec: `# The log\n\n${words}\n`,
        title: "A log that keeps its order",
      });
      const saved = "Readers never wait.";
      const post = await comment(key, `dispatch://${key}`, saved, "alice");

      await page.goto(`/issues/${key}/spec`);
      await press(hand, documentEditor(page).getByText(words));
      await page.keyboard.press("ControlOrMeta+a");
      await page.keyboard.press("ControlOrMeta+x");
      await expect
        .poll(async () => (await getArtifact(spec)).versions?.at(-1)?.size, "the cut is saved")
        .toBe(0);
      await page.reload();
      await press(hand, page.getByRole("button", { name: "Version Current version" }));
      await press(hand, page.getByRole("option", { exact: true, name: "Version 1" }));
      await expect(page.locator("#issue-spec-panel")).toContainText(words);

      await page.route("**/api/v1/comments/*", (route) =>
        route.request().method() === "PATCH"
          ? route.fulfill({
              json: { code: "FORBIDDEN", error: "This row takes no edit." },
              status: 403,
            })
          : route.fallback()
      );
      await page.goto(`/issues/${key}/conversation`);
      const field = await openWords(hand, post, saved);
      await field.press("End");
      await page.keyboard.type(" Not one of them.");
      await leave(hand, field);
      const refusal = "This row takes no edit; yours stay here, not saved.";
      await expect(rowOf(page, post)).toContainText(refusal);
      await page.reload();
      await expect(rowOf(page, post)).toContainText(saved);
      expect(await storedAt(key, [saved]), "the saved words stand, once").toEqual([`issue/${key}`]);
    });
  });
}
