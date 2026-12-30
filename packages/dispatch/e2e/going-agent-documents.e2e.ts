/** @stack real The command bar changes the spec of an issue whose claim a session of the fake Envoy
 *  holds, on the real server's planner with stand-ins for its two models: a change is a suggestion
 *  that changes the spec only on Accept, it can go with a message to the architect, and only words
 *  that ask for it edit the spec directly. */
import { type FakeSession, getSentMessages, resetFakeEnvoy, setLiveSessions } from "./agents";
import {
  acceptSuggestion,
  claimIssue,
  createIssue,
  createProject,
  getArtifactBlocks,
  getIssueArtifactText,
  listComments,
  listIssueMessages,
  mintAgentToken,
} from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import { bar, box, needsStandIns, openBar, runStart } from "./going-plan-helpers";
import { expect, type Page, test } from "./test";

const SPEC_ASKED = "You suggest changes to a document in an issue tracker";
const WORDS_ASKED = "You write comments and messages in an issue tracker";
const FIRST = "The list is numbered.";
const SECOND = "See CORE-1 for the parent issue.";
const REWRITTEN = "See CORE-1 for the parent issue first. The list is numbered.";
const SUMMARY =
  "The back-link to the parent comes first, so a reader sees the parent before the list.";
const REVIEW = "Please review my suggestion in the spec that puts the back-link first.";

const architect: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/srv/architect",
  machine_id: "box-1",
  roles: ["architect"],
  session_id: "documents-architect",
  title: "Architect",
};

interface Seeded {
  readonly key: string;
  readonly spec: string;
  readonly blocks: readonly string[];
}

async function seedClaimedSpec(): Promise<Seeded> {
  const issue = await createIssue({
    project: "CORE",
    spec: `${FIRST}\n\n${SECOND}\n`,
    title: "Number the list",
  });
  await setLiveSessions([architect]);
  const token = await mintAgentToken("going-agent-documents", "alice");
  await claimIssue(issue.key, {
    actor: {
      id: architect.session_id,
      kind: "session",
      origin: { session_title: architect.title },
    },
    as: "agent",
    token,
  });
  const blocks = (await getArtifactBlocks(issue.primary_artifact_id)).map((block) => block.id);
  return { blocks, key: issue.key, spec: issue.primary_artifact_id };
}

async function specText(key: string): Promise<string> {
  return (await getIssueArtifactText(key, "spec")).markdown.trim();
}

function rewriteReply(block: string, markdown: string): string {
  return JSON.stringify({
    parts: [{ blocks: [{ id: block, markdown }], id: "1", summary: SUMMARY }],
  });
}

async function plan(page: Page, key: string, words: string): Promise<void> {
  await page.goto(`/issues/${key}/spec`);
  await expect(page.getByText(FIRST).first(), "the spec on its page").toBeVisible();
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

test("a rewrite of the spec is one suggestion that changes the spec only on Accept", async ({
  page,
}) => {
  const seeded = await seedClaimedSpec();
  const [first] = seeded.blocks;
  await setDecisions({ picks: { "do:0": "change", document: seeded.spec }, yes: ["op:document"] });
  await setModelRules([
    { contains: SPEC_ASKED, reply: { text: rewriteReply(first ?? "", REWRITTEN) } },
  ]);

  await plan(page, seeded.key, "rewrite the spec so that the back-link comes first");
  const card = bar(page).getByRole("region", { name: "Plan" });
  await expect(card.locator("[data-plan-row]"), "one row for the rewrite").toHaveCount(1);
  const row = card.locator("[data-plan-row]").first();
  await expect(row, "the row's two or three sentences").toContainText(SUMMARY);
  await expect(row.getByText(REWRITTEN), "the diff, closed until the person opens it").toBeHidden();
  await expect(row, "the row says what it does").toContainText("Suggest an edit of spec");

  const approve = card.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]"),
    "the foot once the suggestion is posted"
  ).toContainText("Made 1 change");
  expect(await specText(seeded.key), "the spec's text after Approve, before any Accept").toBe(
    `${FIRST}\n\n${SECOND}`
  );
  const posted = (await listComments(seeded.key, seeded.spec)).filter(
    (comment) => comment.suggestion !== null && comment.suggestion !== undefined
  );
  expect(posted.length, "the suggestions on the spec").toBe(1);

  await page.goto(`/issues/${seeded.key}/spec`);
  await expect(
    page.getByRole("button", { exact: true, name: "Accept" }).first(),
    "the suggestion on the spec, with Accept"
  ).toBeVisible();
  await expect(
    page.getByRole("button", { exact: true, name: "Reject" }).first(),
    "the suggestion on the spec, with Reject"
  ).toBeVisible();
  await acceptSuggestion(posted[0]?.id ?? "");
  expect(await specText(seeded.key), "the spec's text after Accept").toBe(
    `${REWRITTEN}\n\n${SECOND}`
  );
});

