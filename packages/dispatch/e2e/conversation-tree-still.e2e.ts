/** @stack real nothing moves in the Conversation outline while a person writes: the first saved
 *  row brings no Contents pane that pushes the row aside, rows that arrive above the row being
 *  written leave it where it is in the window, also in a tree shorter than the window, and a later
 *  read of the tree or of the issue that fails leaves the person's field, its words and the focus
 *  as they were */

import { baseUrl, createIssue, createProject, e2eAgentToken, patchIssue, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { arrivalsAboveMoveNothing } from "./tree-arrivals";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

async function comment(key: string, under: string, body: string, agent: boolean): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify(agent ? { actor: SESSION, body, under } : { body, under }),
    headers: agent
      ? { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" }
      : { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function requirement(key: string, under: string, text: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: SESSION,
      ops: [{ kind: "requirement", op: "create", text, under }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a requirement: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  return (answer.nodes[0]?.address ?? "").replace(/^dispatch:\/\//u, "");
}

async function storedTexts(key: string): Promise<readonly string[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  const read: { readonly nodes: readonly { readonly text: string }[] } = await response.json();
  return read.nodes.map((node) => node.text);
}

async function storedComments(key: string): Promise<readonly { id: string; text: string }[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const page: { readonly nodes: readonly { kind: string; id: string; text: string }[] } =
    await response.json();
  return page.nodes.filter((node) => node.kind === "comment");
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function liveField(page: Page): Locator {
  return treeOf(page).getByRole("textbox", { name: "Row words" });
}

async function leftOf(element: Locator): Promise<number> {
  return element.evaluate((each) => each.getBoundingClientRect().left);
}

async function topOf(element: Locator): Promise<number> {
  return element.evaluate((each) => each.getBoundingClientRect().top);
}

const FIRST = "The first words of the spec: a log that keeps its order.";

// SLOW(>=2s): a page load and a real save of the first row.
test("at 800 px the first saved row brings no Contents pane that pushes the row aside", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await createProject({ key: "FIRSTROW", name: "A log in order" });
  const key = (await createIssue({ project: "FIRSTROW", title: "Keep the log in order" })).key;
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(liveField(page)).toBeFocused();
  const line = treeOf(page).locator("[data-tree-line]");
  const before = await leftOf(line);
  const fieldBefore = await leftOf(liveField(page));
  await page.keyboard.type(FIRST);
  expect(await leftOf(liveField(page)), "the first words moved the field").toBe(fieldBefore);
  await page.keyboard.press("Escape");
  let stored = "";
  await expect
    .poll(async () => {
      stored = (await storedComments(key)).find((each) => each.text === FIRST)?.id ?? "";
      return stored;
    }, "the first row is stored")
    .not.toBe("");
  const row = page.locator(`[data-tree-row="comment/${stored}"]`);
  await expect(row).toContainText(FIRST);
  await expect(page.locator("[data-tree-map]")).toHaveCount(1);
  expect(await leftOf(row), "the saved row stands where its line stood").toBe(before);
});

/** At 390 px "In short" stands above the rows, with its two lines even on an issue with no spec,
 *  plan or checks; the window is tall enough that the tree of two posts still fits in it. */
const WIDTHS = [
  { height: 900, title: "Keep the log in order", width: 1440 },
  { height: 1000, title: "Phone notes stay put", width: 390 },
] as const;

// SLOW(>=2s): two widths, each a page load and three rows written by a session while a person writes.
test("rows that arrive above the row being written leave it in its place in the window, in a tree shorter than the window", async ({
  page,
}) => {
  await createProject({ key: "ABOVE", name: "A log in order" });
  for (const size of WIDTHS) {
    await test.step(`${size.width} px`, async () => {
      await page.setViewportSize({ height: size.height, width: size.width });
      const key = (await createIssue({ project: "ABOVE", title: size.title })).key;
      const first = await comment(key, `dispatch://${key}`, "A first post at the top.", false);
      const second = await comment(key, `dispatch://${key}`, "A second post below it.", false);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      const secondRow = page.locator(`[data-tree-row="comment/${second}"]`);
      await expect(secondRow).toBeVisible();
      if ((await secondRow.getAttribute("aria-selected")) !== "true") {
        await secondRow.getByText("A second post below it.").click();
      }
      await expect(secondRow).toHaveAttribute("aria-selected", "true");
      await secondRow.focus();
      await page.keyboard.press("Enter");
      await expect(liveField(page)).toBeFocused();
      await page.keyboard.type("Words under the second post");
      const line = treeOf(page).locator("[data-tree-line]");
      const scrollFits = await line.evaluate((element) => {
        let box = element.parentElement;
        while (box !== null) {
          const overflow = getComputedStyle(box).overflowY;
          if (overflow === "auto" || overflow === "scroll") break;
          box = box.parentElement;
        }
        const scroller = box ?? document.scrollingElement;
        return scroller === null || scroller.scrollHeight <= scroller.clientHeight;
      });
      expect(scrollFits, `${size.width} px: the tree is shorter than the window`).toBe(true);
      const before = await topOf(line);
      const firstRef = `dispatch://${key}/comment/${first}`;
      const replies: string[] = [];
      for (const words of ["A reply above.", "Another reply above.", "A third reply above."]) {
        replies.push(await comment(key, firstRef, words, true));
      }
      for (const reply of replies) {
        await expect(page.locator(`[data-tree-row="comment/${reply}"]`)).toBeVisible();
      }
      await expect(liveField(page)).toBeFocused();
      await expect(liveField(page)).toHaveValue("Words under the second post");
      const after = await topOf(line);
      expect(
        Math.abs(after - before),
        `${size.width} px: the row being written moved from ${before} to ${after}`
      ).toBeLessThan(1);
    });
  }
});

// SLOW(>=2s): a page load, a tree taller than the window, and three rows a session writes.
test("an empty row the person has opened holds nothing still: what arrives above it leaves the person's own post where it is", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 800 });
  await createProject({ key: "EMPTYROW", name: "A row with no words" });
  const key = (await createIssue({ project: "EMPTYROW", title: "An empty row holds nothing" })).key;
  for (let at = 0; at < 10; at += 1) {
    await comment(key, `dispatch://${key}`, `A post above, the ${at + 1} of them.`, true);
  }
  const mine = await comment(key, `dispatch://${key}`, "The post the person wrote.", false);
  const last = await comment(key, `dispatch://${key}`, "The post at the end of the tree.", false);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const post = page.locator(`[data-tree-row="comment/${mine}"]`);
  const end = page.locator(`[data-tree-row="comment/${last}"]`);
  await expect(end).toBeVisible();
  await end.focus();
  await page.keyboard.press("Enter");
  await expect(liveField(page)).toBeFocused();
  await expect(liveField(page)).toHaveValue("");
  const line = treeOf(page).locator("[data-tree-line]");
  const before = await topOf(post);
  const lineBefore = await topOf(line);
  expect(
    before,
    "the person's own post stands on the screen before anything arrives"
  ).toBeGreaterThan(0);
  const mineRef = `dispatch://${key}/comment/${mine}`;
  const replies: string[] = [];
  for (const words of ["A reply above.", "Another reply above.", "A third reply above."]) {
    replies.push(await comment(key, mineRef, words, true));
  }
  for (const reply of replies) {
    await expect(page.locator(`[data-tree-row="comment/${reply}"]`)).toBeVisible();
  }
  await page.waitForTimeout(300);
  const after = await topOf(post);
  expect(
    Math.abs(after - before),
    `the person's own post moved from ${before} to ${after}`
  ).toBeLessThan(1);
  expect(after, "the person's own post is still on the screen").toBeGreaterThan(0);
  expect(
    await topOf(line),
    "the empty row moved down with the rows that arrived above it"
  ).toBeGreaterThan(lineBefore);
  await expect(liveField(page), "the empty row keeps the focus").toBeFocused();
});

// SLOW(>=2s): one page load at 800 px with a chain 21 deep, then the same tree at 1440 and 390 px.
test("the indent stops at 40% of the row, so a deep chain keeps its words, and a shallow row stands where it did", async ({
  page,
}) => {
  await createProject({ key: "DEEPCHAIN", name: "A chain of questions" });
  const key = (await createIssue({ project: "DEEPCHAIN", title: "A chain that goes deep" })).key;
  let under = `dispatch://${key}`;
  const chain: string[] = [];
  for (let step = 0; step < 21; step += 1) {
    const id = await comment(key, under, `A word of the chain, step ${step + 1}.`, step % 2 === 1);
    chain.push(id);
    under = `dispatch://${key}/comment/${id}`;
  }
  const deepest = chain.at(-1) ?? "";
  const second = chain[1] ?? "";
  await page.setViewportSize({ height: 900, width: 800 });
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const words = page.locator(`[data-tree-row="comment/${deepest}"] [data-tree-words]`);
  await expect(words).toBeVisible();
  const wide = await words.evaluate((element) => element.getBoundingClientRect().width);
  expect(wide, "the deepest row keeps room for its words at 800 px").toBeGreaterThanOrEqual(200);

  for (const size of [1440, 390]) {
    await page.setViewportSize({ height: 900, width: size });
    const row = page.locator(`[data-tree-row="comment/${second}"]`);
    await expect(row).toBeVisible();
    const stands = await row.evaluate((element) => {
      const style = getComputedStyle(element);
      const step = Number.parseFloat(style.getPropertyValue("--tree-step"));
      const cap = Number.parseFloat(style.getPropertyValue("--tree-cap"));
      const depth = Number(element.getAttribute("aria-level") ?? "1") - 1;
      return { padding: Number.parseFloat(style.paddingLeft), step: step * Math.min(depth, cap) };
    });
    expect(
      Math.abs(stands.padding - (stands.step + 4)),
      `${size} px: a shallow row stands where its step puts it`
    ).toBeLessThan(0.5);
  }
});

// SLOW(>=2s): five trees of 40 posts, and three rows a session writes far above the reader in each.
test("rows a session writes far above the reader move no row in the window, by a pixel", async ({
  page,
}) => {
  await page.setViewportSize({ height: 1000, width: 800 });
  await arrivalsAboveMoveNothing(page, [
    { project: "FARABOVE" },
    { anchorOff: true, project: "FARANCHOR" },
    { project: "FARREAD", select: false },
    { project: "FARSLOW", slowReads: true },
    { lateGrowth: true, project: "FARLATE", select: false },
  ]);
});

const READ_FAILED = "Couldn't refresh the tree.";

const WRITING = "The first words, written while the tree is read again.";

// SLOW(>=2s): six page loads, one for each width and colour scheme, each with a failed read.
test("a later read of the tree that fails while a person writes keeps the field, its words and the focus, and its line leaves when a read succeeds", async ({
  page,
}) => {
  await createProject({ key: "REREAD", name: "Read the tree again" });
  for (const width of [390, 800, 1440]) {
    for (const scheme of ["light", "dark"] as const) {
      await test.step(`${width} px, ${scheme}`, async () => {
        await page.setViewportSize({ height: 900, width });
        await page.emulateMedia({ colorScheme: scheme });
        const key = (
          await createIssue({ force: true, project: "REREAD", title: "Write while it reads" })
        ).key;
        const tree = `**/api/v2/issues/${key}/tree*`;
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const field = liveField(page);
        await expect(field).toBeFocused();
        await page.keyboard.type(WRITING);
        const typed = await field.elementHandle();
        const kept = async (when: string) => {
          await expect(field, `${when}: the field lost the focus`).toBeFocused();
          await expect(field, `${when}: the field lost its words`).toHaveValue(WRITING);
          expect(
            await field.evaluate((element, before) => element === before, typed),
            `${when}: another field took the place of the one the person typed in`
          ).toBe(true);
        };
        await page.route(tree, (route) => route.fulfill({ body: "{}", status: 500 }));
        await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
        const line = page.getByRole("alert").filter({ hasText: READ_FAILED });
        const unread = page.getByText("The tree could not be read.");
        await expect(line.or(unread), "no read of the tree failed").toBeVisible();
        await kept("the read failed");
        await expect(unread).toHaveCount(0);
        await expect(line).toBeVisible();
        const drawn = await line.evaluate((element) => {
          const box = element.getBoundingClientRect();
          return { height: box.height, right: box.right };
        });
        expect(drawn.height, `${width} px: the line takes more than one line`).toBeLessThanOrEqual(
          20
        );
        expect(drawn.right, `${width} px: the line runs out of the window`).toBeLessThanOrEqual(
          width
        );
        await page.unroute(tree);
        await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
        await expect(line).toHaveCount(0);
        await kept("a read succeeded");
      });
    }
  }
});

const ADDED = " Typed while the issue could not be read.";

// SLOW(>=2s): six page loads, each with two or three failed reads of the issue and their pauses.
test("reads of the issue that fail while a person writes keep the page, the field and its words, and the words are saved afterwards", async ({
  page,
}) => {
  await createProject({ key: "ISSUEREAD", name: "Read the issue again" });
  for (const failures of [2, 3]) {
    for (const kind of ["stored post", "requirement", "new post"] as const) {
      await test.step(`${failures} failed reads, ${kind}`, async () => {
        const key = (
          await createIssue({ force: true, project: "ISSUEREAD", title: "Before the change" })
        ).key;
        const post = await comment(key, `dispatch://${key}`, "A post of the person.", false);
        const row =
          kind === "requirement"
            ? await requirement(key, `dispatch://${key}/comment/${post}`, "The log keeps order.")
            : `comment/${post}`;
        let failed = 0;
        let isDown = false;
        await page.route(
          (url) => url.pathname === `/api/v1/issues/${key}`,
          (route) => {
            if (!isDown || failed >= failures || route.request().method() !== "GET") {
              return route.fallback();
            }
            failed += 1;
            return route.fulfill({ body: "{}", status: 502 });
          }
        );
        await page.goto(`/issues/${key}/conversation?conversation=tree`);
        const drawn = page.locator(`[data-tree-row="${row}"]`);
        await drawn.focus();
        await page.keyboard.press(kind === "new post" ? "Enter" : "e");
        const field = page.getByRole("textbox", { name: "Row words" });
        await expect(field).toBeFocused();
        await page.keyboard.press("End");
        await page.keyboard.type(ADDED);
        const typed = await field.inputValue();

        isDown = true;
        await patchIssue(key, { title: "After the change" });
        await expect.poll(() => failed).toBe(failures);
        await page.waitForTimeout(700);
        await expect(field, "the field and its focus are gone").toBeFocused();
        await expect(field).toHaveValue(typed);
        isDown = false;
        await page.keyboard.press("Escape");
        await expect.poll(() => storedTexts(key)).toContain(typed.trim());
      });
    }
  }
});
