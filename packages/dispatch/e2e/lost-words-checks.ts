import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { blockId, connectedDot, documentEditor, documentTransport, placeCaret } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { pendingEditRows } from "./kept-edits";
import { expect, type Page } from "./test";

const PARAGRAPH = "The red fox walks over the bridge.";
const NEXT = "The second paragraph waits.";
const SPEC = `The first paragraph stays.\n\n${PARAGRAPH}\n\n${NEXT}\n`;
const PROBE = { intervals: [50, 50, 100, 200, 500] };

declare global {
  interface Window {
    __dispatchHoldSocketSends?: boolean;
  }
}

export const lostWords = (page: Page) =>
  page.getByRole("region", { name: "Your words that were removed" });

export async function openDocument(page: Page, title: string) {
  await createProject({ key: "LOST", name: "Lost words" });
  const issue = await createIssue({ project: "LOST", spec: SPEC, title });
  const transport = await documentTransport(page);
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toContainText(PARAGRAPH);
  const artifactId = issue.primary_artifact_id;
  const markdown = async () => (await getArtifactText(artifactId)).markdown;
  return {
    artifactId,
    markdown,
    transport,
    async agentDeletes(text: string, process?: DispatchProcess) {
      const block = await blockId(artifactId, text);
      await editArtifact(
        artifactId,
        { ops: [{ block, op: "delete" }] },
        {
          as: "agent",
          ...(process === undefined ? {} : { process }),
        }
      );
    },
  };
}

type OpenDocument = Awaited<ReturnType<typeof openDocument>>;

export async function wordsTypedBesideADeletion(
  page: Page,
  document: OpenDocument,
  process?: DispatchProcess
): Promise<void> {
  await placeCaret(page, "after", NEXT);
  await page.keyboard.type(" The agent reads this.");
  await expect.poll(document.markdown, PROBE).toContain("The agent reads this.");
  await document.agentDeletes(`${NEXT} The agent reads this.`, process);
  await expect(documentEditor(page)).not.toContainText("The agent reads this.");
  await expect(lostWords(page)).toHaveCount(0);

  await page.evaluate(() => {
    window.__dispatchHoldSocketSends = true;
  });
  await placeCaret(page, "after", PARAGRAPH);
  await page.keyboard.type(" Carry a rope.");
  await document.agentDeletes(PARAGRAPH, process);
  await expect(documentEditor(page)).not.toContainText("Carry a rope.");
  await expect(lostWords(page)).toContainText("Your words were removed: “Carry a rope.”");
  await page.evaluate(() => {
    window.__dispatchHoldSocketSends = undefined;
  });
}

export async function wordsTypedWhileOffline(
  page: Page,
  { agentDeletes, artifactId, markdown, transport }: OpenDocument,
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
  await agentDeletes(PARAGRAPH, process);
  await page.reload();
  await transport.release();

  const line = lostWords(page).getByRole("button", { name: /Your words were removed/u });
  await expect(line).toHaveText("Your words were removed: “Carry a second rope.”");
  expect(await markdown()).not.toContain("Carry a second rope.");

  await page.reload();
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(line, "the notice after another load").toBeVisible();
  await lostWords(page).getByRole("button", { name: "Put back" }).click();
  await expect(lostWords(page)).toHaveCount(0);
  await expect
    .poll(markdown, PROBE)
    .toBe(`The first paragraph stays.\n\nCarry a second rope.\n\n${NEXT}\n`);
}
