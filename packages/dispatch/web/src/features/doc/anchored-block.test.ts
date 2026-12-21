import { beforeAll, expect, spyOn, test } from "bun:test";
import { type AnchoredBlockHost, createAnchoredBlockViews } from "@legion/proof-editor";
import {
  type EditorView,
  type NodeView,
  type ProseMirrorNode,
  Schema,
  Y,
} from "@legion/proof-editor/testing";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import { createElement } from "react";
import { MemoryRouter } from "react-router-dom";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import {
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { AddOnWorker } from "../refs/painted-holders-fixture";
import { installTypedBlocks } from "./ask-block";
import { createEditor, type EditorHandle } from "./editor";
import { ProofDocument, type ProofDocumentProps } from "./ProofDocument";
import { DocumentRuntime } from "./runtime";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The plain blocks of a document, drawn the way the Proof schema draws them: each stamps its own
 *  `data-block-id`, which is what the node view below has to reproduce. */
const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: {
      attrs: { blockId: { default: null } },
      content: "inline*",
      group: "block",
      toDOM: (node) => ["p", { "data-block-id": node.attrs.blockId }, 0],
    },
    heading: {
      attrs: { blockId: { default: null }, level: { default: 1 } },
      content: "inline*",
      group: "block",
      toDOM: (node) => [`h${node.attrs.level}`, { "data-block-id": node.attrs.blockId }, 0],
    },
    text: { group: "inline" },
  },
});

function paragraph(blockId: string, text: string): ProseMirrorNode {
  return schema.node("paragraph", { blockId }, [schema.text(text)]);
}

/** Installs the typed blocks on a stand-in for the editor's view - the one seam `installTypedBlocks`
 *  needs - and answers the node views it registered and the host slots it published. */
function install(anchoredBlockId: string | undefined) {
  const dom = document.createElement("div");
  const props: { nodeViews?: Record<string, (node: ProseMirrorNode) => NodeView> } = {};
  const hosts: (AnchoredBlockHost | undefined)[] = [];
  // A stand-in for the editor's view: `installTypedBlocks` reads its DOM, its props and its
  // schema, and writes its props back. It holds no plugins, so a prop is read from its own props
  // alone. Nothing of ProseMirror's own behaviour is under test here.
  const view = {
    dom,
    props,
    setProps: (next: Record<string, unknown>) => Object.assign(props, next),
    someProp: <T>(name: "nodeViews", read: (value: NonNullable<typeof props.nodeViews>) => T) =>
      props[name] === undefined ? undefined : read(props[name]),
    state: { schema },
  } as unknown as EditorView;
  installTypedBlocks(
    view,
    { types: [], version: 1 },
    () => {},
    () => () => {},
    anchoredBlockId === undefined
      ? undefined
      : { blockId: anchoredBlockId, onHostChange: (host) => hosts.push(host) }
  );
  return { hosts, nodeViews: props.nodeViews ?? {} };
}

test("no anchored block leaves every plain block without a node view of its own", () => {
  const { nodeViews } = install(undefined);
  expect(Object.keys(nodeViews).sort()).toEqual(["ask", "image"]);
});

