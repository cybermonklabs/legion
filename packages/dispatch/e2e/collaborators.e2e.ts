/** @stack real the issue's role holders and a role mention delivered */
import type { Page } from "@playwright/test";
import type { IssueCollaborators } from "../web/src/api/types";
import {
  agentIn,
  messageTurn,
  openMarginThread,
  runCurrent,
  runId,
  seed,
  stopId,
  writer,
} from "./agent-name";
import {
  a11OtherIssueAgent,
  a11UnrecordedAgent,
  agentRow,
  asLegionSession,
  collaboratorRowNameSelector,
  expectCollaboratorsWhileListenerDown,
  getSentMessages,
  issueRoleToken,
  listedSession,
  liveTester,
  newReviewer,
  oldImplementer,
  oldReviewer,
  pollAgentListEvery,
  seedA11ExcludedCollaborators,
  seedCollaboratorHolderSources,
  seedCollaboratorsFixture,
  setListsState,
  setLiveSessions,
} from "./agents";
import {
  createComment,
  createIssue,
  createMessage,
  listComments,
  listIssueMessages,
  patchIssue,
  resolveComment,
} from "./api";
import { submitPickedRoleMention } from "./closed-issue-answer";
import { nextFrames } from "./frames";
import { askCard } from "./inbox-pane";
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
import { highlightedRow, openRefPicker, pickerRows } from "./ref-picker";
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

const expectedCollaboratorIdentities = [
  "person:alice",
  "person:bob",
  "person:carol",
  "person:dave",
  `session:${oldImplementer}`,
  `session:${liveTester}`,
  `session:${newReviewer}`,
  `session:${oldReviewer}`,
].sort();

async function collaboratorIdentities(tab: Locator): Promise<string[]> {
  await expect(tab.getByRole("region", { name: "People" })).toBeVisible();
  return tab.locator("[data-collaborator]").evaluateAll((names) =>
    names
      .map((name) => {
        const session = name.querySelector("[data-agent-name]");
        return session
          ? `session:${session.getAttribute("data-agent-name")}`
          : `person:${name.textContent?.trim()}`;
      })
      .sort()
  );
}

function expectCompleteCollaboratorIdentities(actual: string[]): void {
  expect(actual, "complete collaborator identities").toEqual(expectedCollaboratorIdentities);
}

const omittedCollaborators = [
  ["assignee", "person:alice"],
  ["claimant", "person:carol"],
  ["poster", "person:bob"],
  ["ask answerer", "person:dave"],
  ["recorded stopped implementer", `session:${oldImplementer}`],
  ["recorded live tester", `session:${liveTester}`],
  ["recorded old reviewer", `session:${oldReviewer}`],
  ["recorded replacement reviewer", `session:${newReviewer}`],
] as const;

for (const [witness, identity] of omittedCollaborators) {
  test(`the complete collaborator comparison rejects a fixture missing only the ${witness}`, async ({
    browser,
  }) => {
    const { issueKey } = await seedCollaboratorsFixture({ omit: identity });
    const alice = await asUser(browser, "alice");

    try {
      const page = await alice.newPage();
      await page.goto(`/issues/${issueKey}/collaborators`);
      const tab = page.getByRole("tabpanel", { name: "Collaborators" });
      const actual = await collaboratorIdentities(tab);
      expect(actual).toEqual(expectedCollaboratorIdentities.filter((id) => id !== identity));
      expect(() => expectCompleteCollaboratorIdentities(actual)).toThrow(
        /complete collaborator identities/
      );
    } finally {
      await alice.close();
    }
  });
}

