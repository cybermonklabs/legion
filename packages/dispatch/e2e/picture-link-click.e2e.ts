/** @stack real the link is clicked inside the live document editor */
import { createIssue, createIssueArtifact, createProject, editArtifact } from "./api";
import { documentEditor, openSpec } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-picture-link-click" },
  as: "agent" as const,
};

test("a fallback link far down the document opens the artifact's page on a plain click @firefox", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const filler = Array.from({ length: 40 }, (_, i) => `Filler paragraph ${i + 1}.`).join("\n\n");
  const issue = await createIssue({
    project: "CORE",
    spec: `# Pictures\n\n${filler}`,
    title: "A link far down the spec",
  });
  await createIssueArtifact(issue.key, { content: "# Notes\n", name: "notes.md" }, agentSession);
  const source = `dispatch://${issue.key}/artifact/notes-md`;
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [{ after: "end", markdown: `![notes.md](${source})\n\nBelow the link.`, op: "insert" }],
    },
    agentSession
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Below the link.");
    const picture = documentEditor(page).locator(`[data-dispatch-doc-picture="${source}"]`);
    await picture.scrollIntoViewIfNeeded();
    const link = picture.getByRole("link", { name: `${issue.key} notes-md` });
    await expect(link).toBeInViewport();
    await link.click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/notes-md`);
  } finally {
    await alice.close();
  }
});
