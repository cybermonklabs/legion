/** @stack real On a phone, a person takes every word out of a written Spec and puts the words into
 *  the conversation. The emptied Spec keeps its place on the page, its Undo and its earlier
 *  versions after the empty text is saved, after Back, and on a later visit; and while the cut
 *  cannot be saved, or is refused, the words stay within reach. */

import {
  createIssue,
  createProject,
  getArtifact,
  getArtifactText,
  listComments,
  patchIssue,
} from "./api";
import { documentEditor, documentTransport } from "./editor";
import { marksWritten } from "./mark-requests";
import { expect, type Locator, type Page, test } from "./test";

const WORDS = [
  "The log and its photos",
  "The log keeps each write in the place it was written.",
  "It keeps every photo.",
  "It keeps the order of its writes.",
] as const;
const [HEAD, PARAGRAPH, ...POINTS] = WORDS;
const SPEC = `# ${HEAD}\n\n${PARAGRAPH}\n\n${POINTS.map((point) => `- ${point}\n`).join("")}`;

test.use({
  conversation: "rule",
  hasTouch: true,
  isMobile: true,
  viewport: { height: 844, width: 390 },
});

function tab(page: Page, name: "Spec" | "Conversation"): Locator {
  return page
    .getByRole("tablist", { name: "Issue detail" })
    .getByRole("tab", { exact: true, name });
}

async function newestVersion(artifact: string): Promise<{ number: number; size: number }> {
  const { versions } = await getArtifact(artifact);
  const number = Math.max(...(versions ?? []).map((version) => version.number));
  const size = versions?.find((version) => version.number === number)?.size;
  if (size === undefined) throw new Error("the Spec has no version with a size");
  return { number, size };
}

function versionsDrawn(page: Page): ReadonlySet<number> {
  const drawn = new Set<number>();
  page.on("request", (request) => {
    for (const item of marksWritten(request)?.items ?? []) {
      if (item.kind === "artifact" && typeof item.read_version === "number") {
        drawn.add(item.read_version);
      }
    }
  });
  return drawn;
}

async function cutAll(page: Page): Promise<void> {
  await documentEditor(page).getByText(PARAGRAPH).tap();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("ControlOrMeta+x");
  await expect(documentEditor(page)).not.toContainText(PARAGRAPH);
}

async function cutAndSaved(page: Page, artifact: string, drawn: ReadonlySet<number>) {
  await cutAll(page);
  await expect.poll(async () => (await newestVersion(artifact)).size, "the cut is saved").toBe(0);
  const { number } = await newestVersion(artifact);
  await expect.poll(() => drawn.has(number), "the page draws the emptied version").toBe(true);
}

async function undo(page: Page): Promise<void> {
  await page.keyboard.press("ControlOrMeta+z");
  for (const words of WORDS) await expect(documentEditor(page)).toContainText(words);
}

function versionMenu(page: Page): Locator {
  return page.getByRole("button", { name: "Version Current version" });
}

async function openTheWrittenVersion(page: Page): Promise<void> {
  await versionMenu(page).tap();
  await page.getByRole("option", { exact: true, name: "Version 1" }).tap();
  const earlier = page.locator("#issue-spec-panel").getByRole("article", { name: "Document" });
  for (const words of WORDS) await expect(earlier).toContainText(words);
}

async function openTheSpec(page: Page): Promise<{ key: string; spec: string }> {
  await createProject({ key: "MOVE", name: "Words that move" });
  const { key, primary_artifact_id: spec } = await createIssue({
    project: "MOVE",
    spec: SPEC,
    title: "Move the words",
  });
  await page.goto(`/issues/${key}`);
  await expect(documentEditor(page)).toContainText(WORDS[3]);
  return { key, spec };
}

// SLOW(>=2s): one issue, two page loads, three saves of a live document, and a post.
test("spec-cut-out: the words cut out of a Spec come back with Undo after the save and after Back, move into the conversation once, and stay in the Spec's earlier version", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const drawn = versionsDrawn(page);
  const { key, spec } = await openTheSpec(page);

  await cutAndSaved(page, spec, drawn);
  await expect(versionMenu(page)).toBeVisible();
  await expect(tab(page, "Spec")).toHaveAttribute("aria-selected", "true");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}$`));
  await tab(page, "Conversation").tap();
  await expect(documentEditor(page)).toBeHidden();
  await page.goBack();
  await expect(versionMenu(page)).toBeVisible();
  await documentEditor(page).tap();
  await undo(page);
  await expect
    .poll(async () => (await getArtifactText(spec)).markdown, "the words are saved again")
    .toContain(WORDS[3]);

  await cutAndSaved(page, spec, drawn);
  await tab(page, "Conversation").tap();
  await page.getByRole("button", { name: "Write a new line" }).tap();
  const line = page.getByRole("textbox", { name: "Row words" });
  await expect(line).toBeFocused();
  await page.keyboard.press("ControlOrMeta+v");
  await expect(line).toHaveValue(new RegExp(WORDS[3]));
  await tab(page, "Spec").tap();
  await expect.poll(async () => (await listComments(key)).length, "the post is saved").toBe(1);

  await page.goto(`/issues/${key}/conversation`);
  const row = page.locator("[data-tree-row]");
  for (const words of WORDS) await expect(row.getByText(words)).toBeVisible();
  expect((await listComments(key)).length, "the words are posted once").toBe(1);

  await tab(page, "Spec").tap();
  await page.reload();
  await openTheWrittenVersion(page);
});

// SLOW(>=2s): one issue, two page loads, and a live document whose connection is cut twice.
test("spec-cut-refused: while a cut cannot be saved Undo brings the words back, and a cut that is refused leaves the words in the Spec", async ({
  page,
}) => {
  const transport = await documentTransport(page);
  const { key, spec } = await openTheSpec(page);
  transport.hold();
  await transport.sever();

  await cutAll(page);
  await expect(versionMenu(page)).toBeVisible();
  await undo(page);

  await cutAll(page);
  await patchIssue(key, { status: "done" });
  await page.reload();
  await transport.release();
  for (const words of WORDS) {
    await expect(page.locator("#issue-spec-panel")).toContainText(words);
  }
  await expect(versionMenu(page)).toBeVisible();
  expect((await newestVersion(spec)).number, "no empty version is saved").toBe(1);
});
