/** @stack real asserts in the live spec editor (`/ws/doc`) as well as the Conversation */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createComment, createIssue, createProject, getArtifactText } from "./api";
import { documentEditor, openSpec } from "./editor";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

const entry = fixture("bare-addresses-each-with-its-own-host");

const links: { href: string; name: string }[][] = [
  [{ href: "http://lower.test", name: "http://lower.test" }],
  [{ href: "https://semi.test", name: "https://semi.test" }],
  [{ href: "https://hash.test", name: "https://hash.test" }],
  [{ href: "https://amp.test", name: "https://amp.test" }],
  [{ href: "https://star.test", name: "https://star.test" }],
  [
    { href: "http://www.a.test/?u=", name: "www.a.test/?u=" },
    { href: "https://b.test", name: "https://b.test" },
  ],
  [{ href: "https://quote.test", name: "https://quote.test" }],
  [{ href: "https://a.test/a", name: "https://a.test/a" }],
  [{ href: "http://b.test/a_", name: "http://b.test/a_" }],
];

test.describe("a bare web address is a link in a document written through the API, as in a comment", () => {
  // SLOW(>=2s): 3,811 ms in this head's four-worker CI report (`dispatch-e2e-report-1` of run
  test("after punctuation or an escaped scheme colon", async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: entry.markdown,
      title: "Address links",
    });
    const comment = await createComment(issue.key, { body: entry.markdown });

    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const rows = links.map((row, index) => ({
        links: row,
        text: entry.reading.paragraphs[index + 1].text,
      }));

      const expectRows = async (root: Locator): Promise<void> => {
        for (const row of rows) {
          await expect(root).toContainText(row.text);
          for (const link of row.links) {
            await expect(root.getByRole("link", { name: link.name, exact: true })).toHaveAttribute(
              "href",
              link.href
            );
          }
        }
      };

      await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
      await expectRows(page.locator(`[data-thread-entry="${comment.id}"]`));

      await openSpec(page, issue.key, rows[0].text);
      await expectRows(documentEditor(page));

      expect((await getArtifactText(issue.primary_artifact_id)).markdown).not.toContain("\\:");
    } finally {
      await context.close();
    }
  });
});
