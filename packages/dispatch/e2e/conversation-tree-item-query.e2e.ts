/** @stack real an issue the server seeded, loaded at a tab's address that names one of its items
 *  as ?comment= or ?ask=: the page lands where the item's own address lands, in its row of the
 *  conversation tree or in the document that draws it, and an id the issue holds none of says so in
 *  the tab's place */
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, patchIssue, requestApproval, withOpenedAsk } from "./api";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { expectView, viewPanel } from "./issue-views";
import { onBody } from "./keyboard-issue";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const PROJECT = "QRY";
const GONE = "00000000-0000-0000-0000-000000000000";
const POSTS = 30;
const DESKTOP = { height: 900, width: 1440 };
const AS_SESSION = {
  actor: { id: sessionIds.planner, kind: "session" as const },
  as: "agent" as const,
};

test.beforeEach(async () => {
  await setLiveSessions([{ session_id: sessionIds.planner, title: "Architect" }]);
  await createProject({ key: PROJECT, name: "Item addresses on a tab" });
});

async function newIssue(title: string, parent?: string): Promise<string> {
  const under = parent === undefined ? {} : { parent };
  return (await createIssue({ ...under, project: PROJECT, title })).key;
}

function treeRow(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
}

test.describe("on the conversation tree", () => {
  test.use({ conversation: "rule" });

  // SLOW(>=2s): thirty posts seeded, then a load of each of two addresses from another page.
  test("a comment's id as ?comment= under Spec lands on the comment's row in Conversation, focused and in the window, and a gone comment's id says it is not found in the Spec tab's place", async ({
    page,
  }) => {
    await page.setViewportSize(DESKTOP);
    const key = await newIssue("A comment addressed under Spec");
    for (let line = 1; line <= POSTS; line += 1) {
      await comment(key, `dispatch://${key}`, `Post ${line} above the one addressed.`, false);
    }
    const addressed = await comment(
      key,
      `dispatch://${key}`,
      "The comment the address names.",
      false
    );

    await page.goto("/settings");
    await page.goto(`/issues/${key}/spec?comment=${addressed}`);
    const row = treeRow(page, addressed);
    await expect(row, "?comment= under Spec: its row is not drawn").toBeVisible();
    await expect(row, "?comment= under Spec: its row does not hold the focus").toBeFocused();
    await expect(row, "?comment= under Spec: its row is not in the window").toBeInViewport();
    const at = new URL(page.url());
    expect(at.pathname, "?comment= under Spec did not open Conversation").toBe(
      `/issues/${key}/conversation`
    );
    expect(at.searchParams.get("row")).toBe(`comment/${addressed}`);

    await page.goto("/settings");
    await page.goto(`/issues/${key}/spec?comment=${GONE}`);
    await expect(
      viewPanel(page, "Spec").getByRole("heading", { name: "Comment not found" }),
      "a gone comment's id under Spec says nothing of it in the Spec tab's place"
    ).toBeVisible();
    await expectView(page, "Spec");
  });

  // SLOW(>=2s): an approval request written, and a load of its id under Decisions.
  test("an approval request's id as ?ask= under Decisions opens the spec that draws the request, not Decisions with the request dropped", async ({
    page,
  }) => {
    await page.setViewportSize(DESKTOP);
    const issue = await createIssue({
      project: PROJECT,
      spec: ["## Requirements", "", ":::requirement{#r-one}", "The one statement.", ":::", ""].join(
        "\n"
      ),
      title: "An approval request addressed",
    });
    const requested = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary: "Read it back." }, AS_SESSION)
    );
    const askId = requested.ask.id;

    await page.goto(`/issues/${issue.key}/decisions?ask=${askId}`);
    await expect(
      page,
      "the approval request's id under Decisions does not land on the spec's address with the request"
    ).toHaveURL(new RegExp(`/issues/${issue.key}/spec\\?(.*&)?ask=${askId}(&|$)`));
    await expectView(page, "Spec");
    await expect(
      viewPanel(page, "Spec"),
      "the Spec tab is not drawn at the approval request's address"
    ).toBeVisible();
    await expect(
      page.getByRole("button", { exact: true, name: "Approve" }),
      "the spec at the approval request's address offers no Approve"
    ).toBeVisible();
  });
});

// SLOW(>=2s): the gone comment's read held through the reader opening Details and a live parent removal.
test("a gone comment's line under Spec, drawn after the reader opened Details and a live change took the focused parent link away, keeps the focus on the body and scrolls nothing @webkit", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const parent = await newIssue("Parent");
  const key = await newIssue("Missing comment", parent);
  const read = Promise.withResolvers<void>();
  let held = 0;
  await page.route(
    (url) => url.pathname === `/api/v1/comments/${GONE}`,
    async (route) => {
      held += 1;
      await read.promise;
      await route.continue();
    }
  );

  await page.goto(`/issues/${key}/spec?comment=${GONE}`);
  await expect
    .poll(() => held, { message: "the gone comment's id was not read" })
    .toBeGreaterThan(0);
  const spec = viewPanel(page, "Spec");
  await expect(spec, "the Spec tab is not drawn while the comment is read").toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Comment not found" }),
    "the absent line came before the comment's read answered"
  ).toHaveCount(0);

  await openDetails(page);
  const parentLink = detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", {
    exact: true,
    name: parent,
  });
  await parentLink.evaluate((link) => (link as HTMLElement).focus({ preventScroll: true }));
  await expect(parentLink, "the parent's link in Details took no focus").toBeFocused();
  await patchIssue(key, { parent: null });
  await expect(parentLink, "a cleared parent still draws the parent's link").toHaveCount(0);
  await expect
    .poll(() => onBody(page), {
      message: "the parent's link went and the focus did not fall to the body",
    })
    .toBe(true);

  const offsets = await scrollOffsets(page);
  const before = await offsets();
  read.resolve();
  await expect(
    spec.getByRole("heading", { name: "Comment not found" }),
    "the gone comment's id under Spec says nothing of it in the Spec tab's place"
  ).toBeVisible();
  await expectStillOnBody(page, offsets, before, "the Spec tab drew the absent line in its place");
});