for (const control of ["other issue", "unrecorded session"] as const) {
  test(`A11 exact membership rejects admitting an agent from ${control}`, async ({ browser }) => {
    const { issueKey, otherIssueKey } = await seedA11ExcludedCollaborators();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const path = `/issues/${issueKey}/collaborators`;
      const tab = page.getByRole("tabpanel", { name: "Collaborators" });
      await page.goto(path);
      expectCompleteCollaboratorIdentities(await collaboratorIdentities(tab));

      const otherResponse = await page.request.get(`/api/v1/issues/${otherIssueKey}/collaborators`);
      expect(otherResponse.ok()).toBe(true);
      const other = ((await otherResponse.json()) as IssueCollaborators).agents?.find(
        (agent) => agent.session_id === a11OtherIssueAgent
      );
      if (!other) throw new Error("the other issue did not return its recorded tester");

      const extraID = control === "other issue" ? a11OtherIssueAgent : a11UnrecordedAgent;
      // Widen only the membership read. A session in the listener registry is not, on its own,
      // an issue collaborator, and a holder recorded on another issue is not one either.
      await page.route(`**/api/v1/issues/${issueKey}/collaborators`, async (route) => {
        const response = await route.fetch();
        const body = (await response.json()) as IssueCollaborators;
        const targetTester = body.agents?.find((agent) => agent.session_id === liveTester);
        if (!targetTester) throw new Error("the target issue did not return its recorded tester");
        const extra =
          control === "other issue" ? other : { ...targetTester, session_id: a11UnrecordedAgent };
        await route.fulfill({
          json: { ...body, agents: [...(body.agents ?? []), extra] },
          response,
        });
      });
      await page.reload();
      const actual = await collaboratorIdentities(tab);
      expect(actual).toEqual([...expectedCollaboratorIdentities, `session:${extraID}`].sort());
      expect(() => expectCompleteCollaboratorIdentities(actual)).toThrow(
        /complete collaborator identities/
      );
    } finally {
      await alice.close();
    }
  });
}

function expectA11LiveSession(actual: string, expected: string): void {
  expect(actual, "live conversation session").toBe(`/agents/${expected}/live`);
}

async function a11OpenAgentLink(page: Page, link: Locator, landed: string): Promise<string> {
  await link.click();
  await expect(
    page.getByRole("heading", { level: 1 }).locator(`[data-agent-name="${landed}"]`)
  ).toBeVisible();
  return new URL(page.url()).pathname;
}

test("A11 collaborator and replacement links reject a valid wrong live conversation", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture("complete");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const path = `/issues/${issueKey}/collaborators`;
    const legion = page.getByRole("region", { name: "Legion agents" });
    const links = [
      ...[oldImplementer, liveTester, newReviewer, oldReviewer].map(
        (session) => [agentRowName(legion, session).getByRole("link"), session] as const
      ),
      [legion.locator(`[data-replaced-by="${newReviewer}"]`).getByRole("link"), newReviewer],
    ] as const;
    for (const [link, session] of links) {
      await page.goto(path);
      expectA11LiveSession(await a11OpenAgentLink(page, link, session), session);

      await page.goto(path);
      const wrong = session === oldImplementer ? newReviewer : oldImplementer;
      await link.evaluate((node, href) => {
        node.setAttribute("href", href);
        // Let the browser follow the changed href rather than React's captured route.
        node.addEventListener("click", (event) => event.stopPropagation(), { once: true });
      }, `/agents/${wrong}/live`);
      const actual = await a11OpenAgentLink(page, link, wrong);
      expect(() => expectA11LiveSession(actual, session)).toThrow(/live conversation session/);
    }
  } finally {
    await alice.close();
  }
});

