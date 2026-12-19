import { beforeAll, expect, test } from "bun:test";
import { bindRemoteMarks } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/testing";
import { settled } from "@legion/test-fixtures/wait";
import { within } from "@testing-library/react";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { createEditor, type StoredMark } from "./editor";
import { compiledBlockSchema } from "./schema";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// Two documents relaying every update to each other, as the room relays one browser's.
function linkedDocs(): { browser: Y.Doc; server: Y.Doc } {
  const browser = new Y.Doc();
  const server = new Y.Doc();
  for (const [from, to] of [
    [server, browser],
    [browser, server],
  ] as const) {
    from.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== "relay") {
        Y.applyUpdate(to, update, "relay");
      }
    });
  }
  return { browser, server };
}

function replaceSuggestion(status: "pending" | "accepted"): StoredMark {
  return {
    by: "human:bob",
    content: "red",
    createdAt: "2026-09-24T00:00:00.000Z",
    kind: "replace",
    quote: "brown",
    status,
  };
}

// A server write that accepts a suggestion can reach the browser as one update: the text change
// and the marks map entry that closes the suggestion together. The editor must end on the
// accepted text, and must not write the replaced text back to the server.
test("bindRemoteMarks keeps an accepted suggestion's text when its projection arrives in the same update", async () => {
  const { browser, server } = linkedDocs();
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    // This row reads the marks binding, never the document's decision blocks.
    onAskBlockHosts: () => {},
    // No picture in this row's document, so nothing ever asks for a latest version.
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: browser,
  });
  let unbind = () => {};
  try {
    // The document holds a pending suggestion anchored on "brown", as the server leaves it.
    handle.setMarkdown("The quick brown fox");
    handle.applyRemoteMarks({ "suggestion-1": replaceSuggestion("pending") });
    server.getMap("marks").set("suggestion-1", replaceSuggestion("pending"));
    unbind = bindRemoteMarks(browser, handle);
    const text = (server.getXmlFragment("prosemirror").get(0) as Y.XmlElement).get(0) as Y.XmlText;
    const delta = text.toDelta() as { attributes?: Record<string, unknown>; insert: string }[];
    const anchor = Object.keys(delta.find((op) => op.insert === "brown")?.attributes ?? {});
    expect(anchor).not.toHaveLength(0);

    server.transact(() => {
      text.delete("The quick ".length, "brown".length);
      text.insert(
        "The quick ".length,
        "red",
        Object.fromEntries(anchor.map((attribute) => [attribute, null]))
      );
      server.getMap("marks").set("suggestion-1", replaceSuggestion("accepted"));
    });

    expect(handle.view.state.doc.textContent).toBe("The quick red fox");
    expect(text.toString()).toBe("The quick red fox");
  } finally {
    unbind();
    await handle.destroy();
    root.remove();
  }
});

// `createEditor` installs Dispatch's typed-block node views in `beforeBuild` rather than after the
// build resolves, so no second `view.setProps({ nodeViews })` forces ProseMirror to destroy and
// redraw the whole document once the batches have finished.
test("an editor built through createEditor still holds the element its first batch drew for a block", async () => {
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  const blocks = Array.from({ length: 16 }, (_, index) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", `block-${index}`);
    const text = new Y.XmlText();
    text.insert(0, `Paragraph ${index}`);
    paragraph.insert(0, [text]);
    return paragraph;
  });
  fragment.insert(0, blocks);

  const root = document.body.appendChild(document.createElement("div"));
  const firstBatch = Promise.withResolvers<void>();
  const lastBatches = Promise.withResolvers<void>();
  let firstBatchElement: Element | null = null;
  let batches = 0;
  let resolved = false;
  const building = createEditor(root, {
    awareness: null,
    betweenBatches: async (batchesDone) => {
      if (batchesDone === 1) {
        firstBatch.resolve();
        await lastBatches.promise;
      }
    },
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    onBatch: () => () => {
      batches += 1;
      if (firstBatchElement === null) {
        firstBatchElement = root.querySelector('[data-block-id="block-0"]');
      }
    },
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc,
  }).then((handle) => {
    resolved = true;
    return handle;
  });
  const tearDown = async (): Promise<void> => {
    lastBatches.resolve();
    try {
      const handle = await settled("createEditor's build, for its teardown", building);
      await settled("the editor's teardown", handle.destroy());
    } finally {
      root.remove();
    }
  };
  try {
    // The build's own end races the first batch, so a build that rejects, or resolves with no
    // pause after its first batch, ends this wait rather than leaving it on `firstBatch`.
    const reached = await settled(
      "the first batch of createEditor's build, or the build's end",
      Promise.race([
        firstBatch.promise.then(() => "first batch" as const),
        building.then(() => "built" as const),
      ])
    );
    if (reached === "built") {
      throw new Error("createEditor's build resolved before it paused after its first batch");
    }
    expect(batches).toBe(1);
    expect(resolved).toBe(false);
    const textbox = within(root).getByRole("textbox", { name: "Document editor" });
    expect(textbox).toBeVisible();
    expect(textbox).toHaveAttribute("aria-multiline", "true");
    expect(root).toHaveAttribute("data-write-path", "live");
    expect(firstBatchElement).not.toBeNull();
    expect(textbox.contains(firstBatchElement)).toBe(true);

    lastBatches.resolve();
    const handle = await settled("createEditor's build after its first batch", building);
    expect(batches).toBeGreaterThan(1);
    expect(firstBatchElement).not.toBeNull();
    expect(handle.view.dom).toBe(textbox);
    expect(handle.view.dom.contains(firstBatchElement)).toBe(true);
    expect(handle.view.dom.querySelector('[data-block-id="block-0"]')).toBe(firstBatchElement);
  } catch (rowError) {
    // A teardown that fails too keeps the row's own failure first, as `ownDatabase` does
    // (`@legion/test-fixtures/postgres`). A build that rejected fails both with one error.
    try {
      await tearDown();
    } catch (teardownError) {
      if (teardownError !== rowError) {
        throw new AggregateError(
          [
            rowError,
            new Error("Tearing down the editor failed after the row failed", {
              cause: teardownError,
            }),
          ],
          "Failed to tear down the editor after the row failed",
          { cause: rowError }
        );
      }
    }
    throw rowError;
  }
  await tearDown();
});

// A document is not a body: the raw-HTML policy is a parse option its body renderers pass and
// the document path does not, so an HTML comment in a document is a node of it and is written
// back exactly as its author typed it. A document that lost one on every save would lose
// what it holds for a reader who never sees it.
test("a document keeps an inline HTML comment byte for byte when another block is edited", async () => {
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    // This row reads what a save writes back, never the document's decision blocks.
    onAskBlockHosts: () => {},
    // No picture in this row's document, so nothing ever asks for a latest version.
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: new Y.Doc(),
  });
  try {
    handle.setMarkdown("Held <!-- legion: keep me --> here.\n\nThe second block.\n");
    const { state } = handle.view;
    // The edit is elsewhere: the last word of the other block.
    handle.view.dispatch(state.tr.insertText(" today", state.doc.content.size - 2));

    expect(handle.getMarkdown()).toBe(
      "Held <!-- legion: keep me --> here.\n\nThe second block today.\n"
    );
  } finally {
    await handle.destroy();
    root.remove();
  }
});
