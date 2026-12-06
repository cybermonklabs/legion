/** @stack real the issue's role holders and a role mention delivered */
import {
  collaboratorRowNameSelector,
  expectCollaboratorsWhileListenerDown,
  getPublishedMessages,
  liveTester,
  newReviewer,
  oldImplementer,
  oldReviewer,
  seedCollaboratorsFixture,
  setListsState,
} from "./agents";
import { listComments } from "./api";
import { answerTo } from "./keyed-writes";
import { openRefPicker, pickerRows } from "./ref-picker";
import { expect, type Locator, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

// An issue's agents stay reachable from its page once they stop (dispatch://INFRA-470): the
// Collaborators tab lists everyone who worked the issue, running or not, each agent one click from
// its live conversation, and the mention picker offers the issue's Legion roles nobody live holds
// under "Not running", addressed to the role rather than to a session that has ended.

/** An agent's own row name in the Legion agents section. */
function agentRowName(legion: Locator, sessionId: string): Locator {
  return legion.locator(collaboratorRowNameSelector(sessionId));
}

// No `@phone` tag: this row starts at the project's own desktop width and narrows the window
// itself, so under `iphone` it would start from the wrong layout.
// @pr: The Collaborators tab's only row: the issue's people and its Legion agents, running or not.
test("the Collaborators tab lists an issue's people and its Legion agents, running or not @pr", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/collaborators`);
    await expect(page.getByRole("tab", { name: "Collaborators" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    // People, with how each of them worked the issue.
    const people = page.getByRole("region", { name: "People" });
    await expect(people.getByRole("listitem").filter({ hasText: "alice" })).toContainText(
      "assignee"
    );
    await expect(people.getByRole("listitem").filter({ hasText: "bob" })).toContainText("posted");

    // The Legion agents, by role in workflow order (`LEGION_ROLES`), each role's newest first.
    const legion = page.getByRole("region", { name: "Legion agents" });
    await expect(legion.getByRole("heading", { level: 3 })).toHaveText([
      "implementer",
      "tester",
      "reviewer",
    ]);
    const reviewers = legion.getByRole("region", { name: "reviewer" });
    const reviewerNames = reviewers.locator("[data-collaborator] [data-agent-name]");
    await expect(reviewerNames).toHaveCount(2);
    expect(
      await reviewerNames.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("data-agent-name"))
      )
    ).toEqual([newReviewer, oldReviewer]);
    // Only the old reviewer's own row names its replacement; the newest row names nobody else.
    // The row is found by the name it carries as its own (`data-collaborator`): the old row also
    // holds the new session's name, in the line that says what replaced it, so a row selected by
    // any name inside it would match both.
    const rowOf = (sessionId: string) =>
      reviewers
        .getByRole("listitem")
        .filter({ has: page.locator(collaboratorRowNameSelector(sessionId)) });
    await expect(rowOf(oldReviewer).locator(`[data-replaced-by="${newReviewer}"]`)).toContainText(
      `replaced by Legion reviewer · ${issueKey}`
    );
    await expect(rowOf(newReviewer).locator("[data-replaced-by]")).toHaveCount(0);

    // Each agent's running state, as the agents registry has it: the tester is live, and every
    // session the listener has lost reads as stopped.
    await expect(agentRowName(legion, liveTester)).toHaveAttribute("data-agent-state", "running");
    await expect(
      agentRowName(legion, liveTester).getByRole("img", { name: "Running" })
    ).toBeVisible();
    for (const stopped of [oldReviewer, newReviewer, oldImplementer]) {
      await expect(agentRowName(legion, stopped)).toHaveAttribute(
        "data-agent-state",
        "not-running"
      );
      await expect(
        agentRowName(legion, stopped).getByRole("img", { name: "Not running" })
      ).toBeVisible();
    }

    // A session title is a whole sentence of its own, and the tab holds four of them: the page
    // stays as wide as the window at a desktop width and at a phone's.
    await assertPageFits(page);
    await page.setViewportSize({ height: page.viewportSize()?.height ?? 800, width: 390 });
    await expect(agentRowName(legion, oldReviewer)).toBeVisible();
    await assertPageFits(page);

    // A stopped agent is one click from the conversation it had, which names it.
    await agentRowName(legion, oldReviewer).getByRole("link").click();
    await expect(page).toHaveURL(`/agents/${oldReviewer}/live`);
    await expect(
      page.getByRole("heading", { level: 1 }).locator(`[data-agent-name="${oldReviewer}"]`)
    ).toBeVisible();
    await page.goBack();
    await agentRowName(legion, oldImplementer).getByRole("link").click();
    await expect(page).toHaveURL(`/agents/${oldImplementer}/live`);
    await expect(
      page.getByRole("heading", { level: 1 }).locator(`[data-agent-name="${oldImplementer}"]`)
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// The tab asks no listener: the issue's Legion agents are Dispatch's own record of its role
// holders (`issueCollaboratorsOf`, packages/envoy/internal/dispatch/api/issue_collaborators.go).
// So a listener that answers none of its list reads takes none of them away: the read answers
// `legion_registry: "ok"` and every pair the daemon published, by role in workflow order and each
// role's newest first, the old reviewer replaced by the new one at the new one's start; and the
// tab lists them under their roles, with no notice that Legion's record could not be read. Whether
// a session runs is the listener's to say, so this row reads no running state.
test("the Collaborators tab lists the issue's Legion agents while the Envoy listener is unreachable", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture();
  await setListsState("down");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const collaborators = answerTo(page, "GET", `/api/v1/issues/${issueKey}/collaborators`);
    await page.goto(`/issues/${issueKey}/collaborators`);
    const tab = page.getByRole("tabpanel", { name: "Collaborators" });
    await expectCollaboratorsWhileListenerDown(collaborators, issueKey, tab);

    const people = tab.getByRole("region", { name: "People" });
    await expect(people.getByRole("listitem").filter({ hasText: "alice" })).toContainText(
      "assignee"
    );
    await expect(people.getByRole("listitem").filter({ hasText: "bob" })).toContainText("posted");
  } finally {
    await alice.close();
  }
});

test("the mention picker offers the issue's stopped roles and sends one as a role mention", async ({
  browser,
}) => {
  const { issueKey, tokens } = await seedCollaboratorsFixture();
  // On the closed issue itself, which is this issue's whole point: a finished issue's agents are
  // asked from its own page, so the composer is the one a closed issue keeps and the comment is a
  // closed issue's comment.
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const list = await openRefPicker(field, "@");

    // Every role is one group, the live one and the two nobody holds alike, each row its own
    // token: the live tester first, then the issue's stopped roles in workflow order, the
    // implementer before the reviewer. The two reviewer sessions of one token are one row.
    await expect
      .poll(async () => (await pickerRows(list)).filter((row) => row.startsWith("Roles: ")))
      .toEqual([
        `Roles: ${tokens.tester}`,
        `Roles: ${tokens.implementer}`,
        `Roles: ${tokens.reviewer}`,
      ]);
    // A role no live agent holds says so under its token, beside the session that held it last.
    const reviewer = list.getByRole("option", { name: tokens.reviewer });
    await expect(reviewer).toContainText("reviewer · not running");
    await expect(reviewer).toContainText(`Legion reviewer · ${issueKey}`);

    // Choosing the reviewer addresses the comment to its role, not to a session that has ended.
    await reviewer.click();
    await expect(field).toHaveValue(`[@${tokens.reviewer}](dispatch://role/${tokens.reviewer})`);
    await field.press("End");
    await field.pressSequentially(" please review the fix");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toHaveValue("");
    await expect
      .poll(
        async () =>
          (await listComments(issueKey)).find((comment) =>
            comment.body.endsWith("please review the fix")
          )?.mentions?.[0]?.target
      )
      .toBe(`role:${tokens.reviewer}`);
  } finally {
    await alice.close();
  }
});

