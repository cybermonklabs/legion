/** @stack real a document address lands on anchored comments the server stores */
import type { Locator, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { createComment, createIssue, createIssueArtifact, createProject } from "./api";
import { documentEditor, markSpan } from "./editor";
import { gotoIssue, issuePage, phase, presetTab } from "./issue-page";
import { onScreen } from "./issue-page-i";
import { expect, test } from "./test";

const FAR_QUOTE = "Unique faraway quotation.";
const NEAR_QUOTE = "Paragraph 1: surrounding context";
const FIRST_WORDS = "The first comment stands near the top of the spec.";
const SECOND_WORDS = "The second comment stands far down the spec.";

const LONG_SPEC = [
  "# Long spec",
  ...Array.from(
    { length: 40 },
    (_, index) => `Paragraph ${index}: surrounding context for a long spec.`
  ),
  FAR_QUOTE,
].join("\n\n");

async function seedTwoComments() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: LONG_SPEC, title: "Two comments" });
  const first = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: NEAR_QUOTE },
    body: FIRST_WORDS,
  });
  const second = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: FAR_QUOTE },
    body: SECOND_WORDS,
  });
  if (second.anchor === null) throw new Error("the second comment was stored with no anchor");
  return { first, key: issue.key, markId: second.anchor.mark_id, second };
}

function specView(page: Page): Locator {
  return issuePage(page).locator("[data-view-spec]");
}

async function uncovered(words: Locator): Promise<boolean> {
  return await words.first().evaluate((element) => {
    const box = element.getBoundingClientRect();
    const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    return hit !== null && (element === hit || element.contains(hit));
  });
}

async function expectInView(words: Locator, what: string): Promise<void> {
  await expect
    .poll(async () => (await onScreen(words)) && (await uncovered(words)), {
      message: `${what} does not stand in view below the header`,
    })
    .toBe(true);
}

// SLOW(>=2s): a spec of forty paragraphs with two anchored comments, three addresses opened in turn
test("an address that names the spec and its second comment opens the written spec at that comment after a held read; Conversation and version addresses go where they went", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedTwoComments, async (page, seeded) => {
    const spec = presetPath(seeded.key, "spec");
    const comments = `/api/v1/issues/${seeded.key}/comments`;
    const heldRead = (url: URL): boolean => url.pathname === comments;
    const held = Promise.withResolvers<void>();
    await page.route(heldRead, async (route) => {
      await held.promise;
      await route.continue();
    });
    await gotoIssue(page, `${spec}?comment=${seeded.second.id}`);
    await expect(
      specView(page).locator(documentEditor(page)),
      "the spec's comment address mounts no written spec in the Spec view"
    ).toHaveCount(1);
    await expect(
      issuePage(page).locator("[data-issue-body]"),
      "the spec's comment address draws the outline"
    ).toHaveCount(0);
    held.resolve();
    const card = page.locator(`[data-margin-item="${seeded.second.id}"]`);
    await expect(card, "the second comment draws no card beside the spec").toBeVisible();
    await expectInView(card.getByText(SECOND_WORDS), "the second comment's words");
    await expectInView(markSpan(page, seeded.markId), "the second comment's quote in the spec");
    await page.unroute(heldRead);

    await gotoIssue(page, `${presetPath(seeded.key, "conversation")}?comment=${seeded.first.id}`);
    await expect(
      specView(page),
      "a Conversation address of a comment opens the Spec view"
    ).toHaveCount(0);
    await expect(
      issuePage(page).locator("[data-issue-body]"),
      "a Conversation address of a comment no longer lands in the conversation's outline"
    ).toHaveCount(1);

    await gotoIssue(
      page,
      `/issues/${seeded.key}/artifact/spec?v=1&comment=${encodeURIComponent(seeded.second.id)}`
    );
    await expect(
      specView(page).locator(documentEditor(page)),
      "a versioned address of the spec and its comment mounts no written spec"
    ).toHaveCount(1);
    await expectInView(
      page.locator(`[data-margin-item="${seeded.second.id}"]`).getByText(SECOND_WORDS),
      "the second comment's words under a versioned address"
    );
  });
});

const NOTES = [
  "# Notes",
  ...Array.from(
    { length: 40 },
    (_, index) => `Note ${index}: words that make the document scroll.`
  ),
].join("\n\n");