test("A11 named issue surfaces open the exact live conversation", async ({ browser }) => {
  const seeded = await seed();
  const post = await createComment(
    seeded.runIssue,
    { body: "A11 named post." },
    writer(runId, runCurrent)
  );
  const mention = await createComment(seeded.runIssue, {
    body: `A11 named mention: [@Running agent](dispatch://agent/${runId}).`,
  });
  const resolved = await createComment(
    seeded.runIssue,
    { body: "A11 resolved thread." },
    writer(runId, runCurrent)
  );
  await resolveComment(resolved.id, writer(runId, runCurrent));
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1920 });
    const named = (scope: Locator) => agentIn(scope, runId).getByRole("link");
    const conversation = `/issues/${seeded.runIssue}/conversation`;
    const turn = (id: string) => page.locator(`[data-turn="comment:${id}"]`);
    const surfaces = [
      {
        name: "Claimed by",
        path: `/issues/${seeded.runIssue}`,
        link: () => named(page.getByTestId("issue-claim")),
      },
      {
        name: "Conversation turn",
        path: conversation,
        link: () => named(messageTurn(page, seeded.runMessage)),
      },
      {
        name: "post author",
        path: conversation,
        link: () => named(turn(post.id)),
      },
      {
        name: "mention",
        path: conversation,
        link: async () => {
          const mentioned = turn(mention.id);
          await mentioned.getByRole("button", { name: "Expand thread" }).click();
          return mentioned.locator(
            `.dispatch-markdown a[data-dispatch-ref="dispatch://agent/${runId}"]`
          );
        },
      },
      {
        name: "activity event",
        path: `/issues/${seeded.runIssue}/activity`,
        link: () =>
          named(
            page
              .getByRole("list", { name: "Issue activity" })
              .getByRole("listitem")
              .filter({ hasText: "claimed the issue" })
          ),
      },
      {
        name: "resolution line",
        path: conversation,
        link: async () => {
          const resolvedTurn = turn(resolved.id);
          await resolvedTurn.getByRole("button", { name: "Expand thread" }).click();
          return named(resolvedTurn.locator("p").filter({ hasText: /^Resolved by / }));
        },
      },
      {
        name: "Agents page",
        path: "/agents",
        link: () => named(agentRow(page, runId)),
      },
      {
        name: "Inbox ask",
        path: "/",
        link: async () =>
          (await askCard(page, seeded.runAsk)).getByRole("link", {
            name: `Open live conversation with ${runCurrent}`,
          }),
      },
      {
        name: "margin comment",
        path: `/issues/${seeded.runIssue}/spec`,
        link: async () => named(await openMarginThread(page, seeded.runComment)),
      },
      ...[
        { view: "List", selector: `[data-issue-row="${seeded.runIssue}"]` },
        { view: "Board", selector: `[data-board-card="${seeded.runIssue}"]` },
      ].map(({ view, selector }) => ({
        name: view,
        path: "/projects/AGT",
        link: async () => {
          await page.getByRole("button", { name: view }).click();
          return named(page.locator(selector));
        },
      })),
    ];
    for (const { name, path, link } of surfaces) {
      await test.step(name, async () => {
        await page.goto(path);
        expectA11LiveSession(await a11OpenAgentLink(page, await link(), runId), runId);
        await page.goto(path);
        const wrongLink = await link();
        await wrongLink.evaluate((node, href) => {
          node.setAttribute("href", href);
          node.addEventListener("click", (event) => event.stopPropagation(), { once: true });
        }, `/agents/${stopId}/live`);
        const actual = await a11OpenAgentLink(page, wrongLink, stopId);
        expect(() => expectA11LiveSession(actual, runId)).toThrow(/live conversation session/);
      });
    }
  } finally {
    await alice.close();
  }
});

for (const kind of ["comments", "messages"] as const) {
  test(`A11 closing an issue does not refuse only the person's ${kind}`, async ({ browser }) => {
    const { issueKey } = await seedCollaboratorsFixture();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const target = `session:${liveTester}`;
      const address = kind === "comments" ? { mentions: [{ target }] } : { target };
      const path = `/api/v1/issues/${issueKey}/${kind}`;
      const accepted = "A person's write on the closed issue.";
      const rejected = "The person-only refusal control on the closed issue.";
      const agent = "The agent's corresponding write on the closed issue.";
      await page.goto(`/issues/${issueKey}/conversation`);
      await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
      const postAsPerson = (body: string) =>
        page.evaluate(
          async ({ path, input }) => {
            const response = await fetch(path, {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify(input),
            });
            return response.status;
          },
          { path, input: { ...address, body, delivery: "btw" } }
        );
      const check = (actual: unknown, author: { kind: string; id: string }) =>
        expect(actual, `A11 ${kind} stored authorship and delivery`).toEqual([
          [{ id: author.id, kind: author.kind }],
          [liveTester],
        ]);
      const read = async (body: string) => {
        const records =
          kind === "comments"
            ? await listComments(issueKey)
            : (await listIssueMessages(issueKey)).map(({ message }) => message);
        const deliveries = (await getSentMessages()).filter((sent) => {
          const wire = JSON.parse(String(sent.payload ?? "{}")) as {
            event?: { payload?: { body?: string } };
          };
          return wire.event?.payload?.body === body;
        });
        return [
          records
            .filter((record) => record.body === body)
            .map(({ author }) => ({
              id: author.id,
              kind: author.kind,
            })),
          deliveries.map((sent) => sent.target_session),
        ];
      };
      expect(await postAsPerson(accepted)).toBe(201);
      const person = { kind: "user", id: "alice" };
      await expect.poll(() => read(accepted)).toEqual([[person], [liveTester]]);
      check(await read(accepted), person);

      await page.route(`**${path}`, async (route) => {
        if (route.request().method() === "POST") {
          await route.fulfill({ status: 409, json: { code: "ISSUE_CLOSED" } });
        } else {
          await route.continue();
        }
      });
      expect(await postAsPerson(rejected)).toBe(409);
      const agentWriter = asLegionSession(oldImplementer, "implementer", issueKey);
      if (kind === "comments") {
        await createComment(
          issueKey,
          { body: agent, mentions: [{ target }], delivery: "btw" },
          agentWriter
        );
      } else {
        await createMessage(issueKey, { body: agent, target, delivery: "btw" }, agentWriter);
      }
      const authoredByAgent = { kind: "session", id: oldImplementer };
      await expect.poll(() => read(agent)).toEqual([[authoredByAgent], [liveTester]]);
      check(await read(agent), authoredByAgent);
      const refused = await read(rejected);
      expect(refused).toEqual([[], []]);
      expect(() => check(refused, person)).toThrow(/stored authorship and delivery/);
    } finally {
      await alice.close();
    }
  });
}

