/** @stack real captures the mounted editor's own document-socket updates, against the real server
 *  that stores each one, for the Go replay of every frame through the page-update check. */
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { Y } from "@legion/proof-editor/sync-wire";
import { createProject } from "./api";
import { servedStagedCreatableSince } from "./block-schema";
import type { DocumentFrame } from "./document-frames";
import { documentTransport } from "./document-transport";
import {
  barAction,
  composer,
  connectedDot,
  documentEditor,
  installEditorHandles,
  mountedEditorHandle,
  paste,
  placeCaret,
  selectEditorText,
  selectTextIn,
} from "./editor";
import { editorFrameRecorder } from "./editor-frame-trace";
import { expect, test } from "./test";
import { editorCreates, kindIssue, kinds, PASTED } from "./typed-kinds";

/** The directory the traces go to: packages/envoy/internal/dispatch/docs/testdata/editor-frames
 *  of the checkout whose server is captured. Unset, the row is skipped. */
const directory = process.env.DISPATCH_CAPTURE_EDITOR_FRAMES;

/** The selection bar's comment mark as a Yjs format key: y-prosemirror writes a mark that may
 *  overlap itself under its name and a hash of its attributes (`marksToAttributes`). */
const COMMENT_FORMAT = /^proofComment(?:--[a-zA-Z0-9+/=]{8})?$/u;

/** Each ContentFormat item `frames` insert that sets a comment mark. */
function commentFormats(frames: readonly DocumentFrame[]): Y.Item[] {
  return frames.flatMap((frame) =>
    frame.update === undefined
      ? []
      : Y.decodeUpdate(frame.update).structs.filter(
          (struct): struct is Y.Item =>
            struct instanceof Y.Item &&
            struct.content instanceof Y.ContentFormat &&
            COMMENT_FORMAT.test(struct.content.key) &&
            struct.content.value !== null
        )
  );
}

