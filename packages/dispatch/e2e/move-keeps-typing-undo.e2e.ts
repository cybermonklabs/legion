/** @stack real two independent editors submit a move and concurrent typing to one document room */
import { setTimeout as wait } from "node:timers/promises";
import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import type { DocumentFrame } from "./document-frames";
import {
  blockId,
  connectedDot,
  documentEditor,
  documentTexts,
  documentTransport,
  lastFrameIndex,
  placeCaret,
} from "./editor";
import {
  expectMarkedMove,
  hasDocumentEdit,
  isMoveRecord,
  releaseEdits,
} from "./move-keeps-typing-wire";
import { expect, type Page, test } from "./test";
import { asUser, signIn } from "./users";
import { readStored } from "./witness/shadow";
import { holdDocumentLock, receivedWhileHeld } from "./witness/store-gate";

const original = {
  paragraphs: ["A stone sinks.", "The kite flew"],
  markdown: "A stone sinks.\n\nThe kite flew\n",
} as const;
const moved = {
  paragraphs: ["The kite flew", "A stone sinks."],
  markdown: "The kite flew\n\nA stone sinks.\n",
} as const;
const typed = {
  paragraphs: ["A stone sinks.", "The kite flew by"],
  markdown: "A stone sinks.\n\nThe kite flew by\n",
} as const;
const merged = {
  paragraphs: ["The kite flew by", "A stone sinks."],
  markdown: "The kite flew by\n\nA stone sinks.\n",
} as const;

async function expectRows(
  page: Page,
  paragraphs: readonly string[],
  ids: readonly string[],
  message: string
): Promise<void> {
  const rows = documentEditor(page).locator(":scope > p");
  await expect.poll(() => documentTexts(rows), { message }).toEqual(paragraphs);
  await expect
    .poll(
      () => rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-block-id"))),
      { message: `${message}. The paragraphs have the original block IDs in order` }
    )
    .toEqual(ids);
}

async function expectStored(artifactId: string, markdown: string, message: string): Promise<void> {
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown, { message })
    .toBe(markdown);
}

async function ready(page: Page): Promise<void> {
  await expect(connectedDot(page)).toHaveText("connected");
  await expect(documentEditor(page)).toBeEditable();
}

async function durableParagraphs(id: string): Promise<(readonly [unknown, string])[]> {
  const { above, doc, tree, pending, rows } = await readStored(id);
  try {
    expect(rows.length, "the durable read contains Yjs updates").toBeGreaterThan(0);
    expect(above, "the durable read covers every stored update").toBe(0);
    expect(pending, "the durable document integrates every update it contains").toBe(false);
    return (tree.content ?? []).map((node) => [
      node.attrs?.blockId,
      (node.content ?? []).map(({ text }) => text ?? "").join(""),
    ]);
  } finally {
    doc.destroy();
  }
}

test.use({ signedIn: false });

test.beforeAll(() => {
  expect(process.env.PLAYWRIGHT_BASE_URL, "Use the per-run Dispatch stack").toBeFalsy();
});

