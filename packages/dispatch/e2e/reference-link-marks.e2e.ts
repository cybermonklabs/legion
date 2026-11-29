/** The spec is drawn by the live Proof editor over the document's Yjs socket (`/ws/doc`); the
 *  priority's description is the server's stored description, drawn in the same editor; the
 *  comment, on today's page and as a row of the new page, is drawn from the display tree the
 *  server sends for it; and each hover card reads the reference's target from the server. */
import { createComment, createIssue, createPriority, createProject, editArtifact } from "./api";
import { documentEditor, openSpec } from "./editor";
import { DESKTOP, focusRow, nodeRow, openIssue, rowWords } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { conversationTurn } from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

// A link whose words hold a mark - `[the **spec** rule](dispatch://<key>/spec)` - is one link
// around all its words wherever Dispatch draws it: one anchor holding `the `,
// `<strong>spec</strong>` and ` rule`, one stop of Tab or of the new page's `f`, and one link read
// aloud. Proof's schema ranks `link` first, in the live editor and in the engine that draws a
// stored body, so the mark nests inside the link. Ranked after strong, the link nested inside the
// strong and each surface drew the text as three anchors,
// `<a>the </a><strong><a>spec</a></strong><a> rule</a>`: three links to the one target, each
// reached on its own. The text is seeded through the API before any page loads, as the issue's
// spec, its one comment and a priority's description.

/** The words of the link, as a reader hears its name. */
const LINK_WORDS = "the spec rule";

/** The word of the link the text marks strong. */
const MARKED_WORD = "spec";

/** The words of the spec before the link, which the reference's hover card draws as the spec's. */
const SPEC_LEAD = "The rule this issue keeps is";

/** The issue's title, which the reference's hover card names it by. */
const TITLE = "One link around marked words";

/** More presses of `f` than a comment's row has stops, so the presses pass each stop of the row
 *  at least once. */
const F_PRESSES = 20;

/** What a read after a press of `f` gives where the focus stands on the comment's own link. */
const OWN_STOP = "the comment's link";

/** The one text the spec, the comment and the priority's description each hold. */
function markedLinkText(key: string): string {
  return `${SPEC_LEAD} [the **${MARKED_WORD}** rule](dispatch://${key}/spec).`;
}

/** Every anchor that links to the issue's spec, by each attribute a surface writes the target in:
 *  Proof's editor keeps the reference in `data-dispatch-href` under an empty `href`, a stored
 *  body's reference pass writes it to `data-dispatch-ref` and the spec's address to `href`
 *  (`RefLink.tsx`'s `collectReferenceAnchors`), and a row of the new page marks a reference it
 *  links itself with `data-row-reference`. */
function specLinkSelector(key: string): string {
  const reference = `dispatch://${key}/spec`;
  return [
    `a[data-dispatch-href="${reference}"]`,
    `a[data-dispatch-ref="${reference}"]`,
    `a[data-row-reference="${reference}"]`,
    `a[href="/issues/${key}/spec"]`,
  ].join(", ");
}

/** Waits until `scope` draws a link to the spec, then fails unless it draws exactly one, named
 *  by all the link's words, with its marked word in `strong` inside it. `drew` opens each failure
 *  message: it says which surface drew the link. */
async function expectOneLink(scope: Locator, key: string, drew: string): Promise<Locator> {
  const anchors = scope.locator(specLinkSelector(key));
  await expect(anchors.first(), `${drew} as no link at all`).toBeVisible();
  // A surface draws every anchor of a text in one paint, so once one stands they all do.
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

/** Rests the pointer on `link` and fails unless its hover card opens on the spec's reference: the
 *  card of an issue's spec names the issue by its key and title and draws the spec's words. Then
 *  Escape closes the card and the pointer leaves the page's words. */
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

/** The element holding the focus, as HTML, where it is another anchor that links to the spec than
 *  `link`, else null: focus left on `link` itself, or on anything else, is null. */
function otherSpecLinkFocused(link: Locator, key: string): Promise<string | null> {
  return link.evaluate((own, selector) => {
    const active = document.activeElement;
    if (active === null || active === own || !active.matches(selector)) return null;
    return active.outerHTML;
  }, specLinkSelector(key));
}

/** The comment's Conversation card on today's page, expanded. A collapsed card draws the inert
 *  one-line preview, whose references are spans rather than links; the comment itself, with live
 *  links, is what the expanded card holds. */
async function expandedComment(page: Page, id: string): Promise<Locator> {
  const card = conversationTurn(page, "comment", id);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await expect(card.getByRole("button", { name: "Collapse thread" })).toBeVisible();
  return card;
}

// SLOW(>=2s): an issue whose spec and comment hold the link and a priority whose description holds
// it, then four surfaces read in two contexts - today's Conversation, the spec's live editor, the
// priority's page and the new page - each waited on until its link is drawn, with two hover cards
// and the keys that step through the link.
test("a link whose words hold a mark is one link on today's page, in the document and on the new page", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: TITLE });
  // The text names the issue's own key, so the spec is written once the issue exists.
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

    // Today's Conversation draws the comment from the display tree the server sends.
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = await expandedComment(page, comment.id);
    const link = await expectOneLink(
      card,
      issue.key,
      "today's page drew the marked link in the comment"
    );
    await expectSpecCard(page, link, issue.key, "the comment on today's page");

    // Tab stops on the link once: from the element before it Tab reaches it, and the next Tab
    // leaves it for an element that is no other anchor of it.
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

    // The spec, which today's page draws in the live Proof editor.
    await openSpec(page, issue.key, LINK_WORDS);
    const specLink = await expectOneLink(
      documentEditor(page),
      issue.key,
      "the spec's editor on today's page drew the marked link"
    );
    await expectSpecCard(page, specLink, issue.key, "the spec's editor");

    // The priority's description, which its page draws in the same editor.
    await page.goto(`/priorities/${priority.id}`);
    await expectOneLink(
      page.getByRole("textbox", { exact: true, name: "Description" }),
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

    // The new page draws the comment as a row of its outline, from the same display tree.
    await openIssue(page, issue.key);
    const link = await expectOneLink(
      rowWords(nodeRow(page, comment.id).first()),
      issue.key,
      "the new page drew the marked link in the comment's row"
    );

    // `f` steps through the focused row's links and controls in turn and comes back round to the
    // first (`useTreeKeymap.ts`'s `rowStops`), so `F_PRESSES` presses pass every stop of the row.
    // The keymap moves the focus inside its keydown listener (`tree-link`), which has run once the
    // press resolves, so one read after each press is where `f` left it.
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
