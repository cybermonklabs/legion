import { beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/testing";
import { act, screen, waitFor, within } from "@testing-library/react";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type { Definition } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});
answerTextReadsWithTheSeededText();
beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

// These rows drive the document/host callback boundary. Review's real open and close controls
// are exercised separately in Margin.action-bar-host.test.tsx; these are not reader-path proofs.

test("a host preceding construction applies before binding finishes, and host changes neither reconstruct nor rebind the document", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const finishBuild = fake.holdBuilds();
  const fixture = renderProofDocument({ fake });
  const host = document.body.appendChild(document.createElement("div"));
  let release: (() => void) | undefined;
  try {
    const margin = fixture.margin.current;
    if (margin === undefined) throw new Error("the margin did not mount");
    act(() => {
      release = margin.attachActionBarHost(host);
    });
    await fixture.sync();
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    const editor = fake.editors[0];
    if (editor === undefined) throw new Error("the editor was not constructed");
    expect(editor.actionBarHosts.at(-1) === host).toBe(true);
    // Still building: the document bridge is registered only after the handle arrives.
    expect(fixture.margin.current?.documentBridge).toBeUndefined();

    act(() => release?.());
    expect(editor.actionBarHosts.at(-1)).toBeNull();
    act(() => {
      release = margin.attachActionBarHost(host);
    });
    expect(editor.actionBarHosts.at(-1) === host).toBe(true);
    await act(async () => finishBuild());
    await waitFor(() => expect(fixture.margin.current?.documentBridge !== undefined).toBe(true));
    expect(fake.editors).toHaveLength(1);
    expect(fake.connections).toHaveLength(1);
    expect(editor.actionBarHosts.at(-1) === host).toBe(true);

    act(() => fixture.view.unmount());
    expect(editor.actionBarHosts.at(-1)).toBeNull();
    expect(editor.destroyed).toBe(true);
    // A late ref cleanup after the document released reaches no editor.
    const calls = editor.actionBarHosts.length;
    act(() => release?.());
    expect(editor.actionBarHosts).toHaveLength(calls);
  } finally {
    await act(async () => {
      finishBuild();
      fixture.view.unmount();
      release?.();
    });
    host.remove();
  }
});

test("an editor teardown releases its action bar host before a replacement construction can register", async () => {
  const fixture = renderProofDocument();
  const host = document.body.appendChild(document.createElement("div"));
  let release: (() => void) | undefined;
  try {
    await fixture.sync();
    await waitFor(() => expect(fixture.margin.current?.documentBridge !== undefined).toBe(true));
    act(() => {
      release = fixture.margin.current?.attachActionBarHost(host);
    });
    const editor = fixture.editors[0];
    if (editor === undefined) throw new Error("the editor was not constructed");
    expect(editor.actionBarHosts.at(-1) === host).toBe(true);
    act(() => fixture.refuse());
    expect(editor.actionBarHosts.at(-1)).toBeNull();
    expect(editor.destroyed).toBe(true);
  } finally {
    act(() => {
      fixture.view.unmount();
      release?.();
    });
    host.remove();
  }
});

test("a comment-access quote refusal moves into the active host and returns inline when the host releases", async () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      image: { group: "inline", inline: true },
      paragraph: { content: "inline*", group: "block" },
      text: { group: "inline" },
    },
  });
  const doc = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("brown "), schema.node("image")]),
  ]);
  const fake = fakeDocumentRuntime({ text: "brown " });
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    // The fake view owns a plain state object; this row supplies the document it reads.
    const state = handle.view.state as unknown as { doc: ProseMirrorNode };
    state.doc = doc;
    return handle;
  };
  const fixture = renderProofDocument({ fake, isClosed: true });
  const host = document.body.appendChild(document.createElement("div"));
  const notice = "This selection holds no text to quote. Select text to comment on it.";
  let release: (() => void) | undefined;
  try {
    await fixture.sync();
    await waitFor(() => expect(fixture.margin.current?.documentBridge !== undefined).toBe(true));
    act(() => {
      release = fixture.margin.current?.attachActionBarHost(host);
    });
    const onMarkAction = fixture.editors[0]?.options.onMarkAction;
    if (onMarkAction === undefined) throw new Error("the editor received no mark handler");
    await act(async () => {
      await onMarkAction({ from: 7, kind: "quote-comment", to: 8 });
    });
    expect(within(host).getByRole("status").textContent).toBe(notice);
    expect(within(fixture.view.container).queryByText(notice)).toBeNull();
    expect(fixture.margin.current?.composes.size).toBe(0);

    act(() => release?.());
    expect(within(host).queryByRole("status")).toBeNull();
    expect(within(fixture.view.container).getByRole("status").textContent).toBe(notice);
  } finally {
    act(() => {
      fixture.view.unmount();
      release?.();
    });
    host.remove();
  }
});