for (const { title, moveFirst } of [
  {
    title: "a moved paragraph keeps concurrent typing when the move reaches Dispatch first",
    moveFirst: true,
  },
  {
    title: "a moved paragraph keeps concurrent typing when typing reaches Dispatch first",
    moveFirst: false,
  },
]) {
  // SLOW(>=2s): Two editors cross live updates, undo them separately and reload the stored document.
  test(title, async ({ browser, page: mover }) => {
    test.setTimeout(120_000);
    expect(process.env.PLAYWRIGHT_BASE_URL, "Use the per-run Dispatch stack").toBeFalsy();
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "A stone sinks.\n",
      title: "Two paragraphs",
    });
    const artifactId = issue.primary_artifact_id;
    await editArtifact(
      artifactId,
      { ops: [{ after: "end", markdown: "The kite flew\n", op: "insert" }] },
      { as: "agent" }
    );
    await expectStored(artifactId, original.markdown, "Dispatch has the two seeded paragraphs");
    const stoneId = await blockId(artifactId, "A stone sinks.");
    const kiteId = await blockId(artifactId, "The kite flew");
    expect(kiteId, "the fixture has two distinct block IDs").not.toBe(stoneId);
    const originalIds = [stoneId, kiteId];
    const movedIds = [kiteId, stoneId];

    await signIn(mover.context(), "alice");
    const bob = await asUser(browser, "bob");
    try {
      const typist = await bob.newPage();
      const moverWire = await documentTransport(mover);
      const typistWire = await documentTransport(typist);
      const url = `/issues/${issue.key}/spec`;
      await Promise.all([mover.goto(url), typist.goto(url)]);
      await Promise.all([ready(mover), ready(typist)]);
      await expectRows(
        mover,
        original.paragraphs,
        originalIds,
        "Mover starts on the seeded document"
      );
      await expectRows(
        typist,
        original.paragraphs,
        originalIds,
        "Typist starts on the same document"
      );

      const mac = await mover.evaluate(() => navigator.userAgent.includes("Mac"));
      const moveKey = mac ? "Meta+Shift+ArrowUp" : "Alt+Shift+ArrowUp";
      const undoKey = mac ? "Meta+z" : "Control+z";
      const documentData = (frame: DocumentFrame) =>
        frame.document === artifactId && (frame.sync === "update" || frame.sync === "step2");
      for (const transport of [moverWire, typistWire]) {
        transport.holdClientFrames(documentData);
        transport.holdServerFrames(documentData);
      }

      await placeCaret(typist, "after", "The kite flew");
      await typist.keyboard.type(" by");
      await expectRows(typist, typed.paragraphs, originalIds, "Typist locally appends the word");
      await expectRows(mover, original.paragraphs, originalIds, "The mover has received no typing");
      await placeCaret(mover, "before", "The kite flew");
      await mover.keyboard.press(moveKey);
      await expectRows(
        mover,
        moved.paragraphs,
        movedIds,
        "Mover locally moves the lower paragraph up"
      );
      await expectRows(typist, typed.paragraphs, originalIds, "The typist has received no move");

      await expect
        .poll(() => moverWire.heldClientFrames().some(hasDocumentEdit), {
          message: "The move produced a held document edit",
        })
        .toBe(true);
      await expect
        .poll(() => typistWire.heldClientFrames().some(hasDocumentEdit), {
          message: "Typing produced a held document edit",
        })
        .toBe(true);
      await expectStored(artifactId, original.markdown, "Neither held edit is visible to Dispatch");

      const [firstWire, secondWire] = moveFirst ? [moverWire, typistWire] : [typistWire, moverWire];
      const [firstAuthor, secondAuthor] = moveFirst ? ["Mover", "Typist"] : ["Typist", "Mover"];
      const firstEdits = await releaseEdits(firstWire, firstAuthor);
      await expect
        .poll(() => firstEdits.map((frame) => firstWire.receipt(frame)?.status), {
          message: `Dispatch acknowledges ${firstAuthor}'s writes before the other page sends`,
        })
        .toEqual(firstEdits.map(() => 1));
      await expectStored(
        artifactId,
        moveFirst ? moved.markdown : typed.markdown,
        "Dispatch reads the first edit alone"
      );
      const firstAlone = moveFirst
        ? [
            [kiteId, "The kite flew"],
            [stoneId, "A stone sinks."],
          ]
        : [
            [stoneId, "A stone sinks."],
            [kiteId, "The kite flew by"],
          ];
      expect(await durableParagraphs(artifactId), "PostgreSQL holds the first edit alone").toEqual(
        firstAlone
      );

      let secondEdits: readonly DocumentFrame[] = [];
      const secondAnswers = () => secondEdits.map((frame) => secondWire.receipt(frame)?.status);
      const gate = await holdDocumentLock(artifactId, Date.now() + 30_000);
      try {
        secondEdits = await releaseEdits(secondWire, secondAuthor);
        const whileHeld = await receivedWhileHeld(
          artifactId,
          1,
          { message: `${secondAuthor}'s edit waits for the document append lock`, timeout: 10_000 },
          secondAnswers
        );
        expect(
          whileHeld,
          `Dispatch answers none of ${secondAuthor}'s writes before it saves them`
        ).toEqual(secondEdits.map(() => undefined));
        expect(
          await durableParagraphs(artifactId),
          "PostgreSQL still holds the first edit alone while the lock is held"
        ).toEqual(firstAlone);
        await gate.commit();
      } finally {
        await gate.close();
      }
      await expect
        .poll(secondAnswers, {
          message: `Dispatch acknowledges ${secondAuthor}'s writes after the lock is released`,
        })
        .toEqual(secondEdits.map(() => 1));
      expect(
        await durableParagraphs(artifactId),
        "PostgreSQL holds the word once in the moved paragraph when Dispatch answers the second edit"
      ).toEqual([
        [kiteId, "The kite flew by"],
        [stoneId, "A stone sinks."],
      ]);
      await Promise.all([moverWire.releaseServerFrames(), typistWire.releaseServerFrames()]);

      await expectRows(mover, merged.paragraphs, movedIds, "Mover sees the word once after sync");
      await expectRows(typist, merged.paragraphs, movedIds, "Typist sees the word once after sync");
      await expectStored(artifactId, merged.markdown, "Dispatch reads the crossed edits together");
      const moveRecord = await expectMarkedMove(moverWire, artifactId, "The mover's outline move");
      expect(typistWire.clientFrames().filter(isMoveRecord), "Typing sends no move record").toEqual(
        []
      );

      await Promise.all([mover.reload(), typist.reload()]);
      await Promise.all([ready(mover), ready(typist)]);
      await expectRows(mover, merged.paragraphs, movedIds, "Mover reloads before Undo");
      await expectRows(typist, merged.paragraphs, movedIds, "Typist reloads before Undo");

      if (moveFirst) {
        const beforeUndo = lastFrameIndex(moverWire);
        await documentEditor(mover).focus();
        await mover.keyboard.press(undoKey);
        await expectRows(mover, typed.paragraphs, originalIds, "Mover's Undo restores the order");
        await expectRows(
          typist,
          typed.paragraphs,
          originalIds,
          "Mover's Undo keeps the typed word"
        );
        await expectStored(
          artifactId,
          typed.markdown,
          "The move Undo is stored with the typing intact"
        );
        const undoRecord = await expectMarkedMove(
          moverWire,
          artifactId,
          "The mover's Undo of its move",
          beforeUndo
        );
        expect(
          undoRecord.socket,
          "The Undo's record goes on the socket opened after the reload"
        ).toBeGreaterThan(moveRecord.socket);
        await documentEditor(typist).focus();
        await typist.keyboard.press(undoKey);
      } else {
        await documentEditor(typist).focus();
        await typist.keyboard.press(undoKey);
        await expectRows(typist, moved.paragraphs, movedIds, "Typist's Undo removes the word");
        await expectRows(mover, moved.paragraphs, movedIds, "Typist's Undo keeps the moved order");
        await expectStored(
          artifactId,
          moved.markdown,
          "The typing Undo is stored with the move intact"
        );
        const beforeUndo = lastFrameIndex(moverWire);
        await documentEditor(mover).focus();
        await mover.keyboard.press(undoKey);
        const undoRecord = await expectMarkedMove(
          moverWire,
          artifactId,
          "The mover's Undo of its move",
          beforeUndo
        );
        expect(
          undoRecord.socket,
          "The Undo's record goes on the socket opened after the reload"
        ).toBeGreaterThan(moveRecord.socket);
      }

      await expectRows(mover, original.paragraphs, originalIds, "Mover sees both Undos");
      await expectRows(typist, original.paragraphs, originalIds, "Typist sees both Undos");
      await expectStored(
        artifactId,
        original.markdown,
        "Dispatch stores the seed again after both Undos"
      );
      await Promise.all([mover.reload(), typist.reload()]);
      await Promise.all([ready(mover), ready(typist)]);
      await expectRows(mover, original.paragraphs, originalIds, "Mover reloads after both Undos");
      await expectRows(typist, original.paragraphs, originalIds, "Typist reloads after both Undos");
      expect(
        typistWire.clientFrames().filter(isMoveRecord),
        "The typist's typing and its Undo send no move record"
      ).toEqual([]);
    } finally {
      await bob.close();
    }
  });
}

