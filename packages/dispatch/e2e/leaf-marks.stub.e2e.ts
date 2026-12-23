/** @stack stub
 *  The marks a leaf block keeps, read in a past version of the spec: the tree the server read that
 *  version's markdown into, drawn by the engine from one fixed answer, so it runs against a
 *  recording
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { expect, type Locator } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  type LeafRow,
  leafMarksInOneDocumentReading,
} from "../web/src/__tests__/pmdoc-leaf-readings";
import { createIssue, createProject } from "./api";
import { stubbed } from "./stub/stub-test";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-leaf-marks" },
  as: "agent" as const,
};

const entry = fixture("leaf-marks-in-one-document");

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: entry.markdown, title: "Inline leaves" },
    agentSession
  );
  return { issue: issue.key };
});

function readParagraphs(view: Locator): Promise<LeafRow[]> {
  return view.locator("p").evaluateAll((rendered) =>
    rendered.map((paragraph) => ({
      leaves: [
        ...paragraph.querySelectorAll(
          'span[data-type="html"], img:not(.ProseMirror-separator), sup[data-type="footnote_reference"]'
        ),
      ].map((leaf) => {
        const marks: string[] = [];
        for (
          let ancestor = leaf.parentElement;
          ancestor !== null && ancestor !== paragraph;
          ancestor = ancestor.parentElement
        ) {
          const tag = ancestor.tagName.toLowerCase();
          if (tag === "strong" || tag === "em" || tag === "del" || tag === "a") {
            marks.push(tag);
          }
        }
        return {
          identity:
            leaf.getAttribute("data-value") ??
            leaf.getAttribute("src") ??
            leaf.getAttribute("data-label") ??
            "",
          kind: leaf.tagName.toLowerCase(),
          marks,
        };
      }),
      text: paragraph.textContent ?? "",
    }))
  );
}

test("no mark reaches an inline leaf in a past version of the spec, and a declaration is raw HTML", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/spec?v=1`);
  const view = page.getByTestId("version-view");
  await expect(view.locator("p")).toHaveCount(leafMarksInOneDocumentReading.length);
  await expect.poll(() => readParagraphs(view)).toEqual(leafMarksInOneDocumentReading);
});