test("Define uses the active host after the DOM selection is lost, without rebuilding the editor or starting another definition when the host releases", async () => {
  const definition = {
    agent: { state: "none" },
    artifact_id: "artifact-1",
    ask_id: null,
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links: null, meaning: "The document on screen.", words: "live" }],
    id: "hosted-definition",
    inputs: null,
    person: "alice",
    version: null,
    words: ["live"],
  } satisfies Definition;
  const defineWords = spyOn(api, "defineWords").mockResolvedValue(definition);
  const fixture = renderProofDocument();
  const host = document.body.appendChild(document.createElement("div"));
  const composer = host.appendChild(document.createElement("textarea"));
  composer.setAttribute("aria-label", "Comment");
  let release: (() => void) | undefined;
  try {
    await fixture.sync();
    await waitFor(() => expect(fixture.margin.current?.documentBridge !== undefined).toBe(true));
    act(() => {
      release = fixture.margin.current?.attachActionBarHost(host);
    });
    const editor = fixture.editors[0];
    const text = editor?.root.firstChild;
    if (!(text instanceof Text)) throw new Error("the editor drew no text");
    // The fake editor draws its fragment's XML as one text node, so find the word in it.
    const at = text.data.indexOf("live");
    if (at < 0) throw new Error("the editor drew no word live");
    const range = document.createRange();
    range.setStart(text, at);
    range.setEnd(text, at + "live".length);
    act(() => {
      composer.focus();
      window.getSelection()?.removeAllRanges();
      editor?.options.onDefine?.(range);
    });
    expect(await within(host).findByText("The document on screen.")).toBeTruthy();
    const popup = screen.getByRole("dialog", { name: "What “live” means" });
    expect(host.contains(popup)).toBe(true);
    expect(composer).toHaveFocus();
    expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
      { document: "artifact-1", words: ["live"] },
    ]);
    act(() => release?.());
    await waitFor(() => {
      const popupAfterRelease = screen.getByRole("dialog", { name: "What “live” means" });
      expect(document.body.contains(popupAfterRelease)).toBe(true);
      expect(host.querySelector("[data-define-popover]") === null).toBe(true);
    });
    expect(fixture.editors).toHaveLength(1);
    expect(defineWords).toHaveBeenCalledTimes(1);
  } finally {
    act(() => {
      fixture.view.unmount();
      release?.();
    });
    host.remove();
    defineWords.mockRestore();
  }
});

test("switching live to saved version and back hosts only the visible editor and keeps the version in Define", async () => {
  const client = createQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["artifact", artifact.id, "version", 1], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Stored version words",
    markdown_tree: {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "Stored version words" }] }],
    },
    named: false,
    number: 1,
    summary: null,
  });
  const definition: Definition = {
    agent: { state: "none" },
    artifact_id: artifact.id,
    ask_id: null,
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ words: "Stored", meaning: "Words in the saved version.", links: null }],
    id: "saved-host-definition",
    inputs: null,
    person: "alice",
    version: 1,
    words: ["Stored"],
  };
  const defineWords = spyOn(api, "defineWords").mockResolvedValue(definition);
  const fixture = renderProofDocument({ queryClient: client });
  const host = document.body.appendChild(document.createElement("div"));
  let release: (() => void) | undefined;
  try {
    await fixture.sync();
    await waitFor(() => expect(fixture.margin.current?.documentBridge !== undefined).toBe(true));
    const live = fixture.editors[0];
    if (live === undefined) throw new Error("the live editor did not construct");
    act(() => {
      release = fixture.margin.current?.attachActionBarHost(host);
    });
    expect(live.actionBarHosts.at(-1) === host).toBe(true);

    fixture.rerender({ version: 1 });
    // The retained live article's ref releases before its hidden content could be re-homed.
    expect(live.actionBarHosts.at(-1)).toBeNull();
    expect(live.root.closest("[hidden]") !== null).toBe(true);
    await waitFor(() => expect(fixture.editors).toHaveLength(2));
    const saved = fixture.editors[1];
    if (saved === undefined) throw new Error("the saved editor did not construct");
    await waitFor(() => expect(saved.root.textContent).toBe("Stored version words"));
    expect(saved.access).toBe("read");
    expect(saved.actionBarHosts.at(-1) === host).toBe(true);
    expect(live.destroyed).toBe(false);
    expect(fixture.connections).toHaveLength(1);

    const text = saved.root.firstChild;
    if (!(text instanceof Text)) throw new Error("the saved editor drew no text");
    const range = document.createRange();
    range.setStart(text, 0);
    range.setEnd(text, "Stored".length);
    act(() => {
      window.getSelection()?.removeAllRanges();
      saved.options.onDefine?.(range);
    });
    expect(await within(host).findByText("Words in the saved version.")).toBeTruthy();
    expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
      { document: artifact.id, version: 1, words: ["Stored"] },
    ]);
    act(() => release?.());
    expect(saved.actionBarHosts.at(-1)).toBeNull();
    expect(live.actionBarHosts.at(-1)).toBeNull();
    act(() => {
      release = fixture.margin.current?.attachActionBarHost(host);
    });
    expect(saved.actionBarHosts.at(-1) === host).toBe(true);
    expect(fixture.editors).toHaveLength(2);

    fixture.rerender({});
    expect(saved.actionBarHosts.at(-1)).toBeNull();
    expect(live.actionBarHosts.at(-1) === host).toBe(true);
    expect(live.root.closest("[hidden]") === null).toBe(true);
    expect(saved.destroyed).toBe(true);
    expect(live.destroyed).toBe(false);
    expect(fixture.editors).toHaveLength(2);
    expect(defineWords).toHaveBeenCalledTimes(1);
  } finally {
    act(() => {
      fixture.view.unmount();
      release?.();
      window.getSelection()?.removeAllRanges();
    });
    host.remove();
    defineWords.mockRestore();
    client.clear();
  }
});