test("suggest it and ask the architect to review it gives two rows, and the message names the suggestion", async ({
  page,
}) => {
  const seeded = await seedClaimedSpec();
  const [first] = seeded.blocks;
  await setDecisions({
    picks: {
      "do:0": "change",
      document: seeded.spec,
      [`val:send:${architect.session_id}:delivery`]: "aside",
    },
    yes: [
      "op:document",
      "op:send",
      `pick:send:${architect.session_id}`,
      `tells:send:${architect.session_id}:0`,
    ],
  });
  await setModelRules([
    { contains: SPEC_ASKED, reply: { text: rewriteReply(first ?? "", REWRITTEN) } },
    {
      contains: WORDS_ASKED,
      reply: {
        text: JSON.stringify({ items: [{ body: REVIEW, id: `send:${architect.session_id}` }] }),
      },
    },
  ]);

  await plan(
    page,
    seeded.key,
    "move the back-link first: suggest it and ask the architect to review it"
  );
  const card = bar(page).getByRole("region", { name: "Plan" });
  await expect(card.locator("[data-plan-row]"), "the suggestion and the message").toHaveCount(2);
  await expect(
    card.locator("[data-plan-row]").nth(1),
    "the message to the architect"
  ).toContainText(REVIEW);
  const approve = card.getByRole("button", { name: "Approve 2 changes" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]"),
    "the foot once both rows landed"
  ).toContainText("Made 2 changes");
  expect(await specText(seeded.key), "the spec's text before any Accept").toBe(
    `${FIRST}\n\n${SECOND}`
  );
  const messages = JSON.stringify(await listIssueMessages(seeded.key));
  expect(messages, "the issue's Conversation holds the message").toContain(REVIEW);
  expect(messages, "the message names the suggestion").toContain("suggestion");
  expect(
    JSON.stringify(await getSentMessages()),
    "the message delivered to the architect's session"
  ).toContain(architect.session_id);
});

test("edit the spec directly gives a row that edits the spec", async ({ page }) => {
  const seeded = await seedClaimedSpec();
  const [first] = seeded.blocks;
  await setDecisions({
    picks: { "do:0": "change", document: seeded.spec },
    yes: ["op:document", "direct"],
  });
  await setModelRules([
    { contains: SPEC_ASKED, reply: { text: rewriteReply(first ?? "", REWRITTEN) } },
  ]);

  await plan(page, seeded.key, "edit the spec directly so that the back-link comes first");
  const card = bar(page).getByRole("region", { name: "Plan" });
  await expect(card.locator("[data-plan-row]"), "one row for the edit").toHaveCount(1);
  await expect(card.locator("[data-plan-row]").first(), "the row edits the spec").not.toContainText(
    "Suggest"
  );
  const approve = card.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]"),
    "the foot once the edit landed"
  ).toContainText("Made 1 change");
  expect(await specText(seeded.key), "the spec's text after the approved edit").toBe(
    `${REWRITTEN}\n\n${SECOND}`
  );
  expect(
    (await listComments(seeded.key, seeded.spec)).filter(
      (comment) => comment.suggestion !== null && comment.suggestion !== undefined
    ).length,
    "no suggestion for a direct edit"
  ).toBe(0);
});

test("edit the spec directly in two places is one row under one approval, and both places change", async ({
  page,
}) => {
  const third = "Rows are sorted by date.";
  const issue = await createIssue({
    project: "CORE",
    spec: `${FIRST}\n\n${SECOND}\n\n${third}\n`,
    title: "Number and sort the list",
  });
  const spec = issue.primary_artifact_id;
  const [first, , last] = (await getArtifactBlocks(spec)).map((block) => block.id);
  await setDecisions({
    picks: { "do:0": "change", "do:2": "change", document: spec },
    yes: ["op:document", "direct"],
  });
  await setModelRules([
    {
      contains: SPEC_ASKED,
      reply: {
        text: JSON.stringify({
          parts: [
            {
              blocks: [{ id: first, markdown: "The list is numbered from 1." }],
              id: "1",
              summary: "The list says where its numbers start.",
            },
            {
              blocks: [{ id: last, markdown: "Rows are sorted by date, newest first." }],
              id: "2",
              summary: "The sort says its order.",
            },
          ],
        }),
      },
    },
  ]);

  await plan(
    page,
    issue.key,
    "edit the spec directly: number the list from 1 and sort it newest first"
  );
  const card = bar(page).getByRole("region", { name: "Plan" });
  await expect(card.locator("[data-plan-row]"), "one row for both places").toHaveCount(1);
  const approve = card.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "one approval for both places").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]"),
    "the foot once the edit landed"
  ).toContainText("Made 1 change");
  expect(await specText(issue.key), "the spec with both places edited").toBe(
    `The list is numbered from 1.\n\n${SECOND}\n\nRows are sorted by date, newest first.`
  );
  expect(
    (await listComments(issue.key, spec)).filter(
      (comment) => comment.suggestion !== null && comment.suggestion !== undefined
    ).length,
    "no suggestion for a direct edit"
  ).toBe(0);
});