// SLOW(>=2s): each writer saves an independent text update, then one writer reloads and uses two Undo steps.
test("reloaded document Undo keeps the other writer's text and unwinds the two own edits separately", async ({
  browser,
  page: writer,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Oaks stand\n\nReeds sway\n",
    title: "Two authors' Undo",
  });
  const id = issue.primary_artifact_id;
  const url = `/issues/${issue.key}/spec`;
  const ids = [await blockId(id, "Oaks stand"), await blockId(id, "Reeds sway")];
  await signIn(writer.context(), "alice");
  const bob = await asUser(browser, "bob");
  try {
    const peer = await bob.newPage();
    await Promise.all([writer.goto(url), peer.goto(url)]);
    await Promise.all([ready(writer), ready(peer)]);
    await placeCaret(peer, "after", "Reeds sway");
    await peer.keyboard.insertText(" by the bank");
    await expectRows(
      writer,
      ["Oaks stand", "Reeds sway by the bank"],
      ids,
      "The other writer's edit arrived"
    );
    await placeCaret(writer, "after", "Reeds sway by the bank");
    await writer.keyboard.insertText(" at noon");
    await expectStored(
      id,
      "Oaks stand\n\nReeds sway by the bank at noon\n",
      "Dispatch stored the first edit"
    );
    await wait(1_000);
    await placeCaret(writer, "after", "Oaks stand");
    await writer.keyboard.insertText(" tall");
    await expectStored(
      id,
      "Oaks stand tall\n\nReeds sway by the bank at noon\n",
      "Dispatch stored both own edits"
    );
    await writer.reload();
    await ready(writer);
    await expectRows(
      writer,
      ["Oaks stand tall", "Reeds sway by the bank at noon"],
      ids,
      "The writer reloaded both saved edits"
    );
    await placeCaret(writer, "after", "Oaks stand tall");
    await writer.keyboard.press("ControlOrMeta+z");
    await expectStored(
      id,
      "Oaks stand\n\nReeds sway by the bank at noon\n",
      "Undo after reload reverses only the latest own edit"
    );
    await writer.keyboard.press("ControlOrMeta+z");
    await expectStored(
      id,
      "Oaks stand\n\nReeds sway by the bank\n",
      "The second Undo leaves the other writer's text"
    );
    await expectRows(
      peer,
      ["Oaks stand", "Reeds sway by the bank"],
      ids,
      "The peer sees only the two own edits undone"
    );
    await writer.reload();
    await ready(writer);
    await expectRows(
      writer,
      ["Oaks stand", "Reeds sway by the bank"],
      ids,
      "A second reload keeps both completed Undo steps"
    );
  } finally {
    await bob.close();
  }
});