// SLOW(>=2s): nine fresh documents through the real editor, each sequence waiting for the
// server's acknowledgement of every frame it sent.
test("the mounted editor's update frames for each typed kind and plain blocks", async ({
  page,
}, testInfo) => {
  test.skip(!directory, "DISPATCH_CAPTURE_EDITOR_FRAMES names no trace directory");
  if (!directory) return;
  // Nine documents, each opened, edited through ten sequences and acknowledged frame by frame:
  // about twenty seconds each on an unloaded runner, so four minutes leaves room for a slow one.
  test.setTimeout(240_000);
  // `typed-kinds.ts` fails at import for a kind the manifest reads with no corpus seed, so every
  // kind below has its document.
  const health = await page.request.get("/healthz");
  expect(health.ok(), "GET /healthz answered").toBe(true);
  const { commit } = (await health.json()) as { commit: unknown };
  expect(commit, "the serving binary names the commit it was built from").toMatch(
    /^[0-9a-f]{40}$/u
  );
  if (typeof commit !== "string") return;
  // The editor's undo history groups steps by the page's clock; each sequence moves it a second
  // on, so an undo takes back that sequence's edit alone.
  await page.clock.install();
  await installEditorHandles(page);
  const transport = await documentTransport(page);
  await createProject({ key: "FRAMES", name: "Editor frames" });
  await mkdir(directory, { recursive: true });

  for (const kind of kinds) {
    // The store creates a kind this build does not create yet for the seed's write alone, and
    // the shipped schema is back before the page opens (`kindIssue`).
    const issue = await kindIssue(
      kind,
      { project: "FRAMES", title: `Frames of ${kind}` },
      (since) => expect.poll(servedStagedCreatableSince).toBe(since)
    );
    const artifactId = issue.primary_artifact_id;
    const body = `Edit the ${kind} body.`;
    const editor = documentEditor(page);
    const recorder = editorFrameRecorder(transport, artifactId);
    await recorder.open();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(editor).toContainText(body);
    await expect(connectedDot(page)).toHaveText("connected");
    const handle = await mountedEditorHandle(page);

    /** The node type of the block whose id is `id` in the mounted editor, if it holds one. */
    const blockType = (id: string | null) =>
      handle.evaluate((mounted, id) => {
        let found: string | undefined;
        mounted.view.state.doc.descendants((node) => {
          if (node.attrs.blockId === id) found = node.type.name;
        });
        return found;
      }, id);
    const ancestors = await handle.evaluate((mounted, body) => {
      let found: string[] = [];
      mounted.view.state.doc.descendants((node, position) => {
        if (node.type.name !== "paragraph" || node.textContent !== body) return;
        const at = mounted.view.state.doc.resolve(position);
        found = Array.from({ length: at.depth + 1 }, (_, depth) => at.node(depth).type.name);
      });
      return found;
    }, body);
    expect(ancestors, `the editor holds ${body}`).not.toEqual([]);
    if (kind === "plain") expect(ancestors).toEqual(["doc"]);
    else expect(ancestors).toContain(kind);
    if (kind === "reading") expect(ancestors).toContain("decision");

    const capture = async (name: string, act: () => Promise<void>) => {
      await page.clock.fastForward(1_000);
      return recorder.capture(name, act);
    };

    await capture("type", async () => {
      await placeCaret(page, "after", body);
      await page.keyboard.type(" Typed words.");
      await expect(editor).toContainText(`${body} Typed words.`);
    });
    await capture("paste", async () => {
      await placeCaret(page, "after", "Typed words.");
      await paste(page, PASTED);
      await expect(editor).toContainText("A second pasted paragraph.");
      await expect(editor.locator("strong", { hasText: "bold" })).toHaveCount(1);
    });

    // The selection bar's Comment writes a provisional comment mark, and the composer's Escape
    // removes it: both are ContentFormat changes the page sends of its own, not pasted ones.
    const marked = commentFormats(
      await capture("mark", async () => {
        await selectEditorText(page, `Edit the ${kind} body`);
        await barAction(page, "Comment");
        await expect(composer(page)).toBeVisible();
        await expect(editor.locator('span[data-proof="comment"]').first()).toBeVisible();
      })
    );
    expect(marked.length, "the Comment action sent a comment mark's format").toBeGreaterThan(0);
    const unmarked = await capture("unmark", async () => {
      await page.keyboard.press("Escape");
      await expect(composer(page)).toBeHidden();
      await expect(editor.locator('span[data-proof="comment"]')).toHaveCount(0);
    });
    // Yjs removes a format either by deleting the item that set it or by inserting a closing
    // item of the same key whose value is null.
    // The null formats `unmarked` inserts, by key, read once for every format the mark set.
    const closedKeys = new Set(
      unmarked.flatMap((frame) =>
        frame.update === undefined
          ? []
          : Y.decodeUpdate(frame.update)
              .structs.filter(
                (struct): struct is Y.Item =>
                  struct instanceof Y.Item &&
                  struct.content instanceof Y.ContentFormat &&
                  struct.content.value === null
              )
              .map((struct) => (struct.content as Y.ContentFormat).key)
      )
    );
    for (const format of marked) {
      const key = (format.content as Y.ContentFormat).key;
      expect(
        closedKeys.has(key) ||
          unmarked.some((frame) =>
            frame.deletes.some(
              (range) =>
                range.client === format.id.client &&
                range.from <= format.id.clock &&
                format.id.clock < range.to
            )
          ),
        `the composer's Escape sent the removal of ${key}`
      ).toBe(true);
    }

    let paragraphId: string | null = null;
    await capture("insert-paragraph", async () => {
      await placeCaret(page, "after", "A second pasted paragraph.");
      await page.keyboard.press("Enter");
      await page.keyboard.type("Inserted paragraph.");
      await expect(editor).toContainText("Inserted paragraph.");
      paragraphId = await handle.evaluate((mounted) => mounted.blockIdAtSelection());
      expect(await blockType(paragraphId)).toBe("paragraph");
    });
    await capture("delete-paragraph", async () => {
      await selectTextIn(page, editor, "Inserted paragraph.");
      await page.keyboard.press("Backspace");
      await page.keyboard.press("Backspace");
      await expect.poll(() => blockType(paragraphId)).toBeUndefined();
    });
    await capture("undo-paragraph", async () => {
      await page.keyboard.press("ControlOrMeta+z");
      await expect.poll(() => blockType(paragraphId)).toBe("paragraph");
    });

    // No menu offers a typed block, so the block is inserted by the mounted editor's own
    // retype command, which keeps the paragraph's id on the block it becomes. A kind this build
    // does not create has no such command: the editor refuses to create it.
    if (editorCreates(kind) && kind !== "plain") {
      let blockId: string | null = null;
      await capture("insert-block", async () => {
        await placeCaret(page, "after", "Insertion slot.");
        blockId = await handle.evaluate((mounted) => mounted.blockIdAtSelection());
        const retyped = await handle.evaluate(
          (mounted, { id, kind }) => id !== null && mounted.retypeBlock(id, kind),
          { id: blockId, kind }
        );
        expect(retyped, `retypeBlock(${kind}) ran`).toBe(true);
        expect(await blockType(blockId)).toBe(kind);
      });
      await capture("delete-block", async () => {
        await selectTextIn(page, editor, "Before insertion.Insertion slot.After insertion.");
        await page.keyboard.press("Backspace");
        await expect.poll(() => blockType(blockId)).toBeUndefined();
      });
      await capture("undo-block", async () => {
        await page.keyboard.press("ControlOrMeta+z");
        await expect.poll(() => blockType(blockId)).toBe(kind);
      });
    }

    const trace = await recorder.trace(kind, commit);
    await writeFile(join(directory, `${kind}.trace`), trace);
    await writeFile(testInfo.outputPath(`${kind}.trace`), trace);
    const sent = trace.split("\n").filter((line) => line.startsWith("sent update ")).length;
    testInfo.annotations.push({
      description: `${kind}: ${sent} Update frames the page sent, to a server built at ${commit}`,
      type: "capture",
    });
    await handle.dispose();
  }
});
