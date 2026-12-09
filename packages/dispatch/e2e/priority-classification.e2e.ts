/** Reads a numeric priority and its description in Chromium's accessibility tree on the Issues
 *  list, the same issue's page, its project's board and the Inbox. Each surface has separate
 *  classification, delivery-rank, effects and retirement steps so a missing fact has its own
 *  failure. The code-effects read and the shared-parts census run separately from this browser
 *  check.
 *  @stack real the server resolves the child's inherited P0, assigns its ask to the signed-in
 *  reader and supplies that same issue to all four pages */
import { createAsk, createIssue, getIssue, patchIssue } from "./api";
import { listTrigger } from "./filters";
import { inboxRow } from "./inbox-pane";
import { LIST_PROJECTS, LIST_READER, listRow, seedIssuesList } from "./issues-list-seed";
import { expect, type Locator, type Page, test } from "./test";

const TITLE = "Verify package signature provenance";
const QUESTION = "Which signing certificates need review?";
const SURFACES = ["Issues list", "issue page", "board", "Inbox"] as const;
type Surface = (typeof SURFACES)[number];

interface PrioritySeed {
  readonly askId: string;
  readonly key: string;
  readonly source: string;
}

test.use({ signedIn: LIST_READER });

/** Only five issues: the seed's three named roots, one hidden issue and the child read on every
 *  page. The child has no own priority, so substituting its own value cannot pass the P0 read. */
async function seedPriority(): Promise<PrioritySeed> {
  const seed = await seedIssuesList({
    claims: false,
    hidden: 1,
    labelled: 0,
    pins: false,
    shown: 0,
  });
  await patchIssue(seed.a1, { priority: 0 });
  const child = await createIssue({ parent: seed.a1, project: LIST_PROJECTS.a, title: TITLE });
  await patchIssue(child.key, { assignee: LIST_READER, status: "todo" });
  const issue = await getIssue(child.key, { login: LIST_READER });
  expect(issue.key, "the reader read the seeded child").toBe(child.key);
  expect(issue.title).toBe(TITLE);
  expect(issue.parent).toBe(seed.a1);
  expect(issue.priority, "the child inherits rather than setting P0").toBeNull();
  expect(issue.resolved_priority, "the server gives the child a numeric P0").toBe(0);
  expect(issue.priority_from).toBe(seed.a1);
  expect(issue.assignee).toBe(LIST_READER);
  const ask = await createAsk(
    issue.key,
    { question: QUESTION },
    { actor: { id: "e2e-priority-classification", kind: "session" }, as: "agent" }
  );
  expect(ask.issue_key, "the Inbox question belongs to the same child").toBe(issue.key);
  return { askId: ask.id, key: issue.key, source: seed.a1 };
}

/** Reaches the numeric mark through the existing page and row selectors, checking the issue's
 *  key, title and inherited source before reading its description. */
async function openMark(page: Page, surface: Surface, seed: PrioritySeed): Promise<Locator> {
  await page.setViewportSize({ height: 900, width: surface === "board" ? 1920 : 1440 });
  let owner: Locator;
  switch (surface) {
    case "Issues list":
      await page.goto("/issues");
      owner = listRow(page, seed.key);
      await expect(owner).toHaveRole("row");
      await expect(owner).toContainText(TITLE);
      await expect(owner.getByRole("link", { exact: true, name: seed.key })).toHaveAttribute(
        "href",
        `/issues/${seed.key}`
      );
      break;
    case "issue page":
      await page.goto(`/issues/${seed.key}`);
      await expect(page).toHaveURL(new RegExp(`/issues/${seed.key}$`));
      owner = page.getByTestId("issue-header");
      await expect(owner).toContainText(seed.key);
      await expect(owner).toContainText(TITLE);
      break;
    case "board":
      await page.goto(`/projects/${LIST_PROJECTS.a}/issues`);
      await page.getByRole("button", { exact: true, name: "Board" }).click();
      owner = page.getByRole("article", { exact: true, name: `${seed.key} ${TITLE}` });
      await expect(owner).toHaveAttribute("data-board-card", seed.key);
      await expect(owner.getByRole("link", { name: `${seed.key} ${TITLE}` })).toHaveAttribute(
        "href",
        `/issues/${seed.key}`
      );
      break;
    case "Inbox": {
      await page.goto("/");
      owner = inboxRow(page, seed.askId);
      await expect(owner).toHaveCount(1);
      await expect(owner).toContainText(QUESTION);
      await expect(owner.getByRole("link", { name: seed.key })).toHaveAttribute(
        "href",
        `/issues/${seed.key}/asks/${seed.askId}`
      );
      const tag = owner.getByRole("img", { exact: true, name: `P0, from ${seed.source}` });
      await expect(tag).toHaveAttribute("data-inbox-priority", "P0");
      await expect(tag).toHaveText("P0");
      return tag;
    }
  }
  await expect(owner).toHaveCount(1);
  await expect(owner.getByRole("link", { exact: true, name: seed.source })).toHaveAttribute(
    "href",
    `/issues/${seed.source}`
  );
  const mark = listTrigger(owner, `Priority of ${seed.key}`);
  await expect(mark).toHaveText("P0");
  await expect(mark).toHaveAccessibleName(`Priority of ${seed.key} P0`);
  return mark;
}

