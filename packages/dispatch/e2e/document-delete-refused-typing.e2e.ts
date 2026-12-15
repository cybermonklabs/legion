/** @stack real the server decides that what an open editor sends after its document's delete is
 *  refused for good: the restore brings the document back as it stood at the delete, and no
 *  keystroke the room was sent while the document was deleted reaches the store, then or later */
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Page, test } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject } from "./api";
import { documentEditor } from "./editor";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

const TEXT = "The launch goes out on Monday.";
const TYPED = " Typed while deleted.";

/** How long the stored text is watched after the restore: longer than a settlement's delay and a
 *  room's write, so a keystroke the restore lets through has landed by its end. */
const WATCH_MS = 3000;

/** The stored markdown of the document at `textUrl` once it owes no settlement, or null while it
 *  does. */
async function settledText(page: Page, textUrl: string): Promise<string | null> {
  const answer = await page.request.get(textUrl);
  expect(answer.status(), await answer.text()).toBe(200);
  const body = (await answer.json()) as { markdown: string; unsettled: boolean };
  return body.unsettled ? null : body.markdown;
}

// SLOW(>=2s): the live editor mounts twice, around a delete, keystrokes the room is sent after
// it, and a restore whose stored text is watched for WATCH_MS.
test("keystrokes an open editor sends after its document's delete are not stored by the restore", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  const path = `/issues/${issue.key}/artifacts/${notes.artifact.slug}`;
  await page.goto(path);
  const editor = documentEditor(page);
  await expect(editor).toContainText(TEXT);
  const origin = new URL(page.url()).origin;
  const artifactUrl = `${origin}/api/v1/artifacts/${notes.artifact.id}`;
  const textUrl = `${artifactUrl}/text`;
  await expect.poll(() => settledText(page, textUrl)).not.toBeNull();
  const atDelete = await settledText(page, textUrl);

  await editor.getByText(TEXT).click();
  await page.keyboard.press("End");
  const removed = await page.request.delete(artifactUrl, { headers: { Origin: origin } });
  expect(removed.status()).toBe(204);
  // The page has not read the delete off its feed yet, so its editor sends these to its room.
  await page.keyboard.type(TYPED, { delay: 60 });
  await expect(page.getByTestId("deleted-document")).toBeVisible();

  const restored = await page.request.post(`${artifactUrl}/restores`, {
    data: {},
    headers: { "Content-Type": "application/json", Origin: origin },
  });
  expect(restored.status()).toBe(200);
  // The watch reads the stored text every 250 ms for WATCH_MS: no keystroke the restore let
  // through may reach the store in that time, and WATCH_MS says why that window is long enough.
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; await sleep(250)) {
    const stored = await settledText(page, textUrl);
    if (stored !== null) {
      expect(stored, "the restore stored a keystroke sent while the document was deleted").toBe(
        atDelete
      );
    }
  }
  expect(await settledText(page, textUrl)).toBe(atDelete);

  await page.reload();
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(documentEditor(page)).not.toContainText("Typed");
});
