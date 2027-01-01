/** @stack real a second page loads what the first one's author pasted and the server stored
 */

import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor, openSpec, paste } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const count of [1000, 5000]) {
  // SLOW(>=2s): a long document is pasted, stored and opened again.
  test(`measures how long a page takes to open ${count} pasted paragraphs`, async ({ browser }) => {
    test.setTimeout(860_000);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", spec: "First.\n", title: "Long" });
    const last = `Paragraph ${count - 1} ends.`;
    const html = Array.from({ length: count }, (_, at) => `<p>Paragraph ${at} ends.</p>`).join("");
    const told: string[] = [];
    const alice = await asUser(browser, "alice");
    const bob = await asUser(browser, "bob");
    try {
      const writer = await alice.newPage();
      await openSpec(writer, issue.key, "First.");
      await documentEditor(writer).click();
      await writer.keyboard.press("Control+End");
      let began = Date.now();
      await paste(writer, { html, text: last });
      told.push(`paste ${Date.now() - began} ms`);
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown.includes(last), {
          timeout: 60_000,
        })
        .toBe(true);
      await alice.close();
      const reader = await bob.newPage();
      began = Date.now();
      await reader.goto(`/issues/${issue.key}/spec`);
      const whole = await expect(documentEditor(reader))
        .toContainText(last, { timeout: 600_000 })
        .then(() => true)
        .catch(() => false);
      const paragraphs = await documentEditor(reader).locator("p").count();
      told.push(`${whole ? "opened in" : "NOT open after"} ${Date.now() - began} ms, ${paragraphs} paragraphs`);
      told.push(
        `authored ${await documentEditor(reader).locator("[data-proof-authored], .proof-authored, [data-proof='authored']").count()}`
      );
      if (whole) {
        await documentEditor(reader).click();
        await reader.keyboard.press("Control+End");
        const keys = await documentEditor(reader).evaluate(() =>
          Array.from({ length: 10 }, () => {
            const at = performance.now();
            document.execCommand("insertText", false, "x");
            return Math.round(performance.now() - at);
          })
        );
        told.push(`ten keys ${keys.join(" ")} ms`);
      }
    } finally {
      await bob.close();
    }
    throw new Error(`PAGELOAD ${count}: ${told.join("; ")}`);
  });
}