const holderSourceControls = [
  ["current", "current holders", "session:e2e-current-holder-only"],
  ["holders", "event Holders", "session:e2e-event-holder-only"],
  ["previous_holders", "event PreviousHolders", "session:e2e-previous-holder-only"],
] as const;
const expectedHolderSourceIdentities = [
  "person:alice",
  "session:e2e-current-holder-only",
  "session:e2e-event-holder-only",
  "session:e2e-previous-holder-only",
  "session:e2e-holder-in-all-sources",
].sort();

function expectCompleteHolderSources(actual: string[]): void {
  expect(actual, "complete holder-source identities").toEqual(expectedHolderSourceIdentities);
}

for (const [source, label, uniqueIdentity] of holderSourceControls) {
  test(`the Collaborators tab detects omission of ${label}`, async ({ browser }) => {
    const issueKey = await seedCollaboratorHolderSources(source);
    const alice = await asUser(browser, "alice");

    try {
      const page = await alice.newPage();
      await page.goto(`/issues/${issueKey}/collaborators`);
      const tab = page.getByRole("tabpanel", { name: "Collaborators" });
      await expect(tab.getByRole("listitem")).toHaveCount(4);
      const actual = await collaboratorIdentities(tab);
      expect(actual).toEqual(
        expectedHolderSourceIdentities.filter((identity) => identity !== uniqueIdentity)
      );
      expect(() => expectCompleteHolderSources(actual)).toThrow(
        /complete holder-source identities/
      );
    } finally {
      await alice.close();
    }
  });
}

