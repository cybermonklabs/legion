/** @stack real the issue, a person's post in its tree, a Legion daemon's message and the reader's
 *  pin of that message are written through the API */
import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { KEY_REPORTS } from "../web/src/features/issue-page/page-structure";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { createIssue, createMessage, createProject, putIssueState } from "./api";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { DESKTOP } from "./issue-page-g";
import { pinsList } from "./issue-page-h";
import { daemonOf, historyItem } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { comment } from "./tree-arrivals";

test.use({ conversation: "rule" });

async function seedPinnedAgentsTurn(): Promise<{ key: string; message: string; post: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "An agents' turn a pin names" });
  const post = await comment(
    key,
    `dispatch://${key}`,
    "A person's post, the tree's one row.",
    false
  );
  const message = await createMessage(
    key,
    { body: "The agents' turn the reader pinned." },
    daemonOf("CORE")
  );
  await putIssueState(key, {
    dismissed: [pinnedItemMarker(conversationItemId("message", message.id))],
  });
  return { key, message: message.id, post };
}

test("a pin's link to an agents' turn lands the tree on its nearest drawn row with the note that the thread is in the history, and keeps Details open at the turn marked", async ({
  context,
  page,
}) => {
  const seeded = await seedPinnedAgentsTurn();
  await withIssuePage(context, "alice");
  await page.setViewportSize(DESKTOP);
  const address = buildIssuePath({ id: seeded.message, key: seeded.key, kind: "message" });
  const tree = page.getByTestId("tree-tab");
  const row = tree.locator(`[data-tree-row="comment/${seeded.post}"]`);
  await gotoIssue(page, `/issues/${seeded.key}/conversation`);
  await expect(row, "the tree does not draw the person's post").toBeVisible();
  await openDetails(page);
  const link = pinsList(page)
    .locator(`[data-pin="${conversationItemId("message", seeded.message)}"]`)
    .getByRole("link");
  await expect(link, "Pinned does not link the agents' turn's address").toHaveAttribute(
    "href",
    address
  );
  await link.click();
  await expect(page).toHaveURL(new RegExp(`${address}$`));

  await expect(row, "the pin's link landed the tree on no row").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(
    row.locator("[data-tree-told]"),
    "the tree's landing did not say at its row that the thread is in the history"
  ).toHaveText(KEY_REPORTS.agents_thread);
  await expect(
    tree.locator("[data-tree-refusal]"),
    "the tree drew its note as a refusal"
  ).toHaveCount(0);
  await expect(row).toBeInViewport();
  await expect(
    tree.locator(`[data-tree-row="message/${seeded.message}"]`),
    "the tree drew the agents' turn"
  ).toHaveCount(0);

  await expect(marginShell(page), "the pin's link closed Details").toBeVisible();
  const turn = historyItem(page, seeded.message);
  await expect(turn, "the pin's link did not mark the agents' turn").toHaveAttribute(
    "aria-current",
    "true"
  );
  await expect(turn).toBeInViewport();
});
