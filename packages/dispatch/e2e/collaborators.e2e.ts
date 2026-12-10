/** @stack real the issue's role holders and a role mention delivered */
import type { IssueCollaborators } from "../web/src/api/types";
import {
  collaboratorRowNameSelector,
  expectCollaboratorsWhileListenerDown,
  listedSession,
  liveTester,
  newReviewer,
  oldImplementer,
  oldReviewer,
  pollAgentListEvery,
  seedCollaboratorsFixture,
  setListsState,
  setLiveSessions,
} from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  listComments,
  putIssueRoleHolders,
} from "./api";
import { nextFrames } from "./frames";
import { gotoIssue } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { composerField, composerForm } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { answerTo } from "./keyed-writes";
import {
  expectPickerSelection,
  measureMentionLayout,
  mentionFieldGeometry,
  selectedPickerGeometry,
} from "./mention-layout";
import { sql } from "./psql";
import { highlightedRow, openRefPicker, pickerRows } from "./ref-picker";
import { sqlLiteral } from "./seed";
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

// Phone width changes both directory wrapping and the composer's available width.
// SLOW(>=2s): Refreshes real picker rows and checks native textarea layout.
test("the no-tooltip issue page keeps picker selection visible and fits the draft @phone", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture();
  const alice = await asUser(browser, "alice");
  try {
    await pollAgentListEvery(alice, 250);
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize(test.info().project.name === "iphone" ? PHONE : DESKTOP);
    await test.step("native picker and textarea layout on the no-tooltip issue page", async () => {
      await gotoIssue(page, `/issues/${issueKey}/conversation`);
      const layoutForm = composerForm(page);
      const layoutField = composerField(page);
      await expect(layoutForm).toHaveCount(1);
      await expect(layoutField).toHaveCount(1);
      const seen = Date.now() - 5_000;
      const sessions = ["alpha", "beta", "gamma", "delta"].map((name, index) => ({
        ...listedSession(`019b6400-0000-7000-8000-00000000000${index}`, `Picker ${name}`),
        dir: "/workspaces/picker",
        last_seen: seen - index,
        roles: [],
      }));
      await setLiveSessions(sessions);
      const layoutList = await openRefPicker(layoutField, "@p");
      await expect
        .poll(async () =>
          (await pickerRows(layoutList)).filter((row) => row.startsWith("Agents: "))
        )
        .toEqual(sessions.map((session) => `Agents: ${session.title}`));
      await expect(layoutForm.getByRole("textbox", { exact: true, name: "Comment" })).toHaveCount(
        1
      );
      await expect(page.getByRole("listbox")).toHaveCount(1);
      await expect(layoutList).toHaveAttribute("id", /\S/u);
      await expect(layoutField).toHaveAttribute(
        "aria-controls",
        (await layoutList.getAttribute("id")) ?? ""
      );
      const firstId = `ref-picker-agent-${sessions[0]?.session_id}`;
      const secondId = `ref-picker-agent-${sessions[1]?.session_id}`;
      await expectPickerSelection(layoutField, layoutList, firstId, 0);
      // NoTooltips draws the session id and directory on screen, rather than in a title.
      const first = layoutList.getByRole("option").nth(0);
      await expect(first).not.toHaveAttribute("title");
      await expect(first.locator('[aria-hidden="true"][id]')).toHaveText(
        sessions[0]?.session_id ?? ""
      );
      await nextFrames(page);
      const minimum = await mentionFieldGeometry(layoutField);
      expect(minimum.height).toBeGreaterThan(0);
      expect(minimum.height).toBeLessThan(50);
      expect(minimum.maxHeight).toBe(150);

      const probe = await measureMentionLayout(layoutField);
      try {
        // Calibrate the scope with a real selection change before counting unchanged typing.
        await layoutField.press("ArrowDown");
        const moved = await probe.read();
        expect(moved.optionLayouts).toBeGreaterThan(0);
        await expectPickerSelection(layoutField, layoutList, secondId, 1);
        await layoutField.press("ArrowUp");
        await expectPickerSelection(layoutField, layoutList, firstId, 0);
        await nextFrames(page);
        await probe.reset();
        await layoutField.pressSequentially("icker");
        await nextFrames(page);
        const typing = await probe.read();
        await expect(layoutField).toHaveValue("@picker");
        await expect
          .poll(() => pickerRows(layoutList))
          .toEqual(sessions.map((session) => `Agents: ${session.title}`));
        await expectPickerSelection(layoutField, layoutList, firstId, 0);
        expect(typing.scrollReads).toBeGreaterThanOrEqual("icker".length);
        expect.soft(typing.optionLayouts, "unchanged prefix repeats no picker placement").toBe(0);
        expect.soft(typing.autoWrites, "minimum-height typing needs no destructive reset").toBe(0);
        expect.soft(typing.heightWrites, "minimum-height typing writes no height").toBe(0);
        expect.soft(typing.resetReads, "minimum-height typing reads at the held height").toBe(0);
        expect((await mentionFieldGeometry(layoutField)).height).toBe(minimum.height);

        await layoutField.press("ArrowDown");
        await expectPickerSelection(layoutField, layoutList, secondId, 1);
        const before = await selectedPickerGeometry(layoutList);
        expect(before.scrollTop).toBe(0);
        expect(before.portHeight).toBeGreaterThan(0);
        // The list's existing max-h-52 caps its scrollport at 208px.
        expect(before.portHeight).toBeLessThanOrEqual(208);
        const directory = `/workspaces/${"variable-height-directory/".repeat(100)}`;
        await probe.reset();
        await setLiveSessions(
          sessions.map((session, index) => (index === 0 ? { ...session, dir: directory } : session))
        );
        await expect(first).toContainText(directory);
        // The preceding row changes height, not identity or order. No test action scrolls it.
        await expectPickerSelection(layoutField, layoutList, secondId, 1);
        const after = await selectedPickerGeometry(layoutList);
        expect(after.prefixHeight - before.prefixHeight).toBeGreaterThan(before.portHeight);
        expect(after.scrollTop).toBeGreaterThan(before.scrollTop);
        expect(after.height).toBe(before.height);
        const refreshed = await probe.read();
        expect(refreshed.optionLayouts).toBeGreaterThan(0);

        await layoutField.press("Escape");
        await expect(layoutList).toHaveCount(0);
        const longDraft = "A draft line that must wrap. ".repeat(250);
        await probe.reset();
        await layoutField.fill(longDraft);
        await nextFrames(page);
        const growth = await probe.read();
        const grown = await mentionFieldGeometry(layoutField);
        await expect(layoutField).toHaveValue(longDraft);
        expect(grown.inlineHeight).toBe("150px");
        expect(grown.height).toBe(150);
        expect(grown.scrollHeight).toBeGreaterThan(grown.clientHeight);
        expect(growth.autoWrites).toBeGreaterThan(0);
        expect(growth.resetReads).toBeGreaterThan(0);

        // Deletion restores the natural minimum. A send then exercises the host's empty write.
        await layoutField.press("ControlOrMeta+A");
        await layoutField.press("Backspace");
        await nextFrames(page);
        await expect(layoutField).toHaveValue("");
        expect((await mentionFieldGeometry(layoutField)).height).toBe(minimum.height);
        await probe.reset();
        await layoutField.pressSequentially("ok");
        await nextFrames(page);
        const short = await probe.read();
        await expect(layoutField).toHaveValue("ok");
        expect.soft(short.autoWrites, "typing after shrink needs no destructive reset").toBe(0);
        expect.soft(short.heightWrites, "typing after shrink writes no height").toBe(0);
        await layoutForm.getByRole("button", { exact: true, name: "Send" }).click();
        await expect(layoutField).toHaveValue("");
        await nextFrames(page);
        expect((await mentionFieldGeometry(layoutField)).height).toBe(minimum.height);
        await test.info().attach("mention-layout.json", {
          body: JSON.stringify({
            after,
            before,
            grown,
            growth,
            minimum,
            moved,
            refreshed,
            short,
            typing,
          }),
          contentType: "application/json",
        });
      } finally {
        await probe.restore();
      }
    });
  } finally {
    await alice.close();
  }
});

