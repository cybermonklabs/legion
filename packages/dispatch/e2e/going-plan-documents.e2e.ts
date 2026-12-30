/** @stack real Undo of a command-bar run that changed an issue, suggested a change to its spec and
 *  messaged its architect, on the real server's planner with stand-ins for its two models: Undo
 *  keeps a later edit, rejects the open suggestion, and says the delivered message was sent, not
 *  undone; a new document's row says before approval whether Undo keeps it. */
import { type FakeSession, resetFakeEnvoy, setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createProject,
  getArtifactBlocks,
  getIssueArtifactText,
  listComments,
  mintAgentToken,
  patchIssue,
} from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import {
  bar,
  box,
  closeBar,
  needsStandIns,
  openBar,
  planRow,
  priorityOf,
  runStart,
} from "./going-plan-helpers";
import { expect, type Page, test } from "./test";

const SPEC_ASKED = "You suggest changes to a document in an issue tracker";
const WORDS_ASKED = "You write comments and messages in an issue tracker";
const NEW_DOCUMENT_ASKED = "You write a new document in an issue tracker";
const FIRST = "Exports keep 7 days.";
const SECOND = "A file holds at most 10,000 rows.";
const NOTE = "I suggested in the spec that exports keep 30 days.";

const architect: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/srv/architect",
  machine_id: "box-1",
  roles: ["architect"],
  session_id: "documents-architect",
  title: "Architect",
};

async function doRun(page: Page, words: string): Promise<void> {
  await openBar(page);
  await box(page).fill(words);
  const doRow = bar(page).locator("#search-option-do");
  await expect(doRow, `the Do row for “${words}”`).toBeVisible();
  const started = runStart(page);
  await doRow.click();
  expect(await started, `the run the bar started for “${words}”`).toEqual(expect.any(String));
}

test.beforeEach(async () => {
  needsStandIns();
  await resetFakeEnvoy();
  await createProject({ key: "CORE", name: "Core" });
});

test("Undo keeps a later edit, rejects the open suggestion, and says the delivered message was sent, not undone", async ({
  page,
}) => {
  const issue = await createIssue({
    project: "CORE",
    spec: `${FIRST}\n\n${SECOND}\n`,
    title: "CSV export",
  });
  const key = issue.key;
  const spec = issue.primary_artifact_id;
  await setLiveSessions([architect]);
  await claimIssue(key, {
    actor: {
      id: architect.session_id,
      kind: "session",
      origin: { session_title: architect.title },
    },
    as: "agent",
    token: await mintAgentToken("going-plan-documents", "alice"),
  });
  const [first] = (await getArtifactBlocks(spec)).map((block) => block.id);
  await setDecisions({
    picks: {
      "do:0": "change",
      document: spec,
      [`priority:${key}`]: "1",
      [`val:send:${architect.session_id}:delivery`]: "aside",
    },
    yes: [
      "op:priority",
      "only:priority",
      "op:document",
      "op:send",
      `pick:send:${architect.session_id}`,
      `tells:send:${architect.session_id}:0`,
      `tells:send:${architect.session_id}:1`,
    ],
  });
  await setModelRules([
    {
      contains: SPEC_ASKED,
      reply: {
        text: JSON.stringify({
          parts: [
            {
              blocks: [{ id: first, markdown: "Exports keep 30 days." }],
              id: "1",
              summary: "Exports keep 30 days instead of 7.",
            },
          ],
        }),
      },
    },
    {
      contains: WORDS_ASKED,
      reply: {
        text: JSON.stringify({ items: [{ body: NOTE, id: `send:${architect.session_id}` }] }),
      },
    },
  ]);

  await page.goto(`/issues/${key}`);
  await expect(page.getByRole("heading", { name: /CSV export/u }).first()).toBeVisible();
  await doRun(
    page,
    `set ${key} to P1, in the spec say exports keep 30 days, and tell the architect`
  );
  const card = bar(page).getByRole("region", { name: "Plan" });
  const rows = card.locator("[data-plan-row]");
  await expect(rows, "the priority, the suggestion and the message").toHaveCount(3);
  const message = rows.filter({ hasText: NOTE });
  await expect(message, "the message row before approval").toContainText("Cannot be undone");
  const suggestion = rows.filter({ hasText: "Suggest" });
  await expect(suggestion, "the suggestion row before approval").not.toContainText(
    "Cannot be undone"
  );

  const approve = card.getByRole("button", { name: "Approve 3 changes" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  const foot = bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]");
  await expect(foot, "the foot once the three rows landed").toContainText("Made 3 changes");
  expect(await priorityOf(key), "the priority after the approval").toBe(1);
  const open = (await listComments(key, spec)).filter(
    (comment) => comment.suggestion !== null && comment.suggestion !== undefined
  );
  expect(open.length, "the suggestion the approval posted").toBe(1);

  await patchIssue(key, { priority: 3 }, { login: "bob" });
  await bar(page).getByRole("button", { name: "Undo" }).click();
  await expect(foot, "the foot after Undo").toContainText(/^Undone/u);
  await expect(
    planRow(card, key).filter({ hasText: "priority" }).first(),
    "the row bob changed since"
  ).toContainText("it changed after this run");
  expect(await priorityOf(key), "the priority bob gave the issue, kept by Undo").toBe(3);
  await expect(suggestion, "the suggestion row after Undo").toContainText("Undone");
  await expect(message, "the message row after Undo").toContainText("Sent, not undone");
  const after = (await listComments(key, spec)).find((comment) => comment.id === open[0]?.id);
  expect(JSON.stringify(after?.suggestion), "the suggestion after Undo").toContain("rejected");
  expect((await getIssueArtifactText(key, "spec")).markdown.trim(), "the spec, never changed").toBe(
    `${FIRST}\n\n${SECOND}`
  );
});

test("the row of a new project document says before approval that it stays after Undo, and a new issue document's row says nothing of Undo", async ({
  page,
}) => {
  const issue = await createIssue({ project: "CORE", title: "CSV fix" });
  const written = JSON.stringify({
    body: "# CSV fix plan\n\nQuote every field.",
    name: "CSV fix plan",
    summary: "A one-page plan for the CSV fix.",
  });
  await setModelRules([{ contains: NEW_DOCUMENT_ASKED, reply: { text: written } }]);

  await setDecisions({ picks: { owner: "CORE" }, yes: ["op:new_document"] });
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /CSV fix/u })).toBeVisible();
  await doRun(page, "write a one-page plan for the CSV fix in the project");
  const projectRow = bar(page)
    .getByRole("region", { name: "Plan" })
    .last()
    .locator("[data-plan-row]");
  await expect(projectRow, "one row for the project document").toHaveCount(1);
  await expect(projectRow, "the project document's row").toContainText("Write CSV fix plan");
  await expect(projectRow, "the project the document goes in").toContainText("CORE");
  await expect(projectRow, "the row's note before approval").toContainText("Stays after Undo");

  await closeBar(page);
  await setDecisions({ picks: { owner: issue.key }, yes: ["op:new_document"] });
  await doRun(page, `write a one-page plan for ${issue.key}`);
  const issueRow = bar(page)
    .getByRole("region", { name: "Plan" })
    .last()
    .locator("[data-plan-row]");
  await expect(issueRow, "one row for the issue document").toHaveCount(1);
  await expect(issueRow, "the issue document's row").toContainText("Write CSV fix plan");
  await expect(issueRow, "no word of Undo on an issue document's row").not.toContainText(/Undo/u);
});
