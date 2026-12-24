/** @stack real
 *  The spec is drawn by the live Proof editor over the document's Yjs socket (`/ws/doc`); the
 *  priority's description is the server's stored description, drawn in the same editor; the
 *  comment, on today's page and as a row of the new page, is drawn from the display tree the
 *  server sends for it; and each hover card reads the reference's target from the server. */
import { createComment, createIssue, createPriority, createProject, editArtifact } from "./api";
import { documentEditor, focusEditable, openSpec } from "./editor";
import { DESKTOP, focusRow, nodeRow, openIssue, rowWords } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expandedComment } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const LINK_WORDS = "the spec rule";

const MARKED_WORD = "spec";

const SPEC_LEAD = "The rule this issue keeps is";

const TITLE = "One link around marked words";

const F_PRESSES = 20;

const OWN_STOP = "the comment's link";

function markedLinkText(key: string): string {
  return `${SPEC_LEAD} [the **${MARKED_WORD}** rule](dispatch://${key}/spec).`;
}

function specLinkSelector(key: string): string {
  const reference = `dispatch://${key}/spec`;
  return [
    `a[data-dispatch-href="${reference}"]`,
    `a[data-dispatch-ref="${reference}"]`,
    `a[data-row-reference="${reference}"]`,
    `a[href="/issues/${key}/spec"]`,
  ].join(", ");
}

async function expectOneLink(scope: Locator, key: string, drew: string): Promise<Locator> {
  const anchors = scope.locator(specLinkSelector(key));
  await expect(anchors.first(), `${drew} as no link at all`).toBeVisible();
  const n = await anchors.count();
  expect(n, `${drew} as ${n} links`).toBe(1);
  const link = scope.getByRole("link", { exact: true, name: LINK_WORDS });
  await expect(link, `${drew} under another name than "${LINK_WORDS}"`).toHaveCount(1);
  await expect(
    link.locator("strong"),
    `${drew} without "${MARKED_WORD}" in strong inside it`
  ).toHaveText(MARKED_WORD);
  return link;
}

async function expectSpecCard(
  page: Page,
  link: Locator,
  key: string,
  where: string
): Promise<void> {
  await link.hover();
  const card = page.getByRole("tooltip");
  await expect(card, `the link in ${where} opened no hover card`).toBeVisible();
  const ofLink = `the hover card of the link in ${where}`;
  await expect(card, `${ofLink} does not name the issue by its key`).toContainText(key);
  await expect(card, `${ofLink} does not name the issue by its title`).toContainText(TITLE);
  await expect(card, `${ofLink} draws no words of the spec`).toContainText(SPEC_LEAD);
  await page.keyboard.press("Escape");
  await expect(card, `Escape left the hover card of the link in ${where} open`).toHaveCount(0);
  await page.mouse.move(0, 0);
}

function otherSpecLinkFocused(link: Locator, key: string): Promise<string | null> {
  return link.evaluate((own, selector) => {
    const active = document.activeElement;
    if (active === null || active === own || !active.matches(selector)) return null;
    return active.outerHTML;
  }, specLinkSelector(key));
}

// SLOW(>=2s): an issue whose spec and comment hold the link and a priority whose description holds
test("a link whose words hold a mark is one link on today's page, in the document and on the new page", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: TITLE });
  const text = markedLinkText(issue.key);
  await editArtifact(issue.primary_artifact_id, {
    ops: [{ after: "end", markdown: text, op: "insert" }],
  });
  const comment = await createComment(issue.key, { body: text });
  const priority = await createPriority({
    description: text,
    owner: "alice",
    title: "Keep the spec rule",
  });

  const today = await asUser(browser, "alice");
  try {
    const page = await today.newPage();
    await page.setViewportSize(DESKTOP);

    await page.goto(`/issues/${issue.key}/conversation`);
    const card = await expandedComment(page, comment.id);
    const link = await expectOneLink(
      card,
      issue.key,
      "today's page drew the marked link in the comment"
    );
    await expectSpecCard(page, link, issue.key, "the comment on today's page");

    await link.focus();
    await page.keyboard.press("Shift+Tab");
    await expect(link, "Shift+Tab from the comment's link left the focus on it").not.toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      link,
      "Tab from the element before the comment's link does not reach it"
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(link, "Tab from the comment's link left the focus on it").not.toBeFocused();
    expect(
      await otherSpecLinkFocused(link, issue.key),
      "Tab from the comment's link stopped on another anchor of it"
    ).toBeNull();

    await openSpec(page, issue.key, LINK_WORDS);
    const specLink = await expectOneLink(
      documentEditor(page),
      issue.key,
      "the spec's editor on today's page drew the marked link"
    );
    await expectSpecCard(page, specLink, issue.key, "the spec's editor");

    await page.goto(`/priorities/${priority.id}`);
    const description = page.getByRole("textbox", { exact: true, name: "Description" });
    await expectOneLink(
      description,
      issue.key,
      "the priority's Description preview drew the marked link"
    );
    await focusEditable(description);
    await expectOneLink(
      description,
      issue.key,
      "the priority's Description editor drew the marked link"
    );
  } finally {
    await today.close();
  }

  const outline = await asUser(browser, "alice");
  try {
    await withIssuePage(outline, "alice");
    const page = await outline.newPage();
    await page.setViewportSize(DESKTOP);

    await openIssue(page, issue.key);
    const link = await expectOneLink(
      rowWords(nodeRow(page, comment.id).first()),
      issue.key,
      "the new page drew the marked link in the comment's row"
    );

    await focusRow(page, comment.id);
    const own = await link.elementHandle();
    const stops: string[] = [];
    for (let press = 0; press < F_PRESSES; press += 1) {
      await page.keyboard.press("f");
      stops.push(
        await page.evaluate(
          ([selector, ownLink, ownStop]) => {
            const on = document.activeElement;
            if (on === ownLink) return ownStop;
            return on?.matches(selector) ? `another link to the spec: ${on.outerHTML}` : "";
          },
          [specLinkSelector(issue.key), own, OWN_STOP] as const
        )
      );
    }
    expect(stops, "f on the comment's row never stopped on its link").toContain(OWN_STOP);
    expect(
      stops.filter((stop) => stop !== OWN_STOP && stop !== ""),
      "f on the comment's row stopped on another anchor of its link"
    ).toEqual([]);
  } finally {
    await outline.close();
  }
});
