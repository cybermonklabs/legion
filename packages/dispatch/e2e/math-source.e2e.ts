import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject, getArtifactText } from "./api";
import { runDispatch } from "./dispatch-cli";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const forms = fixture("math-release");
const source = "e^{i\\pi} + 1 = 0";

test.skip(process.env.DISPATCH_TEST_CREATE_STAGED !== "1", "requires the staged math server");

// Read the server's actual stored Markdown, not the editor's serializer or a request mock.
test("prose edits keep formula bytes and math source edits reach a second browser", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "Math collaboration",
    spec: forms.markdown,
  });
  const home = mkdtempSync(join(tmpdir(), "math-source-cli-"));
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const first = await alice.newPage();
    const second = await bob.newPage();
    await openSpec(first, issue.key, "Math forms begin.");
    await openSpec(second, issue.key, "Math forms begin.");
    const initial = (await getArtifactText(issue.primary_artifact_id)).markdown;
    expect(initial).toContain(source);
    await placeCaret(first, "after", "Math forms begin.");
    await first.keyboard.type(" Adjacent prose.");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(initial.replace("Math forms begin.", "Math forms begin. Adjacent prose."));
    await expect(documentEditor(second)).toContainText("Adjacent prose.");
    const math = documentEditor(first).locator('[data-math="inline"]').first();
    await math.locator("[data-math-preview]").click();
    await expect(math.locator("[data-math-source]")).toBeVisible();
    await placeCaret(first, "after", source, math.locator("[data-math-source]"));
    await first.keyboard.type("+z_2");
    const peer = documentEditor(second).locator('[data-math="inline"]').first();
    await expect(peer.locator("annotation")).toHaveText(`${source}+z_2`);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(`$${source}+z_2$`);
    // The same node moves from valid to invalid and back, without replacing nearby prose.
    await first.keyboard.type("{");
    await expect(math).toHaveAttribute("data-math-state", "error");
    await expect(peer).toHaveAttribute("data-math-state", "error");
    await expect(peer.locator("[data-math-source]")).toBeVisible();
    await expect(peer.locator("[data-math-error]")).not.toBeEmpty();
    await first.keyboard.press("Backspace");
    await expect(peer).toHaveAttribute("data-math-state", "ready");
    await expect(peer.locator("[data-math-error]")).toBeEmpty();
    await placeCaret(first, "after", "Math forms end.");
    await expect(math.locator("[data-math-source]")).toBeHidden();
    await expect(math.locator("math")).toBeVisible();
    await expect(documentEditor(second)).toContainText("Math forms end.");
    const edit = await runDispatch(
      [
        "doc-edit",
        "--issue",
        issue.key,
        "--artifact",
        "spec",
        "--ops-json",
        JSON.stringify([
          {
            op: "replace",
            find: "\\sum_{i=1}^{n} a_i",
            with: "\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5",
          },
        ]),
      ],
      home
    );
    expect(edit.code, edit.stdout + edit.stderr).toBe(0);
    await expect(
      documentEditor(second).locator('[data-math="block"]').first().locator("annotation")
    ).toHaveText("\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5");
    const expected = initial
      .replace("Math forms begin.", "Math forms begin. Adjacent prose.")
      .replace(`$${source}$`, `$${source}+z_2$`)
      .replace("\\sum_{i=1}^{n} a_i", "\\sum_{i=1}^{n} a_i + \\text{CORE-1} + \\$5");
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe(expected);
    const read = await runDispatch(["doc-read", "--issue", issue.key], home);
    expect(read.code, read.stdout + read.stderr).toBe(0);
    expect(read.stdout.startsWith(expected)).toBe(true);
    await testInfo.attach("stored-math-cli.txt", {
      body: edit.stdout + edit.stderr + read.stdout + read.stderr,
      contentType: "text/plain",
    });
  } finally {
    await alice.close();
    await bob.close();
    rmSync(home, { recursive: true, force: true });
  }
});
