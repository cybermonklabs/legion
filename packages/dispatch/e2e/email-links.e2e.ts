/** @stack real asserts in the live editor before the past version */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  createIssue,
  createProject,
  editArtifact,
  getIssueArtifactText,
  listArtifactVersions,
} from "./api";
import { documentEditor, openSpec, pickVersion } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

declare global {
  interface Window {
    __dispatchOpened?: string[];
  }
}

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-email-links" },
  as: "agent" as const,
};

const entry = fixture("email-autolinks-in-a-spec");

const [firstBlock, ...insertedBlocks] = entry.markdown.trimEnd().split("\n\n");

test("an email address written into a spec is a mailto link in the editor and in a past version", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${firstBlock}\n`,
    title: "Email addresses in specs",
  });

  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: insertedBlocks.join("\n\n"), op: "insert" }] },
    agentSession
  );
  const newestVersion = async () =>
    Math.max(
      ...(await listArtifactVersions(issue.primary_artifact_id)).map(({ number }) => number)
    );
  await expect.poll(newestVersion).toBeGreaterThan(1);
  const written = await newestVersion();

  const stored = (await getIssueArtifactText(issue.key, "spec")).markdown;
  expect(stored).toContain("[first@b.test](mailto:first@b.test)");
  expect(stored).toContain("[second@b.test](mailto:second@b.test)");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.addInitScript(() => {
      const opened: string[] = [];
      window.__dispatchOpened = opened;
      window.open = (url?: string | URL) => {
        opened.push(String(url));
        return null;
      };
    });
    const opened = () => page.evaluate(() => window.__dispatchOpened ?? []);

    await openSpec(page, issue.key, entry.reading.paragraphs[2].text);
    const editor = documentEditor(page);
    await expect(editor.getByRole("link", { name: "first@b.test" })).toHaveAttribute(
      "href",
      "mailto:first@b.test"
    );
    const second = editor.getByRole("link", { name: "second@b.test" });
    await expect(second).toHaveAttribute("href", "mailto:second@b.test");
    await second.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(opened).toEqual(["mailto:second@b.test"]);

    await pickVersion(page, written);
    const versionView = page.getByTestId("version-view");
    const first = versionView.getByRole("link", { name: "first@b.test" });
    await expect(first).toHaveAttribute("href", "mailto:first@b.test");
    await expect(versionView.getByRole("link", { name: "second@b.test" })).toHaveAttribute(
      "href",
      "mailto:second@b.test"
    );
    await first.click();
    await expect.poll(opened).toEqual(["mailto:second@b.test", "mailto:first@b.test"]);
  } finally {
    await alice.close();
  }
});