/** Reads Chromium's actual accessibility node, not the DOM attribute or production words. The
 *  selector has already proved the mark belongs to this issue; its name is unique on the page. */
async function accessibleDescription(page: Page, mark: Locator, name: string): Promise<string> {
  await expect(mark).toBeVisible();
  await expect(mark).toHaveAccessibleName(name);
  const cdp = await page.context().newCDPSession(page);
  try {
    await cdp.send("Accessibility.enable");
    const { nodes } = await cdp.send("Accessibility.getFullAXTree");
    const matches = nodes.filter((node) => !node.ignored && node.name?.value === name);
    expect(matches, "one accessibility node names the selected numeric mark").toHaveLength(1);
    const description: unknown = matches[0]?.description?.value;
    // Keep a missing description as an empty reading so every surface and every fact reports
    // its failure, rather than abandoning the remaining pages after the first missing one.
    return typeof description === "string" ? description : "";
  } finally {
    await cdp.detach();
  }
}

/** Semantic assertions are deliberately independent of the production description. */
async function expectMeaning(description: string): Promise<void> {
  await test.step("classification", async () => {
    expect
      .soft(description, "the numeric level is a classification")
      .toMatch(/\blevel is a classification\b/i);
  });
  await test.step("delivery rank", async () => {
    expect
      .soft(description, "the level does not order delivery rank")
      .toMatch(/\blevel does not order delivery rank\b/i);
    expect
      .soft(description, "all three delivery decisions follow board rank")
      .toMatch(
        /\badmission line\b[^.]*\bmerge window\b[^.]*\bnext issue to take\b[^.]*\bfollow board rank\b/i
      );
  });
  await test.step("effects", async () => {
    expect
      .soft(description, "P0 still permits a start outside the admission cap")
      .toMatch(
        /\bP0\b[^.]*\bstill (?:lets|allows)\b[^.]*\bstart outside (?:the )?admission cap\b/i
      );
    expect
      .soft(description, "the separate P0 bound still applies when configured")
      .toMatch(/\bsubject to\b[^.]*\bseparate P0 bound\b[^.]*\bwhen\b[^.]*\bconfigured\b/i);
    expect
      .soft(description, "no retired P0 effect is claimed")
      .not.toMatch(
        /\b(?:weighted wakes?|wake weighting|launch pacing|model[ -](?:class|capacity)|PriorityClass|fallback)\b/i
      );
  });
  await test.step("retirement", async () => {
    const effects =
      description
        .split(/[.!?]/)
        .map((sentence) => sentence.trim())
        .find((sentence) => /\bP0\b.*\badmission cap\b/i.test(sentence)) ?? "";
    expect
      .soft(effects, "the remaining effects last until a later change retires them")
      .toMatch(/^Until a later change retires them\b/);
    expect
      .soft(effects, "the effects sentence names no issue")
      .not.toMatch(/\b[A-Z][A-Z0-9_]*-\d+\b/);
    expect
      .soft(effects, "the effects sentence holds no link")
      .not.toMatch(/(?:https?|dispatch):\/\//i);
  });
}

// SLOW(>=2s): a five-issue API seed and an ask, followed by four real page loads and their
// Chromium accessibility trees. No @pr tag: the real-stack pull-request lane is at its cap.
test("a numeric priority describes its classification and remaining P0 effects on all four pages", async ({
  page,
}, testInfo) => {
  const seed = await seedPriority();
  const readings: { surface: Surface; key: string; description: string }[] = [];
  for (const surface of SURFACES) {
    await test.step(surface, async () => {
      const mark = await openMark(page, surface, seed);
      const name = surface === "Inbox" ? `P0, from ${seed.source}` : `Priority of ${seed.key} P0`;
      const description = await accessibleDescription(page, mark, name);
      readings.push({ surface, key: seed.key, description });
      if (surface !== "Inbox") {
        expect
          .soft(description, "the inherited source description is preserved")
          .toContain(`P0, from ${seed.source}`);
      }
      await expectMeaning(description);
    });
  }
  await testInfo.attach("priority-accessibility-readings", {
    body: JSON.stringify(readings, null, 2),
    contentType: "application/json",
  });
});
