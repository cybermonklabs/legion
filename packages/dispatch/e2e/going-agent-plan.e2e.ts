/** @stack real One command-bar plan that splits an issue, moves a child under a new issue and
 *  suggests a change to the spec, on the real server's planner with stand-ins for its two models:
 *  nothing is written before approval, only the ticked rows land in their order, and Undo puts
 *  back each parent, closes the new issue and rejects the suggestion. */
import {
  createIssue,
  createProject,
  getArtifactBlocks,
  getIssue,
  getIssueArtifactText,
  listComments,
  listIssues,
} from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import {
  bar,
  box,
  needsStandIns,
  openBar,
  runStart,
  TITLES_ASKED,
  titlesReply,
  untick,
} from "./going-plan-helpers";
import { expect, test } from "./test";

const SPEC_ASKED = "You suggest changes to a document in an issue tracker";
const FIRST = "The list is numbered.";
const SECOND = "Each row holds one record.";

interface Stored {
  readonly issues: readonly string[];
  readonly spec: string;
  readonly suggestions: number;
}

test("a split, a move and a spec suggestion land as approved and Undo takes them back", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const epic = await createIssue({
    project: "CORE",
    spec: `${FIRST}\n\n${SECOND}\n`,
    title: "CSV export",
  });
  const child = (
    await createIssue({ parent: epic.key, project: "CORE", title: "Quote the fields" })
  ).key;
  const spec = epic.primary_artifact_id;
  const [first] = (await getArtifactBlocks(spec)).map((block) => block.id);
  const stored = async (): Promise<Stored> => ({
    issues: (await listIssues("CORE")).map(
      (issue) => `${issue.key} ${issue.title} under ${issue.parent ?? "none"} ${issue.status}`
    ),
    spec: (await getIssueArtifactText(epic.key, "spec")).markdown.trim(),
    suggestions: (await listComments(epic.key, spec)).filter(
      (comment) => comment.suggestion !== null && comment.suggestion !== undefined
    ).length,
  });
  const before = await stored();

  await setDecisions({
    picks: {
      "do:0": "change",
      document: spec,
      "parent:$0": epic.key,
      "parent:$1": epic.key,
      [`parent:${child}`]: "$0",
      "project:*": "CORE",
    },
    yes: ["op:create", "op:parent", "only:parent", "op:document", "given:0", "given:1"],
  });
  await setModelRules([
    { contains: TITLES_ASKED, reply: { text: titlesReply("Parser", "Writer") } },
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
          ],
        }),
      },
    },
  ]);

  await page.goto(`/issues/${epic.key}`);
  await expect(page.getByRole("heading", { name: /CSV export/u }).first()).toBeVisible();
  await openBar(page);
  const words = `split ${epic.key} into "Parser" and "Writer", put ${child} under the parser, and in the spec say the list is numbered from 1`;
  await box(page).fill(words);
  const doRow = bar(page).locator("#search-option-do");
  await expect(doRow, "the Do row for the compound request").toBeVisible();
  const started = runStart(page);
  await doRow.click();
  expect(await started, "the run the bar started").toEqual(expect.any(String));

  const card = bar(page).getByRole("region", { name: "Plan" });
  const rows = card.locator("[data-plan-row]");
  await expect(rows, "two new issues, the move and the suggestion").toHaveCount(4);
  await expect(rows.nth(2), "the move names the new parent by its title").toContainText("Parser");
  await expect(rows.nth(3), "the suggestion on the spec").toContainText("Suggest");
  expect(await stored(), "the store while the plan waits").toEqual(before);

  await untick(card, rows.nth(1).getByRole("checkbox"));
  const approve = card.getByRole("button", { name: "Approve 3 changes" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  const foot = bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]");
  await expect(foot, "the foot once the ticked rows landed").toContainText("Made 3 changes");

  const issues = await listIssues("CORE");
  const parser = issues.find((issue) => issue.title === "Parser");
  expect(parser?.parent, "the new issue, under the issue it splits").toBe(epic.key);
  expect(
    issues.some((issue) => issue.title === "Writer"),
    "the unticked new issue"
  ).toBe(false);
  expect((await getIssue(child)).parent, "the child, under its new parent").toBe(parser?.key);
  const approved = await stored();
  expect(approved.spec, "the spec before any Accept").toBe(`${FIRST}\n\n${SECOND}`);
  expect(approved.suggestions, "the suggestion the approval posted").toBe(1);

  await bar(page).getByRole("button", { name: "Undo" }).click();
  await expect(foot, "the foot after Undo").toContainText(/^Undone 3 of 3 changes/u);
  expect((await getIssue(child)).parent, "the child, back under its first parent").toBe(epic.key);
  expect((await getIssue(parser?.key ?? "")).status, "the new issue, closed by Undo").toBe("done");
  const undone = await stored();
  expect(undone.spec, "the spec after Undo").toBe(`${FIRST}\n\n${SECOND}`);
  expect(
    JSON.stringify((await listComments(epic.key, spec)).map((comment) => comment.suggestion)),
    "the suggestion after Undo"
  ).toContain("rejected");
});