async function seedNotes() {
  const seeded = await seedTwoComments();
  const notes = await createIssueArtifact(seeded.key, { content: NOTES, name: "notes.md" });
  return { ...seeded, slug: notes.artifact.slug };
}

interface Standing {
  readonly address: string;
  readonly history: number;
  readonly scroll: number;
}

async function standing(page: Page): Promise<Standing> {
  return await page.evaluate(() => ({
    address: `${location.pathname}${location.search}${location.hash}`,
    history: history.length,
    scroll: Math.round(document.scrollingElement?.scrollTop ?? 0),
  }));
}

async function pressOpenTab(page: Page, tab: Locator, what: string): Promise<void> {
  const before = await standing(page);
  await tab.click();
  expect(await standing(page), `a click on the open tab ${what} changed the page`).toEqual(before);
  await tab.focus();
  for (const key of ["Enter", " "]) {
    await page.keyboard.press(key);
    expect(
      await standing(page),
      `${key === " " ? "Space" : key} on the open tab ${what} changed the page`
    ).toEqual(before);
  }
}

async function focusedTab(page: Page): Promise<string | null> {
  return await page.evaluate(() =>
    document.activeElement?.getAttribute("role") === "tab" ? document.activeElement.id : null
  );
}

// SLOW(>=2s): a spec with two comments and a second document, the open tab pressed at three addresses
test("pressing the open tab changes nothing at a document's or a comment's address, the row walks by the design tabs' keys, and View artifacts goes from a document to the list", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedNotes, async (page, seeded) => {
    const at = `/issues/${seeded.key}/artifact/${seeded.slug}?v=1`;
    await gotoIssue(page, at);
    const artifacts = issuePage(page).locator("[data-view-artifacts]");
    await expect(
      artifacts.locator(documentEditor(page)),
      "a document's address mounts no document in Artifacts"
    ).toHaveCount(1);
    await page.evaluate(() => window.scrollTo(0, 600));
    await pressOpenTab(page, presetTab(page, "artifacts"), `Artifacts at ${at}`);
    await expect(artifacts.locator(documentEditor(page))).toHaveCount(1);

    const comment = `${presetPath(seeded.key, "spec")}?comment=${seeded.second.id}`;
    await gotoIssue(page, comment);
    const card = page.locator(`[data-margin-item="${seeded.second.id}"]`);
    await expect(card, "the second comment draws no card beside the spec").toBeVisible();
    await pressOpenTab(page, presetTab(page, "spec"), `Spec at ${comment}`);
    await expect(card, "pressing the open tab let go of the comment").toBeVisible();

    await gotoIssue(page, at);
    await presetTab(page, "artifacts").focus();
    await page.keyboard.press("Home");
    expect(await focusedTab(page), "Home").toBe("issue-dashboard-tab");
    for (const modifier of ["Alt", "Control", "Meta", "Shift"]) {
      await page.keyboard.press(`${modifier}+ArrowRight`);
      expect(await focusedTab(page), `${modifier} with an arrow moved the focus`).toBe(
        "issue-dashboard-tab"
      );
    }
    await page.keyboard.press("End");
    expect(await focusedTab(page), "End").toBe("issue-artifacts-tab");
    await page.keyboard.press("ArrowLeft");
    expect(await focusedTab(page), "an arrow").toBe("issue-threads-tab");
    await page.keyboard.press("Tab");
    expect(await focusedTab(page), "Tab stayed in the row").toBeNull();
    await page.keyboard.press("Shift+Tab");
    expect(await focusedTab(page), "Tab back into the row").toBe("issue-artifacts-tab");
    expect((await standing(page)).address, "walking the row changed the address").toBe(at);
    await page.keyboard.press("ArrowLeft");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, "threads")}$`));
    await presetTab(page, "threads").focus();
    await page.keyboard.press("ArrowRight");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, "artifacts")}$`));

    await gotoIssue(page, at);
    await artifacts.getByRole("link", { exact: true, name: "View artifacts" }).click();
    await expect(page).toHaveURL(new RegExp(`${presetPath(seeded.key, "artifacts")}$`));
    await expect(
      artifacts.getByRole("link", { name: "notes.md" }),
      "View artifacts draws no list"
    ).toBeVisible();
  });
});
