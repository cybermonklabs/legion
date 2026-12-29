/** @stack real asserts the readings inside the live document editor */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createProject, createProjectDocument } from "./api";
import { connectedDot, documentEditor, expectParagraphReadings } from "./editor";
import { expect, test } from "./test";
import { withAlice } from "./users";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-writer-spelling" },
  as: "agent" as const,
};

const entry = fixture("writer-spells-a-flanked-letter-after-a-backslash");

test("a document with escapes beside emphasis around a tilde is stored, and its page draws the runs the engine reads", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument(
    "CORE",
    { content: entry.markdown, name: "spelling.md" },
    agentSession
  );
  const { slug } = document.artifact;
  expect(slug).toBe("spelling-md");
  await withAlice(browser, async (page) => {
    await page.goto(`/projects/CORE/documents/${slug}`);
    await expect(connectedDot(page)).toHaveText("connected");
    await expectParagraphReadings(documentEditor(page), entry.reading.paragraphs);
  });
});
