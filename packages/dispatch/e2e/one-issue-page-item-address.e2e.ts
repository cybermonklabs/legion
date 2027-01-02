/** @stack real each row reads a conversation tree the server seeded, through the address of one of
 *  its items: a comment, a question or an approval request, of this issue or of another */
import { createIssue, createProject, requestApproval, withOpenedAsk } from "./api";
import { issuePage } from "./issue-page";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const NEW_PAGE = "conversation=tree&issue_page=new";
const GONE = "00000000-0000-0000-0000-000000000000";
const POSTS = 30;
const AS_SESSION = {
  actor: { id: sessionIds.planner, kind: "session" as const },
  as: "agent" as const,
};

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: "ADDR", name: "Item addresses" });
    made = true;
  }
  return (await createIssue({ project: "ADDR", title })).key;
}

function treeRow(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
}

async function postsAbove(key: string): Promise<void> {
  for (let line = 1; line <= POSTS; line += 1) {
    await comment(key, `dispatch://${key}`, `Post ${line} above the one addressed.`, false);
  }
}

async function expectLandedOn(row: Locator, what: string): Promise<void> {
  await expect(row, `${what}: its row is not drawn`).toBeVisible();
  await expect(row, `${what}: its row does not hold the focus`).toBeFocused();
  await expect(row, `${what}: its row is not in the window`).toBeInViewport();
}

// SLOW(>=2s): thirty posts seeded, then a load of each of two addresses.
test.skip("a comment's address on Spec lands on the comment's row in Conversation, focused and in the window, and a gone comment's address says it is not found @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-8370: an item's address lands on its row of the tree once pull request 21416 is on the base.",
    type: "owed",
  },
}, async ({ page }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("A comment addressed under Spec");
  await postsAbove(key);
  const addressed = await comment(
    key,
    `dispatch://${key}`,
    "The comment the address names.",
    false
  );

  await page.goto(`/settings`);
  await page.goto(`/issues/${key}/spec?comment=${addressed}&${NEW_PAGE}`);
  await expectLandedOn(treeRow(page, addressed), "?comment= under Spec");

  await page.goto(`/settings`);
  await page.goto(`/issues/${key}/spec?comment=${GONE}&${NEW_PAGE}`);
  await expect(
    page.getByRole("heading", { name: "Comment not found" }),
    "a gone comment's address under Spec says nothing of it"
  ).toBeVisible();
});

// SLOW(>=2s): an approval request written and answered, and a load of its link.
test.skip("a link to an approval request opens the place that draws the request, not the Decisions tab with the request dropped @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-1253: nothing sends an approval request's address from Decisions to the Spec; it comes after the landing of pull request 21416.",
    type: "owed",
  },
}, async ({ page }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await createProject({ key: "ADDR", name: "Item addresses" });
  made = true;
  const issue = await createIssue({
    project: "ADDR",
    spec: ["## Requirements", "", ":::requirement{#r-one}", "The one statement.", ":::", ""].join(
      "\n"
    ),
    title: "An approval request addressed",
  });
  const requested = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "Read it back." }, AS_SESSION)
  );
  const askId = requested.ask.id;

  await page.goto(`/issues/${issue.key}/decisions?ask=${askId}&${NEW_PAGE}`);
  await expect(
    page,
    "the approval request's link does not land on the spec's address with the request marked"
  ).toHaveURL(new RegExp(`/issues/${issue.key}/spec\\?(.*&)?mark=${askId}(&|$)`));
  const spec = issuePage(page).locator("#issue-spec-panel");
  await expect(spec, "the Spec tab is not drawn at the approval request's address").toBeVisible();
  await expect
    .poll(() => spec.evaluate((panel) => panel.contains(document.activeElement)), {
      message: "the approval request's address leaves the focus outside the Spec tab",
    })
    .toBe(true);
});

// SLOW(>=2s): two branches seeded, a zoom into one, and a press on a link into the other.
test.skip("a link to a comment of another branch, followed while the reader is zoomed into one branch, lands on the comment's row with the zoom ended @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-8370: an item's address lands on its row of the tree once pull request 21416 is on the base.",
    type: "owed",
  },
}, async ({ page }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const key = await newIssue("A link followed out of a zoom");
  const first = await comment(key, `dispatch://${key}`, "The first branch.", false);
  const target = await comment(
    key,
    `dispatch://${key}/comment/${first}`,
    "The reply the link names.",
    false
  );
  await postsAbove(key);
  const second = await comment(
    key,
    `dispatch://${key}`,
    `The second branch cites dispatch://${key}/comment/${target} as its source.`,
    false
  );

  await page.goto(`/issues/${key}/conversation?${NEW_PAGE}`);
  const branch = treeRow(page, second);
  await branch.locator("[data-tree-bullet]").click();
  await page.getByRole("menuitem", { name: /^Zoom in/ }).click();
  const crumbs = page.locator("[data-tree-crumbs] button");
  await expect(crumbs.first(), "the zoom into the second branch drew no way back").toBeVisible();
  await expect(treeRow(page, first), "the zoom drew the first branch").toHaveCount(0);

  await branch.locator("[data-tree-words] a").first().click();
  await expectLandedOn(treeRow(page, target), "a link to another branch's comment");
  await expect(crumbs, "the landing on another branch left the zoom").toHaveCount(0);
});

// SLOW(>=2s): two issues seeded, and a load of the address of one's comment under the other's key.
test.skip("a comment's address under another issue's key lands on the comment's row in the issue that holds it @owed", {
  annotation: {
    description:
      "Owed on dispatch://INFRA-8370: an item's address lands on its row of the tree once pull request 21416 is on the base.",
    type: "owed",
  },
}, async ({ page }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const other = await newIssue("The issue whose key the address names");
  const owner = await newIssue("The issue that holds the comment");
  await postsAbove(owner);
  const held = await comment(owner, `dispatch://${owner}`, "The comment held elsewhere.", false);

  await page.goto(`/issues/${other}/comments/${held}?${NEW_PAGE}`);
  await expect(
    page,
    "the address under another issue's key does not move to the issue that holds the comment"
  ).toHaveURL(new RegExp(`/issues/${owner}/`));
  await expectLandedOn(treeRow(page, held), "a comment's address under another key");
});
