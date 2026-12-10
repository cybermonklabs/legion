/** @stack real the Decisions view reads the server's own Decisions read, and the same row runs
 *  against the release before's server */
import { answerAsk, createIssue, createProject, listIssueAsks } from "./api";
import { expect, test } from "./test";

// The first defect of the Decisions view, a view that shows nothing: the release before read an
// issue's decisions from a separate decisions document alone, so an issue whose one decision is an
// answered ask of its spec showed nothing. The row seeds that issue through routes the release
// before serves too - the issue's create with its spec, the settlement that opens the spec's ask,
// and a person's answer - and writes no decisions document, so it runs unchanged against that
// release's server (`DISPATCH_E2E_SERVER_BIN`, `e2e/run-server.sh`), where it fails with the
// defect's words. It finds the row by what both pages draw: the question as the row's heading and
// the person's answer in its words.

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
  // The settlement opens the ask its spec holds, and the person answers it.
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
