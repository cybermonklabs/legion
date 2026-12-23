/** @stack stub
 *  An asterisk beside a tilde, read in a past version of the spec: the tree the server read that
 *  version's markdown into, which the page draws from one fixed answer, so it runs against a
 *  recording
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject } from "./api";
import { expectParagraphReadings } from "./editor";
import { stubbed } from "./stub/stub-test";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-emphasis-beside-a-tilde" },
  as: "agent" as const,
};

const entry = fixture("emphasis-beside-a-tilde");

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: entry.markdown, title: "Emphasis beside a tilde" },
    agentSession
  );
  return { issue: issue.key };
});

test("an asterisk beside a tilde emphasizes as the engine reads it in a past version of the spec", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/spec?v=1`);
  await expectParagraphReadings(page.getByTestId("version-view"), entry.reading.paragraphs);
});
