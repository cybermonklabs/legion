/** @stack real the Decisions view reads the server's own Decisions read, and the same row runs
 *  against the release before's server */
import { answerAsk, createIssue, createProject, listIssueAsks } from "./api";
import { expect, test } from "./test";

const QUESTION = "Which transport do the services speak?";
const ANSWER = "Plain HTTP for every service.";
const DEFECT_ONE =
  "defect 1: the Decisions view shows nothing for an issue whose decisions are not in a decisions document";

test("the Decisions view lists the answered ask of an issue that holds no decisions document", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec:
      "The services speak to each other today in three ways.\n\n" +
      `:::ask{#q-transport urgency="med" multiple="false"}\n${QUESTION}\n\n` +
      "- REST: Plain HTTP\n- gRPC: Streaming\n:::\n",
    title: "One transport",
  });
  let askId = "";
  await expect
    .poll(
      async () => {
        const found = (await listIssueAsks(issue.key)).find(
          (ask) => ask.block_id === "q-transport"
        );
        askId = found?.id ?? "";
        return askId !== "";
      },
      { message: "the settlement opened no ask for the spec's ask block q-transport" }
    )
    .toBe(true);
  await answerAsk(askId, { expected_edited_at: null, selected: ["REST"], text: ANSWER });

  await page.goto(`/issues/${issue.key}/decisions`);
  const row = page
    .locator("li[data-decision]")
    .filter({ has: page.getByRole("heading", { exact: true, name: QUESTION }) });
  await expect(row, DEFECT_ONE).toHaveCount(1);
  await expect(
    row,
    "the Decisions view draws the answered ask without the person's answer"
  ).toContainText(ANSWER);
});