test("the anchored block's node view draws the block and a slot a thread portals into", () => {
  const { hosts, nodeViews } = install("b-2");
  // Every plain block type of the schema takes the view; `doc` and `text` are no blocks of a
  // document.
  expect(Object.keys(nodeViews).sort()).toEqual(["ask", "heading", "image", "paragraph"]);
  const construct = nodeViews.paragraph;
  if (construct === undefined) throw new Error("no paragraph node view was installed");

  // A block that is not the anchored one is drawn by its own spec and nothing else.
  const other = construct(paragraph("b-1", "Before"));
  expect(other.dom.nodeName).toBe("P");
  expect((other.dom as HTMLElement).getAttribute("data-block-id")).toBe("b-1");
  expect(hosts).toEqual([]);

  const anchored = construct(paragraph("b-2", "The anchored words"));
  const frame = anchored.dom as HTMLElement;
  expect(frame.dataset.dispatchThreadAnchor).toBe("b-2");
  // The block itself is still drawn by its own spec, with its id, and the slot follows it.
  const block = frame.firstElementChild;
  expect(block?.nodeName).toBe("P");
  expect(block?.getAttribute("data-block-id")).toBe("b-2");
  expect(anchored.contentDOM).toBe(block as HTMLElement);
  const slot = frame.lastElementChild as HTMLElement;
  expect(slot.dataset.dispatchThreadSlot).toBe("b-2");
  expect(slot.getAttribute("contenteditable")).toBe("false");
  expect(hosts).toEqual([{ blockId: "b-2", key: expect.any(Number), slot }]);

  // ProseMirror never reads the slot back as an edit, and the composer's keystrokes stay in it.
  const inSlot = document.createElement("textarea");
  slot.append(inSlot);
  expect(anchored.ignoreMutation?.({ target: inSlot, type: "childList" } as never)).toBe(true);
  expect(anchored.ignoreMutation?.({ target: block as Node, type: "childList" } as never)).toBe(
    false
  );
  expect(anchored.stopEvent?.({ target: inSlot } as never)).toBe(true);
  expect(anchored.stopEvent?.({ target: block as Node } as never)).toBe(false);

  // The block's own text changing keeps the slot, and the portal in it, mounted.
  expect(
    anchored.update?.(paragraph("b-2", "The anchored words, reworded"), [], null as never)
  ).toBe(true);
  // A changed id is another block, which ProseMirror redraws.
  expect(anchored.update?.(paragraph("b-3", "Elsewhere"), [], null as never)).toBe(false);

  anchored.destroy?.();
  expect(hosts.at(-1)).toBeUndefined();
});

test("attributes on a wrapper strictly between an anchored block's root and content hole are not ignored", () => {
  const nestedSchema = new Schema({
    nodes: {
      doc: { content: "block+" },
      paragraph: {
        attrs: { blockId: { default: null } },
        content: "inline*",
        group: "block",
        toDOM: (node) => ["div", { "data-block-id": node.attrs.blockId }, ["p", 0]],
      },
      text: { group: "inline" },
    },
  });
  const dom = document.createElement("div");
  const dummyView = { dom, isDestroyed: false, setProps() {} } as unknown as EditorView;
  const { nodeView } = createAnchoredBlockViews(dummyView, {
    blockId: "b-2",
    onHostChange: () => {},
  });
  const view = nodeView(
    nestedSchema.node("paragraph", { blockId: "b-2" }, [nestedSchema.text("Words.")]),
    dummyView,
    () => undefined,
    [],
    null as never
  );
  const wrapper = (view.dom as HTMLElement).firstElementChild;
  const content = view.contentDOM;
  if (wrapper === null || content === undefined) {
    throw new Error("the anchored view has no wrapper or content hole");
  }
  expect(wrapper).not.toBe(view.dom);
  expect(wrapper).not.toBe(content);
  expect(view.dom.contains(wrapper)).toBe(true);
  expect(wrapper.contains(content)).toBe(true);
  expect(view.ignoreMutation?.({ target: wrapper, type: "attributes" } as never)).toBe(false);
  view.destroy?.();
});

