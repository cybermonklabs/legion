/** @stack real A change of a spec that the real server's planner makes from typed judgments, with
 *  stand-ins for its two models, on an issue whose claim a session of the stand-in Envoy holds: a
 *  suggestion that waits for Accept, a direct edit of two places on one approval, and a suggestion
 *  with a message to the architect, revised in the panel and approved one row at a time. */
import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createIssue,
  createProject,
  getArtifactBlocks,
  getArtifactText,
  latestVersion,
  listComments,
  listIssueMessages,
} from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import { panel } from "./going-agent-helpers";
import { ask, bar, closeBar, needsStandIns, openBar, runStart, untick } from "./going-plan-helpers";
import { expect, type Locator, type Page, test } from "./test";

const ARCHITECT = "e2e-tide-architect";
const DOCUMENT_TEXT = "text of a document";
const ISSUE_MESSAGE = "POST /api/v2/issues/{key}/messages";
const WRITES_DOCUMENT = "You write the new words of a change that a person asked for in a document";
const WRITES_MEMBERS = "You write the words of one write";
const CORRECTED = "The person then corrected this";

const HIGH = "The tables list high water for each day.";
const COPIES = "Ask the harbour office for paper copies.";
const SPEC = `# Tide tables\n\n${HIGH}\n\n${COPIES}\n`;
const BOTH = "The tables list high and low water for each day.";
const LOW_FIRST = "The tables list low and high water for each day.";
const COPIES_NOW = "Paper copies are at the harbour office.";
const LOW_SAID = "Adds low water to what the tables list. High water stays as it was.";
const REVIEW = "Please review my suggestion in spec.md that puts low water first in the tables.";

interface Claimed {
  readonly artifact: string;
  readonly key: string;
}

async function seedClaimedSpec(page: Page): Promise<Claimed> {
  await page.setViewportSize({ height: 900, width: 1770 });
  await createProject({ key: "TIDE", name: "Harbour" });
  const issue = await createIssue({ project: "TIDE", spec: SPEC, title: "Tide tables" });
  await setLiveSessions([
    { roles: ["architect"], session_id: ARCHITECT, title: `Architect of ${issue.key}` },
  ]);
  await claimIssue(issue.key, { actor: { id: ARCHITECT, kind: "session" }, as: "agent" });
  expect(
    (await getArtifactText(issue.primary_artifact_id)).markdown,
    "the spec as it was seeded"
  ).toBe(SPEC);
  return { artifact: issue.primary_artifact_id, key: issue.key };
}

function written(blocks: Readonly<Record<number, string>>, summary: string): string {
  return JSON.stringify({ blocks, summary });
}

function planIn(scope: Locator): Locator {
  return scope.getByRole("region", { name: "Plan" }).last();
}

function rowsOf(plan: Locator): Locator {
  return plan.locator("[data-plan-row]");
}

function footOf(scope: Locator): Locator {
  return scope.getByTestId("plan-run").last().locator("[data-plan-foot]");
}

async function suggestionsOf(key: string) {
  return (await listComments(key)).filter((comment) => comment.suggestion != null);
}

async function blockIds(artifact: string): Promise<string[]> {
  return (await getArtifactBlocks(artifact)).map((block) => block.id);
}

async function follow(page: Page, words: string): Promise<void> {
  const started = runStart(page);
  const box = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await box.fill(words);
  await box.press("Enter");
  expect(await started, `the run the panel started for “${words}”`).toBeTruthy();
}