// The desktop Conversation draws a ThreadCard's own inline reply. A phone uses its separate
// thread composer instead, so this row has no @phone tag.
// SLOW(>=2s): Seeds a real conversation around an inline reply and measures native placement.
test("an inline conversation reply keeps the active picker option visible as its field grows", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture();
  await createComment(issueKey, { body: "Earlier conversation line.\n\n".repeat(30) });
  const root = await createComment(issueKey, { body: "The inline picker's thread" });
  await createComment(issueKey, { body: "Later conversation line.\n\n".repeat(30) });
  const session = {
    ...listedSession("019b6400-0000-7000-8000-000000000004", "Picker inline"),
    dir: "/workspaces/picker",
    roles: [],
  };
  await setLiveSessions([session]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(DESKTOP);
    await page.goto(`/issues/${issueKey}/conversation`);
    const turn = page.locator(`[data-turn="comment:${root.id}"]`);
    await turn.getByRole("button", { name: "Expand thread" }).click();
    const form = turn.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    await expect(form).toHaveCount(1);
    await expect(field).toHaveClass(/\bresize-none\b/u);
    // Only the session's title and folder hold `pick`: the seeded role tokens, their details,
    // the people and every row's `dispatch://` address do not, so the parties door lists it alone.
    const list = await openRefPicker(field, "@pick");
    const rows = [`Agents: ${session.title}`];
    await expect.poll(() => pickerRows(list)).toEqual(rows);
    const id = `ref-picker-agent-${session.session_id}`;
    await expectPickerSelection(field, list, id, 0);
    const content = await list.getByRole("option").allTextContents();
    const minimum = await mentionFieldGeometry(field);
    const probe = await measureMentionLayout(field);
    try {
      await probe.reset();
      await field.pressSequentially("er");
      await nextFrames(page);
      await expect(field).toHaveValue("@picker");
      await expect.poll(() => pickerRows(list)).toEqual(rows);
      await expectPickerSelection(field, list, id, 0);
      expect((await mentionFieldGeometry(field)).height).toBe(minimum.height);
      expect((await probe.read()).optionLayouts).toBe(0);

      // Native scrolling puts the active row just inside the page's clipping edge. Comments on
      // both sides of this thread leave room for that scroll in either conversation order.
      await highlightedRow(list).evaluate((row) => {
        row.scrollIntoView({ block: "end" });
        window.scrollBy({
          behavior: "instant",
          top: row.getBoundingClientRect().bottom - document.documentElement.clientHeight + 2,
        });
      });
      await nextFrames(page);
      const before = await selectedPickerGeometry(list);
      const edge = await page.evaluate(() => document.documentElement.clientHeight);
      expect(Math.abs(edge - before.bottom - 2)).toBeLessThanOrEqual(1);
      await expectPickerSelection(field, list, id, 0);
      await probe.reset();

      // One native input grows the field while keeping the query and all selected row data.
      // The caret remains above the edge, so revealing the caret cannot reveal the option.
      const draft = `${"W".repeat(Math.ceil(minimum.width / 10))} @picker`;
      await field.fill(draft);
      await nextFrames(page);
      await expect(field).toHaveValue(draft);
      const grown = await mentionFieldGeometry(field);
      const after = await selectedPickerGeometry(list);
      const growth = await probe.read();
      await test.info().attach("inline-mention-layout.json", {
        body: JSON.stringify({ after, before, edge, grown, growth, minimum }),
        contentType: "application/json",
      });
      expect(grown.height).toBeGreaterThan(minimum.height);
      expect(
        grown.height - minimum.height,
        "field growth leaves the caret above the clipping edge"
      ).toBeLessThan(before.height);
      await expect.poll(() => pickerRows(list)).toEqual(rows);
      expect(await list.getByRole("option").allTextContents()).toEqual(content);
      expect(after.height).toBe(before.height);
      expect(after.prefixHeight).toBe(before.prefixHeight);
      await expectPickerSelection(field, list, id, 0);
      expect(growth.optionLayouts).toBeGreaterThan(0);

      // Closing and reopening mounts another list under the same controlled id. Its placement
      // must still reach the probe, rather than being lost with the original list element.
      await field.press("Escape");
      await expect(list).toHaveCount(0);
      await probe.reset();
      await field.fill("@picker");
      await expectPickerSelection(field, list, id, 0);
      expect((await probe.read()).optionLayouts).toBeGreaterThan(0);
    } finally {
      await probe.restore();
    }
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
  const { issueKey, tokens } = await seedCollaboratorsFixture();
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

// The sessions of the issue a name the daemon reserves holds a role of: a tester and a role the
// deployment defines, as the daemon publishes them, and a session stored under `sub-owner`.
const reservedTester = "e2e-reserved-tester";
const reservedChecker = "e2e-reserved-checker";
const reservedSubOwner = "e2e-reserved-sub-owner";

// The Legion daemon reserves the sub-owner's name, as it reserves the controller's and the names
// an issue pod uses for itself, so no claim of it exists and the daemon publishes no holder of it.
// A row of one, stored before today's route refused it, is held by no role of an issue
// (`isIssueRole`, the daemon's `claim.IsRole`): the tab lists its session among the other agents
// and gives it no Legion section, while a role the deployment defines keeps its own. The row is
// written past the route, as an earlier release could store it, and the read is held to carry it
// before the sections are read, so the seeding is seen to reach the page.
test("the Collaborators tab lists a session holding a name the daemon reserves among the other agents", async ({
  browser,
}) => {
  await createProject({ key: "E2E", name: "Collaborators" });
  const issue = await createIssue({
    project: "E2E",
    spec: "The quick brown fox jumps over the lazy dog.",
    title: "A name the daemon reserves holds a role",
  });
  const issueKey = issue.key;
  await putIssueRoleHolders(issueKey, [
    { role: "tester", session: reservedTester },
    { role: "checker", session: reservedChecker },
  ]);
  await sql(
    `INSERT INTO issue_role_session_holders (issue_key, role, session)
       VALUES (${sqlLiteral(issueKey)}, 'sub-owner', ${sqlLiteral(reservedSubOwner)})`
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    const collaborators = answerTo(page, "GET", `/api/v1/issues/${issueKey}/collaborators`);
    await page.goto(`/issues/${issueKey}/collaborators`);
    const answer = await collaborators;
    expect(answer.status()).toBe(200);
    const body = (await answer.json()) as IssueCollaborators;
    const roleOf = (session: string) =>
      body.agents?.find((agent) => agent.session_id === session)?.legion?.role;
    expect(roleOf(reservedSubOwner)).toBe("sub-owner");
    expect(roleOf(reservedChecker)).toBe("checker");

    const tab = page.getByRole("tabpanel", { name: "Collaborators" });
    const legion = tab.getByRole("region", { name: "Legion agents" });
    await expect(legion.getByRole("heading", { level: 3 })).toHaveText(["tester", "checker"]);
    await expect(legion.locator(collaboratorRowNameSelector(reservedChecker))).toHaveCount(1);
    await expect(legion.locator(collaboratorRowNameSelector(reservedSubOwner))).toHaveCount(0);
    const others = tab.getByRole("region", { name: "Other agents" });
    await expect(others.locator(collaboratorRowNameSelector(reservedSubOwner))).toHaveCount(1);
  } finally {
    await alice.close();
  }
});