for (const next of ["b-2", undefined] as const) {
  test(`ProofDocument keeps its live editor when the anchored block changes to ${next ?? "no block"}`, async () => {
    answerRequests(...documentSurfaceHandlers());
    const readText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "First block\n\nSecond block",
      token: "sha256:anchored",
      unsettled: true,
      version: null,
    });
    const fake = fakeDocumentRuntime();
    const editors: EditorHandle[] = [];
    const runtime = {
      ...fake.runtime,
      createEditor: async (...args: Parameters<typeof createEditor>) => {
        const editor = await createEditor(...args);
        editors.push(editor);
        return editor;
      },
    };
    const client = createQueryClient();
    const thread = createElement("textarea", {
      "aria-label": "Reply",
      defaultValue: "Unsent reply",
    });
    const draw = (blockId: string | undefined) =>
      createElement(
        MemoryRouter,
        null,
        createElement(
          QueryClientProvider,
          { client },
          createElement(
            DocumentRuntime.Provider,
            { value: runtime },
            createElement(
              MarginProvider,
              null,
              createElement(ProofDocument, {
                anchoredThread:
                  blockId === undefined ? undefined : { blockId, children: thread, markId: null },
                artifact,
                highlight: undefined,
                isClosed: false,
                onVersionChange: () => {},
                owner: { key: "CORE-1", kind: "issue" },
                showDiff: false,
                surface: "pane",
                user: { event_head: "0", kind: "user", login: "alice" },
              } satisfies ProofDocumentProps)
            )
          )
        )
      );
    const page = render(draw("b-1"));
    try {
      await waitFor(() => expect(fake.connections).toHaveLength(1));
      await act(async () => {
        const fragment = fake.connections[0]?.doc.getXmlFragment("prosemirror");
        if (fragment === undefined) throw new Error("no document connection");
        for (const [index, words] of ["First block", "Second block"].entries()) {
          const block = new Y.XmlElement("paragraph");
          block.setAttribute("blockId", `b-${index + 1}`);
          block.insert(0, [new Y.XmlText(words)]);
          fragment.insert(index, [block]);
        }
        fake.sync();
      });
      const reply = await within(page.container).findByRole("textbox", { name: "Reply" });
      await waitFor(() => expect(editors).toHaveLength(1));
      const editor = editors[0];
      if (editor === undefined) throw new Error("no editor");
      const view = editor.view;
      const slot = reply.parentElement;
      expect(slot?.previousElementSibling?.getAttribute("data-block-id")).toBe("b-1");

      page.rerender(draw(next));

      expect(view.isDestroyed).toBe(false);
      expect(fake.connections).toHaveLength(1);
      expect(fake.connections[0]?.destroyed).toBe(false);
      expect(editors).toHaveLength(1);
      expect(editor.view).toBe(view);
      if (next === undefined) {
        expect(page.container.querySelector("[data-dispatch-thread-slot]")).toBeNull();
        expect(within(page.container).queryByRole("textbox", { name: "Reply" })).toBeNull();
      } else {
        expect(within(page.container).getByRole("textbox", { name: "Reply" })).toBe(reply);
        expect(reply.parentElement).toBe(slot);
        expect(slot?.previousElementSibling?.getAttribute("data-block-id")).toBe("b-2");
        expect((reply as HTMLTextAreaElement).value).toBe("Unsent reply");
      }
    } finally {
      await act(async () => page.unmount());
      client.clear();
      readText.mockRestore();
    }
  });
}