// What a stopped role's mention does once it is sent. The reader links the role, because the
// issue's collaborators record it (`role-holders.ts`). No live session holds the implementer, and
// the role read's no-holder 404 does not say that its project answers (the fake's answering flag
// is false), so the Go API queues the mention for the role (`unheldRoleTarget`, `keptForRole`): it
// publishes it on the role's topic, where the listener defers it for the role's next holder and
// reports the role's wake to Legion, and records the attempt queued, naming no session. The
// comment's card says it is queued for the role, with no Retry: the listener stored it, and a
// second copy would add nothing.
test("a stopped role's mention is stored as a link to the role and queued for the role, with no Retry", async ({
  browser,
}) => {
  const { issueKey, tokens } = await seedCollaboratorsFixture();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const list = await openRefPicker(field, "@");
    // The row says the role's state, and nothing of what a send to it does.
    const implementer = list.getByRole("option", { name: tokens.implementer });
    await expect(implementer).toContainText("implementer · not running");
    await expect(implementer).not.toContainText("told");
    await implementer.click();
    await expect(field).toHaveValue(
      `[@${tokens.implementer}](dispatch://role/${tokens.implementer})`
    );
    await field.press("End");
    await field.pressSequentially(" please take the fix");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toHaveValue("");

    // The stored comment draws the role as its token, linked to the role's page, and never as
    // the words of a target that does not exist.
    const card = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .filter({ hasText: "please take the fix" });
    const role = card.locator(`a[href="/agents?role=${tokens.implementer}"]`);
    await expect(role).toHaveText(`@${tokens.implementer}`);
    await expect(card.locator("[data-dispatch-missing]")).toHaveCount(0);

    // The mention is queued for the role: its card says the listener defers it for the role's
    // next holder, offers no Retry, and does not read as failed.
    const deliveries = card.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(
      `Queued for role:${tokens.implementer}. No live session is its holder. The listener defers the message for its next holder, for one hour.`
    );
    await expect(deliveries).not.toContainText("failed");
    await expect(deliveries).not.toContainText("no holder");
    await expect(deliveries.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
    const stored = (await listComments(issueKey)).find((comment) =>
      comment.body.endsWith("please take the fix")
    );
    expect(stored?.deliveries).toMatchObject([
      { error: null, session_id: null, state: "queued", target: `role:${tokens.implementer}` },
    ]);
    const published = await getPublishedMessages();
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      dispatch_post: { id: stored?.id, kind: "comment" },
      keep: true,
      source: "dispatch",
      topic: `notifications.role.${tokens.implementer}`,
    });
  } finally {
    await alice.close();
  }
});
