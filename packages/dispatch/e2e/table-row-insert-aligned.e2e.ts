/** Real stack: the alignment of each cell a `doc-edit` insert adds to a table, which the server's
 *  edits route decides and writes into the live document the editor draws. */
import { createIssue, createProject, editArtifact } from "./api";
import { connectedDot, documentEditor } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// The edits route takes the insert as `dispatch doc-edit` sends it: an agent session's bearer,
// with the anchor quoting a cell's text.
const session = {
  actor: { kind: "session" as const, id: "e2e-row-insert", origin: { tmux: "dispatch:1.4" } },
  as: "agent" as const,
};

// A row inserted after the first row of a table whose first column is centred takes that
// column's alignment, so the editor, which draws the live tree, draws the new row's first cell
// centred, as it draws the first row's (INFRA-4345 R20). Before, the new cell held no alignment:
// the editor drew it at the start of its column, while the stored markdown read it back centred.
test("a row a doc-edit insert adds under a centred column is drawn centred, as the row above it is", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro.\n\n| Step | Owner |\n| :-: | --- |\n| first | ops |\n",
    title: "Aligned table",
  });
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "first", markdown: "| added | web |", op: "insert" }] },
    session
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    const editor = documentEditor(page);
    const first = editor.locator("td", { hasText: "first" });
    const added = editor.locator("td", { hasText: "added" });
    await expect(first).toHaveCount(1);
    await expect(added).toHaveCount(1);
    await expect(first.evaluate((cell) => getComputedStyle(cell).textAlign)).resolves.toBe(
      "center"
    );
    await expect(added.evaluate((cell) => getComputedStyle(cell).textAlign)).resolves.toBe(
      "center"
    );
  } finally {
    await alice.close();
  }
});