// The pane installs the anchored view for every document it draws, and the editor's code blocks
// are drawn by a plugin's view, the Mermaid one, which the anchored view must leave in place.
test("a decision's pane with no anchored thread draws its Mermaid block's diagram", async () => {
  answerRequests(...documentSurfaceHandlers());
  const source = "sequenceDiagram\n  Alice->>Bob: Hi";
  const readText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: `\`\`\`mermaid\n${source}\n\`\`\`\n`,
    token: "sha256:diagram",
    unsettled: true,
    version: null,
  });
  const pageWorker = globalThis.Worker;
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  resetMermaidDiagrams();
  const fake = fakeDocumentRuntime();
  const editors: EditorHandle[] = [];
  const runtime = {
    ...fake.runtime,
    createEditor: async (...args: Parameters<typeof createEditor>) => {
      const editor = await createEditor(...args);
      editors.push(editor);
      return editor;
    },
  };
  const client = createQueryClient();
  const page = render(
    createElement(
      MemoryRouter,
      null,
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          DocumentRuntime.Provider,
          { value: runtime },
          createElement(
            MarginProvider,
            null,
            createElement(ProofDocument, {
              artifact,
              highlight: undefined,
              isClosed: false,
              onVersionChange: () => {},
              owner: { key: "CORE-1", kind: "issue" },
              selectedDecision: { blockId: "ship_it", footer: undefined, threadId: "ask-1" },
              showDiff: false,
              surface: "pane",
              user: { event_head: "0", kind: "user", login: "alice" },
            } satisfies ProofDocumentProps)
          )
        )
      )
    )
  );
  try {
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    await act(async () => {
      const fragment = fake.connections[0]?.doc.getXmlFragment("prosemirror");
      if (fragment === undefined) throw new Error("no document connection");
      const block = new Y.XmlElement("code_block");
      block.setAttribute("blockId", "diagram");
      block.setAttribute("language", "mermaid");
      block.insert(0, [new Y.XmlText(source)]);
      fragment.insert(0, [block]);
      fake.sync();
    });
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.view.dom;
    await waitFor(() =>
      expect(
        root
          ?.querySelector(".proof-mermaid-preview")
          ?.shadowRoot?.querySelector('svg[role="img"][aria-label="Rendered Mermaid diagram"]') ??
          null
      ).not.toBeNull()
    );
  } finally {
    await act(async () => page.unmount());
    client.clear();
    readText.mockRestore();
    resetMermaidDiagrams();
    globalThis.Worker = pageWorker;
  }
});

// The editor's code blocks are drawn by a plugin's view, the Mermaid one, so the block a thread
// is anchored to keeps that view inside the frame that holds the thread's slot.
for (const language of ["", "mermaid"] as const) {
  test(`a pane's thread anchored to a ${language === "" ? "plain" : "Mermaid"} code block stands under its block, drawn by the editor's code-block view`, async () => {
    answerRequests(...documentSurfaceHandlers());
    const source = language === "" ? "const attempts = 3;" : "sequenceDiagram\n  Alice->>Bob: Hi";
    const readText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: `\`\`\`${language}\n${source}\n\`\`\`\n`,
      token: "sha256:code",
      unsettled: true,
      version: null,
    });
    const pageWorker = globalThis.Worker;
    globalThis.Worker = AddOnWorker as unknown as typeof Worker;
    resetMermaidDiagrams();
    const fake = fakeDocumentRuntime();
    const client = createQueryClient();
    const page = render(
      createElement(
        MemoryRouter,
        null,
        createElement(
          QueryClientProvider,
          { client },
          createElement(
            DocumentRuntime.Provider,
            { value: { ...fake.runtime, createEditor } },
            createElement(
              MarginProvider,
              null,
              createElement(ProofDocument, {
                anchoredThread: {
                  blockId: "code",
                  children: createElement("textarea", { "aria-label": "Reply" }),
                  markId: null,
                },
                artifact,
                highlight: undefined,
                isClosed: false,
                onVersionChange: () => {},
                owner: { key: "CORE-1", kind: "issue" },
                showDiff: false,
                surface: "pane",
                user: { event_head: "0", kind: "user", login: "alice" },
              } satisfies ProofDocumentProps)
            )
          )
        )
      )
    );
    try {
      await waitFor(() => expect(fake.connections).toHaveLength(1));
      await act(async () => {
        const fragment = fake.connections[0]?.doc.getXmlFragment("prosemirror");
        if (fragment === undefined) throw new Error("no document connection");
        const block = new Y.XmlElement("code_block");
        block.setAttribute("blockId", "code");
        if (language !== "") block.setAttribute("language", language);
        block.insert(0, [new Y.XmlText(source)]);
        fragment.insert(0, [block]);
        fake.sync();
      });
      const reply = await within(page.container).findByRole("textbox", { name: "Reply" });
      const frame = reply.closest('[data-dispatch-thread-anchor="code"]');
      expect(frame).not.toBeNull();
      expect(
        reply.parentElement?.previousElementSibling?.classList.contains("proof-code-block")
      ).toBe(true);
      if (language === "mermaid") {
        await waitFor(() =>
          expect(
            frame
              ?.querySelector(".proof-mermaid-preview")
              ?.shadowRoot?.querySelector(
                'svg[role="img"][aria-label="Rendered Mermaid diagram"]'
              ) ?? null
          ).not.toBeNull()
        );
      }
    } finally {
      await act(async () => page.unmount());
      client.clear();
      readText.mockRestore();
      resetMermaidDiagrams();
      globalThis.Worker = pageWorker;
    }
  });
}

