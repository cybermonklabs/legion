import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { blockId, connectedDot, documentEditor, documentTransport, placeCaret } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { pendingEditRows } from "./kept-edits";
import { expect, type Page } from "./test";

export const FIRST = "The first paragraph stays.";
export const PARAGRAPH = "The red fox walks over the bridge.";
export const NEXT = "The second paragraph waits.";
const SPEC = `${FIRST}\n\n${PARAGRAPH}\n\n${NEXT}\n`;
export const PROBE = { intervals: [50, 50, 100, 200, 500] };

declare global {
  interface Window {
    __dispatchHoldSocketSends?: boolean;
  }
}

export const lostWords = (page: Page) =>
  page.getByRole("region", { name: "Your words that were removed" });

export const removedLine = (page: Page) => lostWords(page).getByText("Your words were removed: ");

export const removedPieces = (page: Page) => lostWords(page).getByRole("listitem");

export async function openDocument(page: Page, title: string, spec = SPEC) {
  await createProject({ key: "LOST", name: "Lost words" });
  const issue = await createIssue({ project: "LOST", spec, title });
  const transport = await documentTransport(page);
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toContainText(PARAGRAPH);
  const artifactId = issue.primary_artifact_id;
  const on = (process?: DispatchProcess) => (process === undefined ? {} : { process });
  return {
    artifactId,
    next: await blockId(artifactId, NEXT),
    paragraph: await blockId(artifactId, PARAGRAPH),
    transport,
    async agentDeletes(blocks: string | readonly string[], process?: DispatchProcess) {
      await editArtifact(
        artifactId,
        { ops: [blocks].flat().map((block) => ({ block, op: "delete" as const })) },
        { as: "agent", ...on(process) }
      );
    },
    async markdown(process?: DispatchProcess) {
      return (await getArtifactText(artifactId, on(process))).markdown;
    },
  };
}

type OpenDocument = Awaited<ReturnType<typeof openDocument>>;

export async function losesWords(
  page: Page,
  document: OpenDocument,
  typed: readonly (readonly [words: string, behind: string])[]
): Promise<void> {
  const blocks = await Promise.all(typed.map(([, behind]) => blockId(document.artifactId, behind)));
  document.transport.holdClientFrames(({ sync }) => sync === "update");
  for (const [words, behind] of typed) {
    await placeCaret(page, "after", behind);
    await page.keyboard.type(` ${words}`);
  }
  await document.agentDeletes(blocks);
  await expect(lostWords(page)).toBeVisible();
  await document.transport.releaseClientFrames();
}

export async function wordsTypedBesideADeletion(
  page: Page,
  document: OpenDocument,
  {
    process,
    typed = "Carry a rope.",
    shown = `Your words were removed: “${typed}”`,
  }: { process?: DispatchProcess; typed?: string; shown?: string | RegExp } = {}
): Promise<void> {
  await placeCaret(page, "after", NEXT);
  await page.keyboard.type(" The agent reads this.");
  await expect.poll(() => document.markdown(process), PROBE).toContain("The agent reads this.");
  await document.agentDeletes(document.next, process);
  await expect(documentEditor(page)).not.toContainText("The agent reads this.");
  await expect(lostWords(page)).toHaveCount(0);

  await page.evaluate(() => {
    window.__dispatchHoldSocketSends = true;
  });
  await placeCaret(page, "after", PARAGRAPH);
  await page.keyboard.type(` ${typed}`);
  await document.agentDeletes(document.paragraph, process);
  await expect(documentEditor(page)).not.toContainText(typed);
  await expect(removedLine(page)).toHaveText(shown);
  await page.evaluate(() => {
    window.__dispatchHoldSocketSends = undefined;
  });
}

export async function wordsTypedWhileOffline(
  page: Page,
  { agentDeletes, artifactId, markdown, paragraph, transport }: OpenDocument,
  process?: DispatchProcess
): Promise<void> {
  transport.hold();
  await transport.sever();
  await placeCaret(page, "after", PARAGRAPH);
  const typed = " Carry a second rope.";
  await page.keyboard.type(typed);
  await expect
    .poll(async () => (await pendingEditRows(page, artifactId)).length, PROBE)
    .toBeGreaterThanOrEqual(typed.length);
  await agentDeletes(paragraph, process);
  await page.reload();
  await transport.release();

  const line = removedLine(page);
  await expect(line).toHaveText("Your words were removed: “Carry a second rope.”");
  expect(await markdown()).not.toContain("Carry a second rope.");

  await page.reload();
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(line, "the notice after another load").toBeVisible();
  await lostWords(page).getByRole("button", { name: "Put back" }).click();
  await expect(lostWords(page)).toHaveCount(0);
  await expect
    .poll(() => markdown(process), PROBE)
    .toBe(`The first paragraph stays.\n\nCarry a second rope.\n\n${NEXT}\n`);
}
