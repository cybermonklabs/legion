/** @stack stub
 *  An indented code block's whitespace-only lines, read in a past version of the spec: the tree
 *  the server read that version's markdown into, drawn by the engine from one fixed answer, so it
 *  runs against a recording (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { expect, type Locator } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { listsSpacedByIndentedCodeReading } from "../web/src/__tests__/pmdoc-leaf-readings";
import { createIssue, createProject } from "./api";
import { stubbed } from "./stub/stub-test";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-indented-code-whitespace-lines" },
  as: "agent" as const,
};

const entry = fixture("lists-spaced-by-indented-code-whitespace-lines");

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: entry.markdown, title: "Indented code whitespace lines" },
    agentSession
  );
  return { issue: issue.key };
});

async function expectEngineReading(view: Locator): Promise<void> {
  await expect(view.getByText("End.", { exact: true })).toBeVisible();
  await expect
    .poll(async () =>
      JSON.stringify({
        code: await view
          .locator("pre code")
          .evaluateAll((blocks) => blocks.map((block) => block.textContent)),
        items: await view
          .locator("li")
          .evaluateAll((items) => items.map((item) => item.getAttribute("data-spread"))),
        lists: await view
          .locator("ul, ol")
          .evaluateAll((lists) => lists.map((list) => list.getAttribute("data-spread"))),
      })
    )
    .toBe(JSON.stringify(listsSpacedByIndentedCodeReading));
}

test("an indented code block's trailing whitespace lines stay in the block and spread nothing in a past version of the spec", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/spec?v=1`);
  await expectEngineReading(page.getByTestId("version-view"));
});