test("a suggestion planned in the bar leaves the spec as it was until Accept makes its new version", async ({
  page,
}) => {
  needsStandIns();
  const { artifact, key } = await seedClaimedSpec(page);
  await setDecisions({
    picks: { "edit:block": "block:1", "edit:how": "change", route: DOCUMENT_TEXT, wants: "do" },
    yes: [],
  });
  await setModelRules([
    { contains: WRITES_DOCUMENT, reply: { text: written({ 2: BOTH }, LOW_SAID) } },
  ]);
  await page.goto(`/issues/${key}`);
  await openBar(page);
  await ask(page, "suggest in the spec that the tables list low water too");

  const plan = planIn(bar(page));
  await expect(rowsOf(plan), "the one row of the suggestion").toHaveCount(1);
  const row = rowsOf(plan).first();
  await expect(row, "the row's head").toContainText(
    `Suggest a change in a document of “Tide tables” ${key}`
  );
  await expect(row, "the row's sentences").toContainText(LOW_SAID);
  await expect(row.locator("details"), "the change, closed").not.toHaveAttribute("open", "");
  await expect(row.locator("details summary"), "what the closed change holds").toHaveText(
    "Show the change: 1 line out, 1 line in"
  );
  await plan.getByRole("button", { name: "Approve 1 change" }).click();
  await expect(footOf(bar(page)), "the foot once the suggestion was posted").toContainText(
    "Made 1 change"
  );

  expect((await getArtifactText(artifact)).markdown, "the spec before Accept").toBe(SPEC);
  expect(await latestVersion(artifact), "the spec's version before Accept").toBe(1);
  const posted = await suggestionsOf(key);
  expect(posted, "the suggestions on the spec").toHaveLength(1);
  expect(posted[0], "the suggestion the bar posted").toMatchObject({
    anchor: { quote: HIGH },
    author: { id: "alice" },
    body: LOW_SAID,
    resolved: false,
    suggestion: { replace_with: BOTH },
  });

  await closeBar(page);
  await page.goto(`/issues/${key}/spec`);
  const card = page.getByTestId(`margin-comment-${posted[0]?.id}`);
  await expect(card.getByRole("button", { name: "Reject suggestion" }), "Reject").toBeVisible();
  const accept = card.getByRole("button", { name: "Accept suggestion" });
  await expect(accept, "Accept").toBeVisible();
  expect((await getArtifactText(artifact)).markdown, "the spec the page shows").toBe(SPEC);
  await accept.click();
  await expect
    .poll(async () => (await getArtifactText(artifact)).markdown, {
      message: "the spec after Accept",
    })
    .toBe(SPEC.replace(HIGH, BOTH));
  expect(await latestVersion(artifact), "the spec's version after Accept").toBe(2);
});

test("a direct edit of two places of the spec is one row, and one approval makes both edits with every block kept", async ({
  page,
}) => {
  needsStandIns();
  const { artifact, key } = await seedClaimedSpec(page);
  const before = await blockIds(artifact);
  await setDecisions({
    picks: {
      "edit:direct": "direct",
      "edit:do:1": "change",
      "edit:do:2": "change",
      route: DOCUMENT_TEXT,
      wants: "do",
    },
    yes: ["edit:several"],
  });
  await setModelRules([
    {
      contains: WRITES_DOCUMENT,
      reply: {
        text: written({ 2: BOTH, 3: COPIES_NOW }, "Adds low water. Says where copies are."),
      },
    },
  ]);
  await page.goto(`/issues/${key}`);
  await openBar(page);
  await ask(
    page,
    "edit the spec directly: the tables list high and low water, and paper copies are at the harbour office"
  );

  const plan = planIn(bar(page));
  await expect(rowsOf(plan), "one row for both places").toHaveCount(1);
  await expect(rowsOf(plan).first(), "the row edits the spec").toContainText(
    `Edit the spec of ${key}`
  );
  await expect(
    rowsOf(plan).first().locator("details summary"),
    "both places in the one closed change"
  ).toHaveText("Show the change: 2 lines out, 2 lines in");
  expect((await getArtifactText(artifact)).markdown, "the spec before Approve").toBe(SPEC);
  expect(await blockIds(artifact), "the blocks once the plan was drawn").toEqual(before);
  await plan.getByRole("button", { name: "Approve 1 change" }).click();
  await expect(footOf(bar(page)), "the foot once the edit was made").toContainText("Made 1 change");

  expect((await getArtifactText(artifact)).markdown, "the spec after one approval").toBe(
    SPEC.replace(HIGH, BOTH).replace(COPIES, COPIES_NOW)
  );
  expect(await latestVersion(artifact), "one new version for both edits").toBe(2);
  expect(await blockIds(artifact), "the blocks, each kept with its id").toEqual(before);
  expect(await suggestionsOf(key), "no suggestion for a direct edit").toHaveLength(0);
});