test("the Collaborators tab merges all three holder sources without duplicate rows", async ({
  browser,
}) => {
  const issueKey = await seedCollaboratorHolderSources();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/collaborators`);
    const tab = page.getByRole("tabpanel", { name: "Collaborators" });
    await expect(tab.getByRole("listitem")).toHaveCount(5);
    expectCompleteHolderSources(await collaboratorIdentities(tab));
  } finally {
    await alice.close();
  }
});

// No `@phone` tag: this row starts at the project's own desktop width and narrows the window
// itself, so under `iphone` it would start from the wrong layout.
test("the Collaborators tab lists an issue's people and its Legion agents, running or not", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture("complete");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/collaborators`);
    await expect(page.getByRole("tab", { name: "Collaborators" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    const tab = page.getByRole("tabpanel", { name: "Collaborators" });
    expectCompleteCollaboratorIdentities(await collaboratorIdentities(tab));

    const people = tab.getByRole("region", { name: "People" });
    for (const [login, reason] of [
      ["alice", "assignee"],
      ["bob", "posted"],
      ["carol", "claimed"],
      ["dave", "answered"],
    ] as const) {
      const row = people.getByRole("listitem").filter({
        has: page.getByText(login, { exact: true }),
      });
      await expect(row.getByText(reason, { exact: true })).toBeVisible();
    }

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

    for (const sessionId of [oldImplementer, liveTester, newReviewer, oldReviewer]) {
      await expect(agentRowName(legion, sessionId).getByRole("link")).toHaveAttribute(
        "href",
        `/agents/${sessionId}/live`
      );
    }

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
    await submitPickedRoleMention(
      page,
      issueKey,
      tokens.reviewer,
      "please review the fix",
      form,
      reviewer
    );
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

test("A21 an omitted role blocks picker selection while a direct role mention still reaches Dispatch", async ({
  browser,
}) => {
  const { issueKey, tokens } = await seedCollaboratorsFixture();
  await patchIssue(issueKey, { status: "in_progress" }, { login: "bob" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
    const list = await openRefPicker(field, "@");
    const implementer = list.getByRole("option", { name: tokens.implementer });
    await expect(implementer).toBeVisible();
    await page.addStyleTag({
      content: `#ref-picker-role-${tokens.implementer} { display: none !important; }`,
    });
    await expect(implementer).toHaveCount(0);
    await expect(field).toHaveValue("@");

    const body = "A21 direct role control after the picker row was omitted.";
    const target = `role:${tokens.implementer}`;
    const direct = await createComment(issueKey, { body, delivery: "btw", mentions: [{ target }] });
    await expect
      .poll(async () => (await listComments(issueKey)).find(({ id }) => id === direct.id))
      .toMatchObject({ body, mentions: [{ target }], deliveries: [{ target, state: "queued" }] });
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

// What a stopped role's mention does once it is sent. The reader links the role, because the
// issue's collaborators record it (`role-holders.ts`). A stopped session holds no role, so the
// listener has no holder for it; but the role is one of the comment's own issue, so Dispatch
// publishes the mention for the role's first holder (`keptForIssueRole` in the Go API), the
// listener keeps it for an hour, and the comment's card says so and offers no Retry. The picker's
// row says the same before the send. A role of another issue keeps the no-holder failure (below).
// The words are spelt out here rather than imported from the SPA, so a change to the SPA's wording
// fails this row rather than passing with it.
test("a stopped role's mention is stored as a link to the role and kept for its next session", async ({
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
    // The row says what a send to it does: the mention waits for the role's next session.
    const implementer = list.getByRole("option", { name: tokens.implementer });
    await expect(implementer).toContainText(
      "implementer · not running: a mention waits an hour for it"
    );
    await expect(implementer).not.toContainText("not told");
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

    // The mention reached no session yet: the role has no holder, so the listener keeps it for the
    // role's next session, and the card says so with no Retry, since a second copy is what the kept
    // one makes unnecessary.
    const deliveries = card.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(
      `role:${tokens.implementer} · Kept for role:${tokens.implementer}: the role's next session gets it if one takes the role within one hour`
    );
    await expect(deliveries).not.toContainText("no holder");
    await expect(deliveries.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
    const stored = (await listComments(issueKey)).find((comment) =>
      comment.body.endsWith("please take the fix")
    );
    expect(stored?.deliveries).toMatchObject([
      { state: "queued", target: `role:${tokens.implementer}` },
    ]);
  } finally {
    await alice.close();
  }
});

// The other half of the rule: a role that is not one of the comment's own issue, here the
// implementer of another issue of the same project, is not kept for anyone, so its mention keeps
// the listener's no-holder failure at once, and the card offers Retry.
test("a mention of another issue's stopped role fails at once, with Retry", async ({ browser }) => {
  const { issueKey } = await seedCollaboratorsFixture();
  const other = (await createIssue({ project: "E2E", title: "Another issue's roles" })).key;
  const token = issueRoleToken(other, "implementer");
  const body = "Can the other issue's implementer take this?";
  await createComment(issueKey, { body, delivery: "btw", mentions: [{ target: `role:${token}` }] });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const card = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li")
      .filter({ hasText: body });
    const deliveries = card.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText(`role:${token} · failed`);
    await expect(deliveries).toContainText(`no holder for role ${token}`);
    await expect(deliveries).not.toContainText("Kept for");
    await expect(deliveries.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
    const stored = (await listComments(issueKey)).find((comment) => comment.body === body);
    expect(stored?.deliveries).toMatchObject([
      { error: `no holder for role ${token}`, state: "failed" },
    ]);
  } finally {
    await alice.close();
  }
});
