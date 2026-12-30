/** @stack real the Go server answers a page that comes back with what it missed, and stores what
 * the page's editor makes of it
 */

import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import type { DocumentFrame } from "./document-frames";
import { connectedDot, documentEditor, documentTransport, typeAtEnd } from "./editor";
import { storedRows } from "./kept-edits";
import { expect, test } from "./test";
import { asUser } from "./users";

const FIRST_JOIN_FRAME_BYTES = 64 * 1024;

const times = (count: number, block: (index: number) => string) =>
  Array.from({ length: count }, (_, index) => block(index));

const MISSED_BLOCKS = [
  times(1200, (index) => `- Item ${index}`).join("\n"),
  ["| A | B |", "| - | - |", ...times(300, (index) => `| c${index} | d${index} |`)].join("\n"),
  ...times(150, (index) => `> Quote ${index}.`).flatMap((quote, index) => [
    quote,
    `:::callout{#note-${index}}\nNote ${index}.\n:::`,
  ]),
  ':::ask{#way urgency="low" multiple="false"}\nWhich way?\n\n- Left: the short one\n- Right: the long one\n:::',
  "The agent's last line.",
].join("\n\n");

const carries = ({ clocks, deletes }: DocumentFrame) => clocks.length + deletes.length > 0;

for (const { name, during } of [
  { during: "", name: "sends no edit" },
  { during: "Typed away.", name: "sends only what was typed during the break" },
]) {
  // SLOW(>=2s): the page's connection is cut, and its provider waits before it connects again.
  test(`a page that comes back to a document an agent changed ${name}, and every block and mark stays`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "**Word** rest.\n\nMiddle.\n\nLast line.\n",
      title: "Back after a break",
    });
    const document = issue.primary_artifact_id;
    const agentEdits = (find: string, replacement: string) =>
      editArtifact(
        document,
        { ops: [{ find, op: "replace", with: replacement }] },
        { as: "agent" }
      );
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const transport = await documentTransport(page);
      const sent = () => transport.clientFrames().filter(carries);
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toContainText("Last line.");
      await expect(connectedDot(page)).toHaveText("connected");
      expect(sent()).toEqual([]);

      transport.hold();
      await transport.sever();
      if (during) await typeAtEnd(page, during);
      await agentEdits("**Word** rest.", "`Word` rest.");
      await agentEdits("`Word` rest.", "**Word** rest.");
      await editArtifact(
        document,
        { ops: [{ after: "Middle.", markdown: MISSED_BLOCKS, op: "insert" }] },
        { as: "agent" }
      );
      const before = await getArtifactText(document);

      const cut = transport.serverFrames().length;
      transport.holdServerFrames();
      await expect.poll(() => transport.release()).toBeGreaterThan(0);
      await expect(documentEditor(page)).toContainText("The agent's last line.");
      expect(sent().flatMap(({ deletes }) => deletes)).toEqual([]);
      if (!during) {
        expect(sent()).toEqual([]);
        expect(await storedRows(page, document)).toEqual([]);
      }
      const answer = transport.serverFrames().slice(cut).filter(carries);
      expect(answer.map(({ sync }) => sync)).toEqual(["step2"]);
      expect(answer[0]?.message.length).toBeGreaterThan(FIRST_JOIN_FRAME_BYTES);
      await transport.releaseServerFrames();

      if (!during) await typeAtEnd(page, "Typed after.");
      await expect
        .poll(async () => (await getArtifactText(document)).markdown)
        .toBe(`${before.markdown}\n${during || "Typed after."}\n`);
      await expect(documentEditor(page).locator("strong")).toHaveText(["Word"]);
    } finally {
      await context.close();
    }
  });
}