/** A pane's live document on a real editor over the fake's room, with `thread` anchored in it,
 *  and every editor the pane built. */
function anchoredPane(thread: ProofDocumentProps["anchoredThread"]) {
  answerRequests(...documentSurfaceHandlers());
  const fake = fakeDocumentRuntime();
  const editors: EditorHandle[] = [];
  const runtime = {
    ...fake.runtime,
    createEditor: async (...args: Parameters<typeof createEditor>) => {
      const editor = await createEditor(...args);
      editors.push(editor);
      return editor;
    },
  };
  const client = createQueryClient();
  const page = render(
    createElement(
      MemoryRouter,
      null,
      createElement(
        QueryClientProvider,
        { client },
        createElement(
          DocumentRuntime.Provider,
          { value: runtime },
          createElement(
            MarginProvider,
            null,
            createElement(ProofDocument, {
              anchoredThread: thread,
              artifact,
              highlight: undefined,
              isClosed: false,
              onVersionChange: () => {},
              owner: { key: "CORE-1", kind: "issue" },
              showDiff: false,
              surface: "pane",
              user: { event_head: "0", kind: "user", login: "alice" },
            } satisfies ProofDocumentProps)
          )
        )
      )
    )
  );
  return { client, editors, fake, page };
}

// The thread's words are the reader's to select, as under every other block: the code block's
// own view takes every selection inside its drawing as the editor's.
test("a selection in the thread under a code block stays the reader's, and the editor's selection stays where it was", async () => {
  const readText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "```\nconst attempts = 3;\n```\n",
    token: "sha256:code",
    unsettled: true,
    version: null,
  });
  const pageWorker = globalThis.Worker;
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  resetMermaidDiagrams();
  const pane = anchoredPane({
    blockId: "code",
    children: createElement("p", null, "Agreed; keep the lease."),
    markId: null,
  });
  try {
    await waitFor(() => expect(pane.fake.connections).toHaveLength(1));
    await act(async () => {
      const fragment = pane.fake.connections[0]?.doc.getXmlFragment("prosemirror");
      if (fragment === undefined) throw new Error("no document connection");
      const block = new Y.XmlElement("code_block");
      block.setAttribute("blockId", "code");
      block.insert(0, [new Y.XmlText("const attempts = 3;")]);
      fragment.insert(0, [block]);
      pane.fake.sync();
    });
    const reply = await within(pane.page.container).findByText("Agreed; keep the lease.");
    await waitFor(() => expect(pane.editors).toHaveLength(1));
    const view = pane.editors[0]?.view;
    if (view === undefined) throw new Error("no editor");
    const words = reply.firstChild;
    if (words === null) throw new Error("the reply holds no words");
    const before = view.state.selection.toJSON();
    await act(async () => {
      document.getSelection()?.setBaseAndExtent(words, 0, words, 6);
      document.dispatchEvent(new Event("selectionchange"));
    });
    await afterFrameAndTasks();
    expect(view.state.selection.toJSON()).toEqual(before);
    const selection = document.getSelection();
    expect(selection?.anchorNode === words && selection.focusNode === words).toBe(true);
    expect(selection?.toString()).toBe("Agreed");
  } finally {
    document.getSelection()?.removeAllRanges();
    await act(async () => pane.page.unmount());
    pane.client.clear();
    readText.mockRestore();
    resetMermaidDiagrams();
    globalThis.Worker = pageWorker;
  }
});
