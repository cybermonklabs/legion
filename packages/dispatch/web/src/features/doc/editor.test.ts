import { beforeAll, expect, test } from "bun:test";
import { bindRemoteMarks } from "@legion/proof-editor/roots";
import { TextSelection, Y } from "@legion/proof-editor/testing";
import { settled } from "@legion/test-fixtures/wait";
import { within } from "@testing-library/react";
import { artifactVersionUrl } from "../artifacts/version-address";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { createEditor, type EditorHandle, type StoredMark } from "./editor";
import { compiledBlockSchema } from "./schema";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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

test("bindRemoteMarks keeps an accepted suggestion's text when its projection arrives in the same update", async () => {
  const { browser, server } = linkedDocs();
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: browser,
  });
  let unbind = () => {};
  try {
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

test("a document keeps an inline HTML comment byte for byte when another block is edited", async () => {
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: new Y.Doc(),
  });
  try {
    handle.setMarkdown("Held <!-- legion: keep me --> here.\n\nThe second block.\n");
    const { state } = handle.view;
    handle.view.dispatch(state.tr.insertText(" today", state.doc.content.size - 2));

    expect(handle.getMarkdown()).toBe(
      "Held <!-- legion: keep me --> here.\n\nThe second block today.\n"
    );
  } finally {
    await handle.destroy();
    root.remove();
  }
});

const STORED_FILE_ID = "3f0c6f3e-6f0a-4f43-9d7c-0d5c6f1c2b7a";

const OLD_ADDRESSES = [
  "![by slug](/api/v1/issues/CORE-1/artifacts/shot-png/versions/1)",
  `![by id](/api/v2/artifacts/${STORED_FILE_ID}/versions/2)`,
  "[the page](/api/v1/issues/CORE-1/artifacts/shot-png/versions/1)",
  `[the bytes](/api/v2/artifacts/${STORED_FILE_ID}/versions/2?download=true)`,
  "[![in a link](https://ci.example.test/run.png)](/api/v1/projects/CORE/artifacts/log/versions/4)",
  "`/api/v1/issues/CORE-1/artifacts/shot-png/versions/1`",
];

const OLD_ADDRESS_DOCUMENT = `${OLD_ADDRESSES.join(" ")} end\n`;

async function withOldAddresses(use: (handle: EditorHandle) => void): Promise<void> {
  const root = document.body.appendChild(document.createElement("div"));
  const handle = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: (_route, onPicture) => {
      onPicture(artifactVersionUrl("artifact-shot", 1));
      return () => {};
    },
    user: { color: "#f59e0b", name: "alice" },
    ydoc: new Y.Doc(),
  });
  try {
    handle.setMarkdown(OLD_ADDRESS_DOCUMENT);
    use(handle);
  } finally {
    await handle.destroy();
    root.remove();
  }
}

test("a document draws a picture and a link at an old file address by the page's own address", async () => {
  await withOldAddresses(({ view }) => {
    const drawn = within(view.dom);
    const bySlug = drawn.getByAltText("by slug");
    expect(bySlug).toHaveAttribute("src", artifactVersionUrl("artifact-shot", 1));
    expect(bySlug.parentElement).toHaveAttribute(
      "data-dispatch-doc-picture",
      "dispatch://CORE-1/artifact/shot-png@v1"
    );
    expect(drawn.getByAltText("by id")).toHaveAttribute(
      "src",
      artifactVersionUrl(STORED_FILE_ID, 2)
    );
    for (const [words, href] of [
      [drawn.getByText("the page"), "/issues/CORE-1/artifacts/shot-png?v=1"],
      [drawn.getByText("the bytes"), artifactVersionUrl(STORED_FILE_ID, 2, { download: true })],
      [drawn.getByAltText("in a link"), "/projects/CORE/documents/log?version=4"],
    ] as const) {
      expect(words.closest("a")).toHaveAttribute("href", href);
    }
    expect(view.dom.querySelector("code")?.textContent).toBe(
      "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
    );
  });
});

test("an edit beside a picture and a link at an old file address leaves both addresses as stored", async () => {
  await withOldAddresses((handle) => {
    const { state } = handle.view;
    handle.view.dispatch(state.tr.insertText("Now ", 1));
    handle.view.dispatch(
      handle.view.state.tr.insertText(" today", handle.view.state.doc.content.size - 1)
    );
    expect(handle.getMarkdown()).toBe(`Now ${OLD_ADDRESSES.join(" ")} end today\n`);
  });
});

test("a copy of a picture and a link at an old file address pastes the addresses as stored", async () => {
  await withOldAddresses((handle) => {
    const { view } = handle;
    const all = TextSelection.create(view.state.doc, 1, view.state.doc.content.size - 1);
    const { dom } = view.serializeForClipboard(all.content());
    view.dispatch(view.state.tr.setSelection(all));
    view.pasteHTML(dom.innerHTML);
    const addresses = (markdown: string) => markdown.match(/\/api\/v[^)\s`]+/gu);
    expect(addresses(handle.getMarkdown())).toEqual(addresses(OLD_ADDRESS_DOCUMENT));
  });
});

test("a download link copied out of a comment pastes its address as stored", async () => {
  const stored = "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1?download=true";
  const drawn = `${window.location.origin}/issues/CORE-1/artifacts/shot-png?v=1`;
  await withOldAddresses((handle) => {
    const { view } = handle;
    const all = TextSelection.create(view.state.doc, 1, view.state.doc.content.size - 1);
    view.dispatch(view.state.tr.setSelection(all));
    view.pasteHTML(`<p>see <a href="${drawn}" data-dispatch-href="${stored}">the file</a> end</p>`);
    expect(handle.getMarkdown()).toBe(`see [the file](${stored}) end\n`);
  });
});
