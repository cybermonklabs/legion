/** @stack stub
 *  Tilde runs of different lengths, read in a past version of the spec: the tree the server read
 *  that version's markdown into, drawn by the engine from one fixed answer, so it runs against a
 *  recording
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject } from "./api";
import { expectParagraphReadings } from "./editor";
import { stubbed } from "./stub/stub-test";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-strikethrough" },
  as: "agent" as const,
};

const entry = fixture("strikethrough-run-lengths");

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: entry.markdown, title: "Tilde runs" },
    agentSession
  );
  return { issue: issue.key };
});

test("tilde runs of different lengths stay text in a past version of the spec, and a run after an escaped tilde strikes", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/spec?v=1`);
  await expectParagraphReadings(page.getByTestId("version-view"), entry.reading.paragraphs);
});
