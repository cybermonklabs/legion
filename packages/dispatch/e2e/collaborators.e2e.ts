import type { LegionRole } from "@legion/contracts";

import type { IssueCollaborators } from "../web/src/api/types";
import { issueRoleToken, setListsState, setLiveSessions, setSessionRecord } from "./agents";
import {
  createComment,
  createIssue,
  createMessage,
  createProject,
  listComments,
  patchIssue,
  putIssueRoleHolders,
} from "./api";
import { openRefPicker, pickerRows } from "./ref-picker";
import { expect, type Locator, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

// An issue's agents stay reachable from its page once they stop (dispatch://INFRA-470): the
// Collaborators tab lists everyone who worked the issue, running or not, each agent one click from
// its live conversation, and the mention picker offers the issue's Legion roles nobody live holds
// under "Not running", addressed to the role rather than to a session that has ended.
//
// Fixture: a closed issue assigned to alice, which bob commented on and messaged before the close;
// the Legion agents its role holders name, as the Legion daemon published them while it worked the
// issue: a stopped implementer, one live tester, and two reviewer sessions of one role token, the
// new one replacing the old. Dispatch builds the tab's Legion agents from those publications
// alone (`issueCollaboratorsOf`, packages/envoy/internal/dispatch/api/issue_collaborators.go) and
// each role token from the issue's key, so the live tester's token is the one the listener lists
// it under (`issueRoleToken`).

const spec = "The quick brown fox jumps over the lazy dog.";

const liveTester = "e2e-live-tester";
const oldReviewer = "e2e-old-reviewer";
const newReviewer = "e2e-new-reviewer";
const oldImplementer = "e2e-old-implementer";

interface Fixture {
  readonly issueKey: string;
  readonly tokens: Readonly<Record<"implementer" | "reviewer" | "tester", string>>;
}

/** The bearer options a Legion session of the issue writes with, under the title the daemon
 *  names it by. Dispatch names a session by the newest title it stamped on a write
 *  (`delivery.ResolveSessionTitles`), which is how a session the listener has lost keeps its name. */
function asLegion(sessionId: string, role: LegionRole, issueKey: string) {
  return {
    actor: {
      id: sessionId,
      kind: "session" as const,
      origin: { session_title: `Legion ${role} · ${issueKey}` },
    },
    as: "agent" as const,
  };
}

async function seed(): Promise<Fixture> {
  await createProject({ key: "E2E", name: "Collaborators" });
  const issue = await createIssue({ project: "E2E", spec, title: "Asked after it closed" });
  const issueKey = issue.key;
  await patchIssue(issueKey, { assignee: "alice" });
  await createComment(issueKey, { body: "Bob was here before the close" }, { login: "bob" });
  await createMessage(issueKey, { body: "Bob's question" }, { login: "bob" });

  // The daemon's publications as its claims changed, each the issue's whole set: the implementer;
  // the tester once the implementer's claim ended; the old reviewer beside the tester; the new
  // reviewer in the old one's place. The view lists every pair a publication named, in the stored
  // set or in a change's (`issue.role_holders_changed`), each started when Dispatch first recorded
  // it, so the implementer the last set leaves out is listed too. Each session that stops writes
  // once while it holds its role, which stamps the title it is named by once the listener has lost
  // it.
  await putIssueRoleHolders(issueKey, [{ role: "implementer", session: oldImplementer }]);
  await createComment(
    issueKey,
    { body: "The fix is in." },
    asLegion(oldImplementer, "implementer", issueKey)
  );
  await putIssueRoleHolders(issueKey, [{ role: "tester", session: liveTester }]);
  await putIssueRoleHolders(issueKey, [
    { role: "tester", session: liveTester },
    { role: "reviewer", session: oldReviewer },
  ]);
  await createComment(
    issueKey,
    { body: "A first review." },
    asLegion(oldReviewer, "reviewer", issueKey)
  );
  await putIssueRoleHolders(issueKey, [
    { role: "tester", session: liveTester },
    { role: "reviewer", session: newReviewer },
  ]);
  await createComment(
    issueKey,
    { body: "A second review." },
    asLegion(newReviewer, "reviewer", issueKey)
  );
  await patchIssue(issueKey, { status: "done" }, { login: "bob" });

  const token = (role: LegionRole) => issueRoleToken(issueKey, role);
  await setLiveSessions([
    {
      capabilities: ["aside", "btw", "steer"],
      roles: [token("tester")],
      session_id: liveTester,
      title: `Legion tester · ${issueKey}`,
    },
    { session_id: oldReviewer, title: `Legion reviewer · ${issueKey}` },
    { session_id: newReviewer, title: `Legion reviewer · ${issueKey}` },
    { session_id: oldImplementer, title: `Legion implementer · ${issueKey}` },
  ]);
  for (const stopped of [oldReviewer, newReviewer, oldImplementer]) {
    await setSessionRecord(stopped, "absent");
  }
  return {
    issueKey,
    tokens: {
      implementer: token("implementer"),
      reviewer: token("reviewer"),
      tester: token("tester"),
    },
  };
}

/** The selector for an agent's own row name: the name `Row` marks `data-collaborator`
 *  (`CollaboratorsTab.tsx`), never one that names it as another row's replacement. */
const rowNameSelector = (sessionId: string) =>
  `[data-collaborator] [data-agent-name="${sessionId}"]`;

/** An agent's own row name in the Legion agents section. */
function agentRowName(legion: Locator, sessionId: string): Locator {
  return legion.locator(rowNameSelector(sessionId));
}

// No `@phone` tag: this row starts at the project's own desktop width and narrows the window
// itself, so under `iphone` it would start from the wrong layout.
// @pr: The Collaborators tab's only row: the issue's people and its Legion agents, running or not.
test("the Collaborators tab lists an issue's people and its Legion agents, running or not @pr", async ({
  browser,
}) => {
  const { issueKey } = await seed();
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
      reviewers.getByRole("listitem").filter({ has: page.locator(rowNameSelector(sessionId)) });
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
  const { issueKey, tokens } = await seed();
  await setListsState("down");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const collaborators = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === `/api/v1/issues/${issueKey}/collaborators`
    );
    await page.goto(`/issues/${issueKey}/collaborators`);
    const answer = await collaborators;
    expect(answer.status()).toBe(200);
    const body = (await answer.json()) as IssueCollaborators;
    expect(body).toMatchObject({
      agents: [
        {
          legion: { replaced_by: null, role: "implementer", role_token: tokens.implementer },
          session_id: oldImplementer,
        },
        {
          legion: { replaced_by: null, role: "tester", role_token: tokens.tester },
          session_id: liveTester,
        },
        {
          legion: { replaced_by: null, role: "reviewer", role_token: tokens.reviewer },
          session_id: newReviewer,
        },
        {
          legion: { replaced_by: newReviewer, role: "reviewer", role_token: tokens.reviewer },
          session_id: oldReviewer,
        },
      ],
      legion_registry: "ok",
    });
    const [, , newest, replaced] = body.agents ?? [];
    expect(replaced?.legion?.replaced_at).toBe(newest?.legion?.started_at);

    const tab = page.getByRole("tabpanel", { name: "Collaborators" });
    const legion = tab.getByRole("region", { name: "Legion agents" });
    await expect(legion.getByRole("heading", { level: 3 })).toHaveText([
      "implementer",
      "tester",
      "reviewer",
    ]);
    const names = legion.locator("[data-collaborator] [data-agent-name]");
    await expect(names).toHaveCount(4);
    expect(
      await names.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-agent-name")))
    ).toEqual([oldImplementer, liveTester, newReviewer, oldReviewer]);
    await expect(legion.locator(`[data-replaced-by="${newReviewer}"]`)).toHaveCount(1);
    await expect(
      tab.getByText("Legion's record of this issue's agents could not be read.")
    ).toHaveCount(0);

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
  const { issueKey, tokens } = await seed();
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

// What a stopped role's mention does once it is sent, as main does it. The
// reader links the role, because the issue's collaborators record it (`role-holders.ts`).
// Delivery reads the holder alone (the Go API's `resolveDeliveryTarget`, through the Envoy
// client's `Role`), and a stopped session holds no role, so the mention fails at once and is
// kept for no later holder. The comment's card says so and offers Retry.
test("a stopped role's mention is stored as a link to the role and fails at once, with Retry", async ({
  browser,
}) => {
  const { issueKey, tokens } = await seed();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    const list = await openRefPicker(field, "@");
    // The row says what a send to it does: nobody is told.
    const implementer = list.getByRole("option", { name: tokens.implementer });
    await expect(implementer).toContainText("implementer · not running, not told");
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

    // The mention reached nobody: the role has no holder, and its card says so beside Retry.
    const deliveries = card.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(`role:${tokens.implementer} · failed`);
    await expect(deliveries).toContainText(`no holder for role ${tokens.implementer}`);
    await expect(deliveries.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    const stored = (await listComments(issueKey)).find((comment) =>
      comment.body.endsWith("please take the fix")
    );
    expect(stored?.deliveries).toMatchObject([
      { error: `no holder for role ${tokens.implementer}`, state: "failed" },
    ]);
  } finally {
    await alice.close();
  }
});