test("a suggestion and a message to the architect, revised in the panel, are approved one at a time and only the revised changes are made", async ({
  page,
}) => {
  needsStandIns();
  const { artifact, key } = await seedClaimedSpec(page);
  await setDecisions({
    picks: {
      "change:2": ISSUE_MESSAGE,
      "edit:block": "block:1",
      "edit:how": "change",
      "path:key": key,
      route: DOCUMENT_TEXT,
      "value:target": ARCHITECT,
      wants: "do",
    },
    yes: ["several"],
  });
  await setModelRules([
    { contains: WRITES_MEMBERS, reply: { text: JSON.stringify({ body: REVIEW }) } },
    {
      contains: CORRECTED,
      reply: { text: written({ 2: LOW_FIRST }, "Puts low water first in what the tables list.") },
    },
    { contains: WRITES_DOCUMENT, reply: { text: written({ 2: BOTH }, LOW_SAID) } },
  ]);
  await page.goto(`/issues/${key}`);
  await openBar(page);
  await ask(
    page,
    "suggest in the spec that the tables list low water too, and ask the architect to review it"
  );

  const first = planIn(bar(page));
  await expect(rowsOf(first), "the suggestion and the message").toHaveCount(2);
  await expect(rowsOf(first).first(), "the suggestion first").toContainText(
    `Suggest a change in a document of “Tide tables” ${key}`
  );
  await bar(page).getByRole("button", { name: "Keep at the side" }).click();
  await expect(planIn(panel(page)), "the plan at the side").toBeVisible();

  await follow(page, "make the suggestion put low water first");
  const revised = planIn(panel(page));
  await expect(rowsOf(revised), "the revised plan's two rows").toHaveCount(2);
  await expect(rowsOf(revised).first(), "the revised suggestion").toContainText(
    "Puts low water first"
  );
  const message = rowsOf(revised).nth(1);
  await untick(revised, message.getByRole("checkbox"));
  await revised.getByRole("button", { name: "Approve 1 change" }).click();
  await expect(footOf(panel(page)), "the foot once the suggestion alone was posted").toContainText(
    "Made 1 change"
  );
  const posted = await suggestionsOf(key);
  expect(
    posted.map((comment) => comment.suggestion?.replace_with),
    "the suggestions on the spec: the revised one alone"
  ).toEqual([LOW_FIRST]);
  expect(await listIssueMessages(key), "the messages before the message was approved").toEqual([]);

  await setDecisions({
    picks: { "path:key": key, route: ISSUE_MESSAGE, "value:target": ARCHITECT, wants: "do" },
    yes: [],
  });
  await follow(page, "now ask the architect to review the suggestion");
  const asked = planIn(panel(page));
  await expect(rowsOf(asked), "the message alone").toHaveCount(1);
  await asked.getByRole("button", { name: "Approve 1 change" }).click();
  await expect(footOf(panel(page)), "the foot once the message was sent").toContainText(
    "Made 1 change"
  );

  const sent = await listIssueMessages(key);
  expect(sent, "the one message, to the architect, naming the suggestion").toEqual([
    expect.objectContaining({
      message: expect.objectContaining({ body: REVIEW, target: `session:${ARCHITECT}` }),
    }),
  ]);
  expect(
    (await suggestionsOf(key)).map((comment) => comment.suggestion?.replace_with),
    "the suggestions once the message was sent"
  ).toEqual([LOW_FIRST]);
  expect((await getArtifactText(artifact)).markdown, "the spec, still waiting for Accept").toBe(
    SPEC
  );
  await page.goto(`/issues/${key}/conversation`);
  await expect(page.getByRole("main"), "the message in the issue's Conversation").toContainText(
    REVIEW
  );
});
