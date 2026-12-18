import { beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { type EditorView, type ProseMirrorNode, Schema, Y } from "@legion/proof-editor/testing";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { installCssHighlights } from "../../__tests__/css-highlights";

import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { settle } from "../../__tests__/fake-clock";
import { frameAndTasks } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { ApiError, api } from "../../api/client";
import type {
  Artifact,
  ArtifactText,
  ArtifactVersionText,
  IssueDetails,
  IssueReferenceSummary,
  ReferenceTarget,
  Version,
} from "../../api/types";
import { heldSends } from "../conversation/held-sends";
import { reportedPlacement, useCardStack } from "../margin/card-stack";
import { marginComposeSendKey, useMargin } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { artifactTextQuery, EVENT_FRESH } from "../refs/reference-target";
import { appKeymap } from "../shell/keymap";
import { ConnectionDot } from "./ConnectionDot";
import { colorForLogin } from "./connection";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "./DocumentView";
import { readDocumentCounts } from "./document-counters";
import { liveTextQueryOptions } from "./document-queries";
import { type CreateEditor, createEditor, type EditorHandle } from "./editor";
import type { DocumentToolbar } from "./ProofDocument";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

/**
 * The document surface's own shared reads (`documentSurfaceHandlers`), and the reads this file
 * adds to them: a reference link the pointer rests on opens a preview card, which reads the
 * issue the reference names and the documents it holds, and, for a document that summary leaves
 * out, the names read that asks whether a delete marked it, which answers every address gone.
 */
beforeEach(() => {
  answerRequests(
    http.get("/api/v1/issues/:key/summary", ({ params }) =>
      Response.json({
        documents: [
          {
            id: artifact.id,
            kind: artifact.kind,
            latest_version: null,
            name: artifact.name,
            primary: artifact.primary,
            slug: artifact.slug,
          },
        ],
        key: String(params.key),
        project: artifact.project,
        status: "todo",
        title: "Review the spec",
      } satisfies IssueReferenceSummary)
    ),
    http.get("/api/v1/reference-targets", ({ request }) =>
      Response.json({
        targets: new URL(request.url).searchParams
          .getAll("ref")
          .map((ref): ReferenceTarget => ({ gone: true, kind: "artifact", name: "", ref })),
      })
    ),
    ...documentSurfaceHandlers()
  );
});

test("ProofDocument creates the editor on the synced document as the signed-in user", async () => {
  const { connections, editors, sync, toolbar, view } = renderProofDocument();

  try {
    expect(toolbar.current?.connection).toBe("connecting");
    await sync();
    expect(connections).toHaveLength(1);
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.options).toMatchObject({
      access: "edit",
      awareness: connections[0]?.awareness,
      heatMapMode: "hidden",
      user: { color: colorForLogin("alice"), name: "alice" },
      ydoc: connections[0]?.doc,
    });
    expect(editors[0]?.root.textContent).toContain("The live document");
    expect(editors[0]?.root.getAttribute("aria-label")).toBe("Document editor");
    expect(editors[0]?.root.getAttribute("aria-multiline")).toBe("true");
    expect(editors[0]?.root.getAttribute("role")).toBe("textbox");
  } finally {
    view.unmount();
  }
});

test("ProofDocument reveals the editor once bound even when the live document holds no block", async () => {
  const { connections, editors, sync, view } = renderProofDocument({
    fake: fakeDocumentRuntime(),
  });

  try {
    await sync();
    expect(connections[0]?.doc.getXmlFragment("prosemirror").length).toBe(0);
    await waitFor(() => expect(editors).toHaveLength(1));
    await act(async () => {
      await settle();
    });
    expect(editors[0]?.revealed).toBe(true);
    expect(editors[0]?.root.style.display).not.toBe("none");
  } finally {
    view.unmount();
  }
});

/** Puts `count` paragraphs into `doc`'s fragment, each under a block id of its own: the document
 *  a room holds before its sync. */
function withParagraphs(doc: Y.Doc, count: number): void {
  doc.getXmlFragment("prosemirror").insert(
    0,
    Array.from({ length: count }, (_, index) => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.setAttribute("blockId", `block-${index}`);
      paragraph.insert(0, [new Y.XmlText(`Paragraph ${index}.`)]);
      return paragraph;
    })
  );
}

// The editor builds a batch of blocks at a time, and its handle arrives only after the last
// batch, many tasks after the first put the editor in the parent and began taking the reader's
// edits (`@legion/proof-editor`'s `progressive-build.ts`). A teardown in those tasks - here a
// socket the server refuses, which tears the editor down and admits the document again into the
// same parent (`onOutsideSchema`) - tears down the editor being built: the next editor is the
// parent's only one, and the torn-down document takes no edit, from the reader or from the rest
// of the old build. The documents' own editor builds here, since only its write path shows that.
test("ProofDocument tears down an editor still building: the parent holds one editor, and the torn-down document takes no edit", async () => {
  const fake = fakeDocumentRuntime();
  const firstBatch = Promise.withResolvers<void>();
  const lastBatches = Promise.withResolvers<void>();
  const views: EditorView[] = [];
  const builds: Promise<EditorHandle>[] = [];
  const holdingTheFirstBuild: CreateEditor = (root, options) => {
    const first = builds.length === 0;
    const building = createEditor(root, {
      ...options,
      // The first editor's build waits after its first batch, most of its document still to
      // build, until the row lets it go.
      betweenBatches: first
        ? async (batchesDone) => {
            if (batchesDone === 1) {
              firstBatch.resolve();
              await lastBatches.promise;
            }
          }
        : undefined,
      onConstructed: (construction) => {
        views.push(construction.view);
        options.onConstructed?.(construction);
      },
    });
    builds.push(building);
    return building;
  };
  const { callbacks, connections, refuse, view } = renderProofDocument({
    fake: { ...fake, runtime: { ...fake.runtime, createEditor: holdingTheFirstBuild } },
  });

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    const torn = connections[0];
    if (torn === undefined) throw new Error("the document opened no connection");
    withParagraphs(torn.doc, 40);
    await act(async () => {
      callbacks[0]?.onSynced();
      await firstBatch.promise;
    });
    const article = within(view.container).getByRole("article");
    expect(article.querySelectorAll(".ProseMirror")).toHaveLength(1);

    act(() => refuse());
    let lateWrites = 0;
    torn.doc.on("update", () => {
      lateWrites += 1;
    });
    await waitFor(() => expect(connections).toHaveLength(2));
    const next = connections[1];
    if (next === undefined) throw new Error("the document was never admitted again");
    withParagraphs(next.doc, 3);
    await act(async () => {
      callbacks[1]?.onSynced();
      await builds[1];
    });
    expect(article.getAttribute(DOCUMENT_DRAWN_ATTRIBUTE)).toBe("true");

    // The first build is still held after its first batch.
    const shown = [...article.querySelectorAll(".ProseMirror")];
    expect(shown).toHaveLength(1);
    await act(async () => {
      for (const editable of shown) {
        const typedInto = views.find((candidate) => candidate.dom === editable);
        if (typedInto === undefined) throw new Error("the parent holds an editor no build made");
        typedInto.dispatch(typedInto.state.tr.insertText("Typed. ", 1));
      }
      lastBatches.resolve();
      await builds[0];
    });

    expect(lateWrites).toBe(0);
    // The reader's presence is published on the live connection alone.
    expect(torn.awareness.getLocalState()?.user).toBeUndefined();
    expect(next.awareness.getLocalState()?.user).toMatchObject({ name: "alice" });
    expect(next.doc.getXmlFragment("prosemirror").toString()).toContain("Typed. Paragraph 0.");
  } finally {
    lastBatches.resolve();
    view.unmount();
  }
});

// An admission or a close that lands while the editor builds reaches the editor being built,
// which is on the screen and takes edits from its first batch, long before its build answers the
// handle (`createEditor`'s `onConstructed`).
test("ProofDocument gives an admission and a close that land during the build to the editor being built", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const letGo = fake.holdBuilds();
  const { admit, editors, rerender, sync, view } = renderProofDocument({ fake });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.access).toBe("edit");

    act(() => admit(true));
    expect(editors[0]?.access).toBe("read");
    rerender({ isClosed: true });
    expect(editors[0]?.access).toBe("comment");
    // The build has not answered its handle, so the document is not drawn yet.
    const article = within(view.container).getByRole("article");
    expect(article.hasAttribute(DOCUMENT_DRAWN_ATTRIBUTE)).toBe(false);
  } finally {
    letGo();
    view.unmount();
  }
});

test("ProofDocument focuses a block named by the document hash after the editor is ready", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", "#b-block-1");
  const { editors, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual(["block-1"]));
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

test("host callbacks and freshness can change during a build without replacing its editor or unsent edits", async () => {
  const originalUrl = window.location.href;
  window.history.replaceState(null, "", "/");
  const fake = fakeDocumentRuntime();
  const releaseBuild = fake.holdBuilds();
  const callbacks: string[] = [];
  let handle: EditorHandle | undefined;
  let landed: { handle: EditorHandle; blockId: string } | undefined;
  const { rerender, sync, view } = renderProofDocument({
    fake,
    onEditorConstructed: () => callbacks.push("constructed"),
    onEditorHandle: () => callbacks.push("old handle"),
  });
  try {
    await sync();
    await waitFor(() => expect(fake.editors).toHaveLength(1));
    expect(callbacks).toEqual(["constructed"]);
    const connection = fake.connections[0];
    if (connection === undefined) throw new Error("connection missing");
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("Unsent changes")]);
    connection.doc.getXmlFragment("prosemirror").insert(0, [paragraph]);
    rerender({
      freshness: EVENT_FRESH,
      onBlockLanded: (editor, blockId) => {
        landed = { handle: editor, blockId };
      },
      onEditorConstructed: () => callbacks.push("rebuilt"),
      onEditorHandle: (editor) => {
        handle = editor;
        callbacks.push(editor === undefined ? "torn down" : "ready");
      },
    });
    await act(async () => {
      releaseBuild();
      await settle();
    });
    await waitFor(() => expect(callbacks).toEqual(["constructed", "ready"]));
    act(() => {
      window.history.replaceState(null, "", "#b-block-1");
      window.dispatchEvent(new HashChangeEvent("hashchange"));
    });
    if (handle === undefined) throw new Error("the rebuilt document handed over no editor");
    expect(landed).toEqual({ handle, blockId: "block-1" });
    expect(fake.editors[0]?.focusedBlocks).toContain("block-1");
    expect(fake.connections).toEqual([connection]);
    expect(fake.editors).toHaveLength(1);
    expect(fake.editors[0]?.destroyed).toBe(false);
    expect(connection.destroyed).toBe(false);
    expect(connection.doc.getXmlFragment("prosemirror").toString()).toContain("Unsent changes");
  } finally {
    releaseBuild();
    view.unmount();
    window.history.replaceState(null, "", originalUrl);
  }
  expect(callbacks).toEqual(["constructed", "ready", "torn down"]);
});

test("ProofDocument copies a block link whose fragment names the block as encodeBlockId writes it", async () => {
  const originalClipboard = navigator.clipboard;
  const copied: string[] = [];
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: { writeText: async (text: string) => void copied.push(text) },
  });
  const { editors, sync, toolbar, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const editor = editors[0];
    if (editor === undefined) throw new Error("editor missing");
    editor.selectedBlock = "ship_it";
    expect(await toolbar.current?.copyBlockLink()).toBe(true);
    expect(copied).toEqual([`${window.location.origin}${window.location.pathname}#b-ship%5Fit`]);
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    view.unmount();
  }
});

test("ProofDocument clears the parent's toolbar bag on unmount", () => {
  const { toolbar, view } = renderProofDocument();

  expect(toolbar.current).not.toBeUndefined();
  view.unmount();
  expect(toolbar.current).toBeUndefined();
});

// Dispatch named the version and lost its answer (`409 KEY_COMMITTED`): a landing, not a refusal.
// The dialog closes with no refusal, so a second press names nothing twice, and the document says
// what was made.
test("a version named with its answer lost closes the dialog and says it was made", async () => {
  const user = userEvent.setup();
  const createArtifactVersion = spyOn(api, "createArtifactVersion").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "made; the answer was lost" })
  );
  const { toolbar, view } = renderProofDocument();
  try {
    act(() => toolbar.current?.requestNamedVersion());
    const dialog = await screen.findByRole("dialog", { name: "Name this version" });
    await user.click(within(dialog).getByLabelText("What changed?"));
    await user.paste("Settled the rollout");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "The version “Settled the rollout” was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(screen.queryByRole("dialog", { name: "Name this version" })).not.toBeInTheDocument();
    expect(screen.queryByText("Could not name this version. Try again.")).not.toBeInTheDocument();
    expect(createArtifactVersion).toHaveBeenCalledTimes(1);
  } finally {
    createArtifactVersion.mockRestore();
    view.unmount();
  }
});

// A read of the document asked before a version is named answers the versions from before it.
// Landing after the version's answer, it would take the new version back off the toolbar's list.
test("a read of the document asked before a version is named does not take the version back off the list", async () => {
  const user = userEvent.setup();
  const queryClient = createQueryClient();
  const before = Promise.withResolvers<Artifact>();
  const getArtifact = spyOn(api, "getArtifact")
    .mockResolvedValueOnce(artifact)
    .mockReturnValueOnce(before.promise);
  const named: Version = {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-10T00:00:00Z",
    named: true,
    number: 1,
    summary: "Settled the rollout",
  };
  const answer = Promise.withResolvers<Version>();
  const createArtifactVersion = spyOn(api, "createArtifactVersion").mockReturnValue(answer.promise);
  const { toolbar, view } = renderProofDocument({ queryClient });
  try {
    await waitFor(() =>
      expect(queryClient.getQueryState(["artifact", artifact.id])?.status).toBe("success")
    );
    // A refresh of the document, asked before the version is named and still out.
    await act(async () => {
      void queryClient.invalidateQueries({ exact: true, queryKey: ["artifact", artifact.id] });
      await settle();
    });
    expect(getArtifact).toHaveBeenCalledTimes(2);

    act(() => toolbar.current?.requestNamedVersion());
    const dialog = await screen.findByRole("dialog", { name: "Name this version" });
    await user.click(within(dialog).getByLabelText("What changed?"));
    await user.paste("Settled the rollout");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(createArtifactVersion).toHaveBeenCalledTimes(1));
    // The answer gives up the read still out and asks for the document again, after the version
    // is named: Dispatch lists the version then.
    getArtifact.mockResolvedValueOnce({ ...artifact, versions: [named] });
    await act(async () => {
      answer.resolve(named);
      await settle();
    });
    await waitFor(() => expect(toolbar.current?.versions).toEqual([named]));

    // The read answers the document as the server held it before the version was named.
    await act(async () => {
      before.resolve(artifact);
      await settle();
    });
    await waitFor(() =>
      expect(queryClient.getQueryState(["artifact", artifact.id])?.fetchStatus).toBe("idle")
    );
    expect(toolbar.current?.versions).toEqual([named]);
    expect(getArtifact).toHaveBeenCalledTimes(3);
  } finally {
    getArtifact.mockRestore();
    createArtifactVersion.mockRestore();
    view.unmount();
  }
});

test("ProofDocument highlights a routed search term again after route and document changes", async () => {
  const { highlights, restore } = installCssHighlights();
  const { connections, editors, margin, rerender, sync, view } = renderProofDocument({
    fake: fakeDocumentRuntime({ text: "The astrolabe reads altitude." }),
    highlightTerm: "astrolabe",
  });

  try {
    await sync();
    await waitFor(() => expect(margin.current?.documentBridge).toBeDefined());
    await waitFor(() => {
      const highlight = highlights.get("dispatch-search");
      expect(highlight?.ranges.map((range) => range.toString())).toEqual(["astrolabe"]);
    });

    rerender({ highlightTerm: "astrolabe reads" });
    const tokenized = document.createElement("template");
    tokenized.innerHTML =
      "<p>The <span>astro</span><span>labe</span> reads altitude.</p>" +
      "<p>The astro<br>labe reads altitude.</p>" +
      "<p>The astro</p><p>labe reads altitude.</p>";
    act(() => editors[0]?.root.replaceChildren(tokenized.content));
    await waitFor(() => {
      const highlight = highlights.get("dispatch-search");
      expect(highlight?.ranges.map((range) => range.toString())).toEqual(["astrolabe reads"]);
      expect(highlight?.ranges[0]?.startContainer.isConnected).toBe(true);
    });

    editors[0]?.root.replaceChildren(document.createTextNode("The sextant reads altitude."));
    rerender({ highlightTerm: "sextant" });
    await waitFor(() => {
      const highlight = highlights.get("dispatch-search");
      expect(highlight?.ranges.map((range) => range.toString())).toEqual(["sextant"]);
    });
    const routeHighlight = highlights.get("dispatch-search");

    editors[0]?.root.replaceChildren(document.createTextNode("The compass reads altitude."));
    act(() => connections[0]?.doc.getXmlFragment("prosemirror").delete(0, 1));
    await waitFor(() => {
      const highlight = highlights.get("dispatch-search");
      expect(highlight).not.toBe(routeHighlight);
      expect(highlight?.ranges).toEqual([]);
    });
  } finally {
    view.unmount();
    restore();
  }
});

test("ProofDocument opens a hover card for a dispatch:// link in the live editor and navigates in-app", async () => {
  const user = userEvent.setup();
  const issue: IssueDetails = {
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    advances: [],
    advances_revision: 0,
    artifacts: [],
    children: [],
    closed_at: null,
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    design_gates: [],
    due_date: null,
    external_links: [],
    key: "CORE-1",
    labels: [],
    last_seq: 1,
    number: 1,
    parent: null,
    blocked_by: [],
    needs: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    plan_artifact_id: "",
    decisions_artifact_id: "",
    primary_artifact_id: "artifact-1",
    verification_artifact_id: "",
    project: "CORE",
    referenced_by_count: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    status: "testing",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    rank: "U",
    title: "Ship the release",
    open_asks: [],
    progress: { tasks: null, children: null },
    updated_at: "2026-09-09T00:00:00Z",
  };
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const { editors, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.root;
    if (root === undefined) throw new Error("editor root missing");
    // The fake runtime never runs Markdown through the real proof-editor serializer (its
    // createEditor stub just dumps a debug string), so this stands in for what that serializer
    // now actually emits for a dispatch:// link mark: href sanitized to "", the real target
    // carried in data-dispatch-href. `doc.e2e.ts` proves the real serializer produces this shape
    // and that clicking it navigates in a genuinely live document.
    act(() => {
      root.innerHTML =
        '<p><a href="" data-dispatch-href="dispatch://CORE-1">dispatch://CORE-1</a></p>';
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");
    // Triggers are delegated document-wide, so an anchor inserted after mount is one too:
    // keyboard focus opens the card at once, with the target's title once fetched.
    act(() => {
      anchor.focus();
    });
    const card = await screen.findByRole("tooltip");
    await waitFor(() => expect(card).toHaveTextContent("Ship the release"));
    expect(anchor).toHaveAttribute("aria-describedby", card.id);
    act(() => {
      anchor.blur();
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    await user.click(anchor);
    expect(within(view.container).getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    getIssue.mockRestore();
    view.unmount();
  }
});

// A link's target is a node its author named, so a click on a link to a document whose name is
// past the bound text is held to (2683 characters, which a new upload's reference key still
// holds) opens that document in-app, rather than leaving the browser to follow the sanitized
// mark's empty href.
test("ProofDocument opens an explicit link to a long-named document in-app", async () => {
  const user = userEvent.setup();
  const slug = "a".repeat(2683);
  const { editors, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const root = editors[0]?.root;
    if (root === undefined) throw new Error("editor root missing");
    // What the proof-editor serializer emits for a dispatch:// link mark (the test above says why).
    act(() => {
      root.innerHTML = `<p><a href="" data-dispatch-href="dispatch://CORE-1/artifact/${slug}">design</a></p>`;
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");

    await user.click(anchor);
    expect(within(view.container).getByTestId("current-route").textContent).toBe(
      `/issues/CORE-1/artifacts/${slug}`
    );
  } finally {
    view.unmount();
  }
});

test("ProofDocument reports connection status and pending edits through the toolbar bag", async () => {
  const { editors, pending, rerender, status, sync, toolbar, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => status("connected"));
    await waitFor(() => expect(toolbar.current?.connection).toBe("connected"));
    act(() => {
      pending({
        count: 2,
        readOnly: false,
        kept: 0,
        stored: true,
      });
      status("offline");
    });
    await waitFor(() =>
      expect(toolbar.current?.pending?.read()).toEqual({
        count: 2,
        readOnly: false,
        kept: 0,
        stored: true,
      })
    );
    await waitFor(() => expect(toolbar.current?.connection).toBe("offline"));
    rerender({ isClosed: true });
    expect(editors[0]?.access).toBe("comment");
    expect(within(view.container).getByRole("article")).toHaveAttribute("data-read-only", "true");
    expect(
      within(view.container).getByText("This issue is closed. Its document is read-only.")
    ).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("the margin's wait for this browser's edits is answered by a report taken after it, and by its bound", async () => {
  const { margin, pending, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(margin.current?.documentBridge).toBeDefined());
    const bridge = margin.current?.documentBridge;
    if (bridge === undefined) throw new Error("expected a registered document");

    // The mark the margin has just written is an update of its own, and the store counts a local
    // update only once its IndexedDB write is through. So the report that says this browser holds
    // nothing has to be one taken after the wait began: the last report before it was taken
    // without that mark in it, and on a quiet document it says nothing pending, which would send
    // the retry straight back into the refusal it is recovering from.
    act(() =>
      pending({
        count: 0,
        readOnly: false,
        kept: 0,
        stored: true,
      })
    );
    let answered = false;
    const waiting = bridge.whenSent(5000).then(() => {
      answered = true;
    });
    await Promise.resolve();
    expect(answered).toBe(false);

    act(() =>
      pending({
        count: 1,
        readOnly: false,
        kept: 0,
        stored: true,
      })
    );
    await Promise.resolve();
    expect(answered).toBe(false);

    act(() =>
      pending({
        count: 0,
        readOnly: false,
        kept: 0,
        stored: true,
      })
    );
    await waiting;
    expect(answered).toBe(true);

    // A read-only admission cannot send the row it holds, and a row another tab holds is not
    // this page's to send either: the bound is what ends the wait, and the margin sends again
    // whatever it answers.
    act(() =>
      pending({
        count: 1,
        readOnly: true,
        kept: 0,
        stored: true,
      })
    );
    await bridge.whenSent(0);
  } finally {
    view.unmount();
  }
});

test("ProofDocument keeps the live editor mounted while a version is shown and destroys it once", async () => {
  const versionedArtifact = {
    ...artifact,
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T00:00:00Z",
        named: false,
        number: 1,
        summary: null,
      },
    ],
  };
  const queryClient = createQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  queryClient.setQueryData(["artifact", artifact.id, "version", 1, "marks"], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Version one",
    named: false,
    number: 1,
    summary: null,
  });
  const { connections, editors, rerender, sync, view } = renderProofDocument({
    document: versionedArtifact,
    queryClient,
  });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    rerender({ version: 1 });
    await within(view.container).findByTestId("version-view");
    expect(
      view.container
        .querySelector("section[aria-label='Document editor'] article")
        ?.hasAttribute("hidden")
    ).toBe(true);
    expect(editors[0]?.destroyed).toBe(false);
  } finally {
    view.unmount();
  }
  expect(editors[0]?.destroyed).toBe(true);
  expect(connections[0]?.destroyed).toBe(true);
});

test("ProofDocument compares a selected version with the current settled text when showDiff is true", async () => {
  const document = {
    ...artifact,
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T00:00:00Z",
        named: false,
        number: 1,
        summary: null,
      },
    ],
  };
  const queryClient = createQueryClient();
  queryClient.setQueryData(["artifact", artifact.id, "text"], {
    markdown: "Use Postgres",
    version: 2,
    unsettled: false,
  });
  queryClient.setQueryData(["artifact", artifact.id, "version", 1, "marks"], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Use SQLite",
    named: false,
    number: 1,
    summary: null,
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const { view } = renderProofDocument({ document, queryClient, showDiff: true, version: 1 });

  try {
    await waitFor(() => {
      const diff = within(view.container).getByTestId("change-view");
      expect(diff.querySelector("del")?.textContent).toBe("SQLite");
      expect(diff.querySelector("ins")?.textContent).toBe("Postgres");
    });
  } finally {
    view.unmount();
  }
});

// A version the read answers with a stored file's bytes rather than text, a version a document
// keeps from the file it was before a Markdown upload made it one, with the change view asked for:
// that read is done, so the page draws `VersionView`'s failure for the version, never "Loading
// version…" for good and never a change view against no text.
test("ProofDocument shows the version failure, not a diff, when showDiff is true and the version is a stored file", async () => {
  const document = {
    ...artifact,
    versions: [
      {
        authors: [{ id: "alice", kind: "user" as const }],
        created_at: "2026-09-09T00:00:00Z",
        named: false,
        number: 1,
        summary: null,
      },
    ],
  };
  const queryClient = createQueryClient();
  queryClient.setQueryData(["artifact", artifact.id, "text"], {
    markdown: "Use Postgres",
    version: 2,
    unsettled: false,
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    blob: new Blob(['{"markdown":"","number":1,"version":{"number":1},"blocks":[]}'], {
      type: "application/json",
    }),
    mime: "application/json",
    version: 1,
  });
  const { sync, view } = renderProofDocument({ document, queryClient, showDiff: true, version: 1 });

  try {
    await sync();
    const version = await within(view.container).findByTestId("version-view");
    expect(
      await within(version).findByText("Could not load this document version.")
    ).toBeInTheDocument();
    expect(within(view.container).queryByText("Loading version…")).not.toBeInTheDocument();
    expect(within(view.container).queryByTestId("change-view")).not.toBeInTheDocument();
    expect(getArtifactVersion).toHaveBeenCalledWith(artifact.id, 1, { marks: true });
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("ProofDocument shows the current document when Version changes back to Current", async () => {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  queryClient.setQueryData(["artifact", artifact.id, "version", 1, "marks"], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Historical document",
    named: false,
    number: 1,
    summary: null,
  });
  const { rerender, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    rerender({ version: 1 });
    await within(view.container).findByTestId("version-view");
    rerender({ version: undefined });
    await waitFor(() =>
      expect(within(view.container).getByRole("article")).toHaveTextContent("The live document")
    );
  } finally {
    view.unmount();
  }
});

test.each([
  ["T3: a page opened at a past version opens one connection only on turning to Current", false],
  ["T4: turning back to a past version keeps that body, connection and editor", true],
] as const)("%s", async (_name, turnBack) => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const loadTransport = spyOn(fake.runtime, "loadTransport");
  const queryClient = createQueryClient();
  queryClient.setQueryData(["artifact", artifact.id, "version", 1, "marks"], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Past text",
    named: false,
    number: 1,
    summary: null,
  });
  const { rerender, sync, toolbar, view } = renderProofDocument({ fake, queryClient, version: 1 });
  try {
    expect(await within(view.container).findByText("Past text")).toBeInTheDocument();
    expect(view.container.querySelector("[data-live-document]")).toBeNull();
    expect(toolbar.current).toBeDefined();
    expect(toolbar.current?.connection).toBeUndefined();
    expect(loadTransport).not.toHaveBeenCalled();
    expect(readDocumentCounts()).toEqual({ sockets: 0, ydocs: 0, editors: 0 });

    rerender({ version: undefined });
    await sync();
    act(() => fake.status("connected"));
    const editor = await within(view.container).findByRole("textbox", { name: "Document editor" });
    const body = view.container.querySelector("[data-live-document]");
    expect(body).toContainElement(editor);
    expect(body).not.toHaveAttribute("hidden");
    await waitFor(() => expect(toolbar.current?.connection).toBe("connected"));
    expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 1 });

    if (turnBack) {
      rerender({ version: 1 });
      expect(await within(view.container).findByText("Past text")).toBeInTheDocument();
      expect(view.container.querySelector("[data-live-document]")).toBe(body);
      expect(body).toHaveAttribute("hidden");
      expect(body).toContainElement(editor);
      expect(toolbar.current?.connection).toBe("connected");
      expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 1 });
    }
  } finally {
    view.unmount();
    loadTransport.mockRestore();
  }
});

// A past version draws its threads' anchor marks, so the page reads it with them:
// `Dispatch-Marks: 1` beside the `Dispatch-Trees: 1` every request carries. The live text the
// page reads beside it draws no thread, and neither does a reference's preview of the document -
// of a version it pins, under a key of its own, or of the live text, which is the page's own read
// (`artifactTextQuery`): each is read with the tree and no marks, as before the header.
test("a past version is read with its anchor marks, and the live text and a reference's preview without them", async () => {
  // The live text's read goes to Dispatch here, so its headers are seen.
  spyOn(api, "getArtifactText").mockRestore();
  const reads: { marks: string | null; path: string; trees: string | null }[] = [];
  const read = (request: Request) => {
    reads.push({
      marks: request.headers.get("Dispatch-Marks"),
      path: new URL(request.url).pathname,
      trees: request.headers.get("Dispatch-Trees"),
    });
  };
  answerRequests(
    http.get("/api/v1/artifacts/:id/text", ({ request }) => {
      read(request);
      return Response.json({
        markdown: "The live document",
        token: "sha256:spec-text",
        unsettled: false,
        version: 2,
      } satisfies ArtifactText);
    }),
    http.get("/api/v1/artifacts/:id/versions/:number", ({ request }) => {
      read(request);
      return Response.json({
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-09T00:00:00Z",
        markdown: "Past text",
        named: false,
        number: 1,
        summary: null,
      } satisfies ArtifactVersionText);
    })
  );
  const queryClient = createQueryClient();
  const { view } = renderProofDocument({ queryClient, version: 1 });
  try {
    expect(await within(view.container).findByText("Past text")).toBeInTheDocument();
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(artifactTextQuery(artifact.id, undefined).queryKey).toEqual(
      liveTextQueryOptions(artifact.id).queryKey
    );
    await queryClient.fetchQuery(artifactTextQuery(artifact.id, undefined));
    await queryClient.fetchQuery(artifactTextQuery(artifact.id, 1));

    const text = "/api/v1/artifacts/artifact-1/text";
    const version = "/api/v1/artifacts/artifact-1/versions/1";
    expect(reads).toHaveLength(3);
    expect(reads).toEqual(
      expect.arrayContaining([
        { marks: "1", path: version, trees: "1" },
        { marks: null, path: text, trees: "1" },
        { marks: null, path: version, trees: "1" },
      ])
    );
    expect(reads.at(-1)).toEqual({ marks: null, path: version, trees: "1" });
  } finally {
    view.unmount();
  }
});

test("the block reference gutter filters the margin and focuses its block", async () => {
  const user = userEvent.setup();
  const queryClient = createQueryClient();
  queryClient.setQueryData(
    ["artifact", artifact.id, "blocks"],
    [
      {
        from: 0,
        id: "block-1",
        references: { asks: 1, comments: 1 },
        to: 17,
        type: "paragraph",
      },
    ]
  );
  const { editors, margin, sync, view } = renderProofDocument({ queryClient });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await user.click(
      await within(view.container).findByRole("button", { name: "2 references on block" })
    );
    expect(editors[0]?.focusedBlocks).toEqual(["block-1"]);
    expect(margin.current?.blockFilterId).toBe("block-1");
  } finally {
    view.unmount();
  }
});

test("a margin block focus request focuses and pulses the block once", async () => {
  const { editors, margin, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => margin.current?.focusBlock("block-1"));
    await waitFor(() => expect(editors[0]?.focusedBlocks).toContain("block-1"));
    // The editor is reached on the next frame; one frame more lets any later request through.
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    expect(editors[0]?.focusedBlocks).toEqual(["block-1"]);
  } finally {
    view.unmount();
  }
});

// A focus opens the folds that hide its target (`@legion/proof-editor`'s `focusMark` and
// `focusBlock`), and so does each re-run after a growth of the drawing until one has found the
// target: the reader asked to go there and has not seen it yet. No re-run after that opens one:
// in a read-only document a click that folds the target again moves neither the focus nor the
// selection, so it ends no watch, and a re-run that revealed would open that fold again at the
// next growth.
test("a focus in the editor reveals its target until a run has found it, and its re-runs after that do not", async () => {
  const { editors, margin, sync, view } = renderProofDocument();
  const sizes = installResizeObserver();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const editor = editors[0];
    if (editor === undefined) throw new Error("expected an editor");
    // happy-dom lays nothing out, so the drawn root is as tall as this says.
    let height = 100;
    editor.root.getBoundingClientRect = () => ({ height, top: 0 }) as DOMRect;
    // A card drawn late grows the root; the re-run lands in the next frame.
    const grow = async () => {
      height += 50;
      sizes.resize(editor.root);
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await act(() => frame.promise);
    };
    // The fake editor finds the targets the root draws (`document-runtime.ts`).
    const mark = document.createElement("span");
    mark.dataset.id = "m-9";
    const block = document.createElement("p");
    block.dataset.blockId = "block-1";
    editor.root.append(mark, block);

    act(() => margin.current?.documentBridge?.focusMark("m-9"));
    await grow();
    expect(editor.focuses).toEqual([
      { id: "m-9", reveal: true },
      { id: "m-9", reveal: false },
    ]);

    act(() => margin.current?.focusBlock("block-1"));
    await waitFor(() => expect(editor.focuses).toHaveLength(3));
    await grow();
    expect(editor.focuses.slice(2)).toEqual([
      { id: "block-1", reveal: true },
      { id: "block-1", reveal: false },
    ]);

    // A block not drawn yet: the first focus and the re-run after it find nothing, the re-run
    // after it is drawn finds it and reveals it, and the next re-run reveals nothing.
    act(() => margin.current?.focusBlock("block-late"));
    await waitFor(() => expect(editor.focuses).toHaveLength(5));
    await grow();
    const late = document.createElement("p");
    late.dataset.blockId = "block-late";
    editor.root.append(late);
    await grow();
    await grow();
    expect(editor.focuses.slice(4)).toEqual([
      { id: "block-late", reveal: true },
      { id: "block-late", reveal: true },
      { id: "block-late", reveal: true },
      { id: "block-late", reveal: false },
    ]);
  } finally {
    sizes.restore();
    view.unmount();
  }
});

test("ProofDocument links to the current version when a historic version is unavailable", async () => {
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(
    new Error("version not found")
  );
  const { connections, view } = renderProofDocument({ version: 9 });

  try {
    await within(view.container).findByText("No version 9 of spec.md.");
    expect(
      within(view.container).getByRole("link", { name: "View current version" })
    ).toHaveAttribute("href", "/issues/CORE-1/spec");
    expect(connections).toHaveLength(0);
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("a selection-bar action opens the margin composer for the mark and settles the library promise", async () => {
  const queryClient = createQueryClient();
  const { editors, margin, sync, view } = renderProofDocument({ queryClient });
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const openCompose = () => {
    const compose = margin.current?.composes.get(artifact.id);
    if (compose?.open === undefined) throw new Error("expected an open compose");
    return { ...compose.open, seq: compose.seq };
  };
  /** Sends the compose the margin has open, as its composer's Send does: from then on the
   *  compose is its send's, and the library's promise resolves. */
  const sendOpenCompose = () => {
    const { anchor, kind } = openCompose();
    heldSends(queryClient).send(marginComposeSendKey(anchor.artifact), {
      anchor,
      ask: { multiple: false, options: [], urgency: "med" },
      draft: { body: "Why?", replacement: "" },
      edit: undefined,
      kind,
      owner: { issueKey: "CORE-1", kind: "issue" },
      plainDelivery: "steer",
      replyTo: null,
      sendKey: "send-1",
    });
  };

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const onMarkAction = editors[0]?.options.onMarkAction;
    if (onMarkAction === undefined) {
      throw new Error("The editor did not receive an onMarkAction handler.");
    }

    let comment: Promise<void> | undefined;
    act(() => {
      comment = Promise.resolve(
        onMarkAction({
          from: 11,
          kind: "comment",
          markId: "m-9",
          placement: { blockId: "b-1", prefix: "The quick ", readings: 1, suffix: " fox" },
          quote: "brown",
          to: 16,
        })
      );
      void comment.catch(() => {});
    });
    if (comment === undefined) {
      throw new Error("The comment action did not return a promise.");
    }
    expect(margin.current?.composes.get(artifact.id)?.open).toMatchObject({
      anchor: {
        artifact: artifact.id,
        mark_id: "m-9",
        placement: { blockId: "b-1", prefix: "The quick ", readings: 1, suffix: " fox" },
        quote: "brown",
      },
      kind: "comment",
    });
    act(() => sendOpenCompose());
    await expect(comment).resolves.toBeUndefined();
    // The send lands before the next selection-bar action, which would otherwise wait on it.
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    let suggest: Promise<void> | undefined;
    act(() => {
      suggest = Promise.resolve(
        onMarkAction({
          from: 11,
          kind: "suggest",
          markId: "m-10",
          placement: null,
          quote: "brown",
          to: 16,
        })
      );
      void suggest.catch(() => {});
    });
    if (suggest === undefined) {
      throw new Error("The suggestion action did not return a promise.");
    }
    expect(margin.current?.composes.get(artifact.id)?.open?.kind).toBe("suggestion");
    act(() => sendOpenCompose());
    await expect(suggest).resolves.toBeUndefined();
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    let ask: Promise<void> | undefined;
    act(() => {
      ask = Promise.resolve(
        onMarkAction({
          from: 11,
          kind: "ask",
          markId: "m-11",
          placement: null,
          quote: "brown",
          to: 16,
        })
      );
      void ask.catch(() => {});
    });
    if (ask === undefined) {
      throw new Error("The ask action did not return a promise.");
    }
    expect(margin.current?.composes.get(artifact.id)?.open?.kind).toBe("ask");
    act(() => margin.current?.cancelCompose(artifact.id, openCompose().seq));
    await expect(ask).rejects.toThrow("composer closed");

    let unsupported: unknown;
    try {
      const outcome = onMarkAction({ kind: "resolve", markId: "m-9" });
      if (outcome instanceof Promise) {
        void outcome.catch(() => {});
      }
    } catch (error) {
      unsupported = error;
    }
    expect(unsupported).toEqual(
      new Error("Dispatch renders mark threads in the margin; popover action resolve cannot fire")
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// A closed issue's document takes no mark, so the bar's Comment there reports the selection, and
// the margin's composer names the text by quote and occurrence, which the server anchors.
test("a closed document's Comment opens a quote composer with no mark, which posts the quote and its occurrence", async () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      paragraph: { content: "text*", group: "block" },
      text: {},
    },
  });
  // "brown" twice: the reader selects the second (positions 11 to 16).
  const document = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("brown fox brown")]),
  ]);
  const fake = fakeDocumentRuntime({ text: "brown fox brown" });
  const removed: string[] = [];
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    // The fake view's state is a plain object whose `doc` the test supplies.
    const state = handle.view.state as unknown as { doc: ProseMirrorNode };
    state.doc = document;
    handle.removeMark = (markId) => void removed.push(markId);
    return handle;
  };
  const queryClient = createQueryClient();
  const createComment = spyOn(api, "createComment").mockResolvedValue(undefined as never);
  const { editors, margin, sync, view } = renderProofDocument({
    fake,
    isClosed: true,
    queryClient,
  });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.options).toMatchObject({ access: "comment" });
    const onMarkAction = editors[0]?.options.onMarkAction;
    if (onMarkAction === undefined) {
      throw new Error("The editor did not receive an onMarkAction handler.");
    }

    let cancelled: Promise<void> | undefined;
    act(() => {
      cancelled = Promise.resolve(onMarkAction({ from: 11, kind: "quote-comment", to: 16 }));
      void cancelled.catch(() => {});
    });
    const compose = margin.current?.composes.get(artifact.id);
    expect(compose?.open).toMatchObject({
      anchor: { artifact: artifact.id, occurrence: 1, quote: "brown" },
      kind: "comment",
    });
    expect(compose?.open?.anchor.mark_id).toBeUndefined();
    // Ending it unsent takes nothing out of the document: there is no mark.
    act(() => margin.current?.cancelCompose(artifact.id, compose?.seq ?? -1));
    await expect(cancelled).rejects.toThrow("composer closed");
    expect(removed).toEqual([]);

    let sent: Promise<void> | undefined;
    act(() => {
      sent = Promise.resolve(onMarkAction({ from: 11, kind: "quote-comment", to: 16 }));
    });
    const { anchor } = margin.current?.composes.get(artifact.id)?.open ?? {};
    if (anchor === undefined) throw new Error("expected an open compose");
    act(() =>
      heldSends(queryClient).send(marginComposeSendKey(anchor.artifact), {
        anchor,
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body: "After the close", replacement: "" },
        edit: undefined,
        kind: "comment",
        owner: { issueKey: "CORE-1", kind: "issue" },
        plainDelivery: "steer",
        replyTo: null,
        sendKey: "send-quote-comment",
      })
    );
    await expect(sent).resolves.toBeUndefined();
    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          anchor: { artifact: artifact.id, occurrence: 1, quote: "brown" },
          body: "After the close",
        },
        expect.objectContaining({ key: "send-quote-comment" })
      )
    );
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

// The bar offers a closed document's Comment only for a selection that holds text; should the
// host's own reading of a selection still find none, it tells the reader so, opens no composer and
// rejects nothing into the bar. The next Comment that opens one takes the notice away.
test("a closed document's Comment on a selection with no text to quote says so and opens no composer", async () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      image: { group: "inline", inline: true },
      paragraph: { content: "inline*", group: "block" },
      text: { group: "inline" },
    },
  });
  // "brown " then an image: the image alone is positions 7 to 8.
  const document = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("brown "), schema.node("image")]),
  ]);
  const fake = fakeDocumentRuntime({ text: "brown " });
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    // The fake view's state is a plain object whose `doc` the test supplies.
    const state = handle.view.state as unknown as { doc: ProseMirrorNode };
    state.doc = document;
    return handle;
  };
  const { editors, margin, sync, view } = renderProofDocument({ fake, isClosed: true });
  const notice = "This selection holds no text to quote. Select text to comment on it.";

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const onMarkAction = editors[0]?.options.onMarkAction;
    if (onMarkAction === undefined) {
      throw new Error("The editor did not receive an onMarkAction handler.");
    }

    let refused: Promise<void> | undefined;
    act(() => {
      refused = Promise.resolve(onMarkAction({ from: 7, kind: "quote-comment", to: 8 }));
    });
    await expect(refused).resolves.toBeUndefined();
    expect(within(view.container).getByRole("status").textContent).toBe(notice);
    expect(margin.current?.composes.get(artifact.id)?.open).toBeUndefined();

    act(() => {
      void Promise.resolve(onMarkAction({ from: 1, kind: "quote-comment", to: 6 })).catch(() => {});
    });
    expect(margin.current?.composes.get(artifact.id)?.open).toMatchObject({
      anchor: { artifact: artifact.id, occurrence: 0, quote: "brown" },
      kind: "comment",
    });
    expect(within(view.container).queryByText(notice)).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a highlight click focuses its margin item and hover identifies its matching margin item", async () => {
  const { editors, margin, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const onMarkClick = editors[0]?.options.onMarkClick;
    const onMarkHover = editors[0]?.options.onMarkHover;
    if (onMarkClick === undefined || onMarkHover === undefined) {
      throw new Error("The editor did not receive mark interaction handlers.");
    }
    const span = document.createElement("span");
    span.dataset.id = "m-9";
    editors[0]?.root.replaceChildren(span);

    act(() => onMarkClick("m-9"));
    expect(margin.current?.focusRequest?.markId).toBe("m-9");

    act(() => onMarkHover("m-9"));
    expect(margin.current?.hoveredMarkId).toBe("m-9");
    act(() => onMarkHover(null));
    expect(margin.current?.hoveredMarkId).toBeUndefined();

    act(() => margin.current?.documentBridge?.focusMark("m-9"));
    expect(editors[0]?.focused).toEqual(["m-9"]);
  } finally {
    view.unmount();
  }
});

test("the marks projection reaches the editor on sync and on every change", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const projected: { metadata: object; options: { hydrateAnchors?: boolean } | undefined }[] = [];
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    const applyRemoteMarks = handle.applyRemoteMarks.bind(handle);
    handle.applyRemoteMarks = (metadata, applyOptions) => {
      projected.push({ metadata, options: applyOptions });
      applyRemoteMarks(metadata, applyOptions);
    };
    return handle;
  };
  const { connections, editors, sync, view } = renderProofDocument({ fake });
  const storedMark = {
    by: "user:alice",
    kind: "comment",
    replies: [],
    resolved: false,
    text: "why?",
  };

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => connections[0]?.doc.getMap("marks").set("c-1", storedMark));
    await waitFor(() =>
      expect(projected.at(-1)).toEqual({
        metadata: { "c-1": storedMark },
        options: { hydrateAnchors: false },
      })
    );
  } finally {
    view.unmount();
  }
});

test("mark placements are published to the margin after document changes", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  let markPlacements = new Map([["c-1", { pos: 5, top: 40 }]]);
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    handle.readPlacements = () => ({
      blocks: new Map(),
      marks: Object.assign(new Map(markPlacements), { root }),
      layout: {},
      readEveryBlock: true,
    });
    return handle;
  };
  const { connections, editors, margin, sync, view } = renderProofDocument({ fake });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() =>
      expect(margin.current?.markPlacements.get("c-1")).toEqual({ pos: 5, top: 40 })
    );

    markPlacements = new Map([["a-1", { pos: 5, top: 72 }]]);
    act(() => connections[0]?.doc.getXmlFragment("prosemirror").delete(0, 1));
    await waitFor(() => {
      expect(margin.current?.markPlacements.get("c-1")).toBeUndefined();
      expect(margin.current?.markPlacements.get("a-1")).toEqual({ pos: 5, top: 72 });
    });
  } finally {
    view.unmount();
  }
});

test.each(["pending", "placement"] as const)(
  "plain edits do not commit React for unchanged %s presentation",
  async (source) => {
    const fake = fakeDocumentRuntime({ text: "The live document" });
    const layout = {};
    let presses = 0;
    let reads = 0;
    let commits = 0;
    const createEditor = fake.runtime.createEditor;
    fake.runtime.createEditor = async (root, options) => {
      const handle = await createEditor(root, options);
      const blocks = Object.assign(
        new Map(Array.from({ length: 10_000 }, (_, i) => [`b${i}`, { pos: i * 6, top: i * 20 }])),
        { root }
      );
      handle.readPlacements = () => {
        reads++;
        return {
          blocks,
          layout,
          marks: Object.assign(new Map([["comment", { pos: 40 + presses, top: 120 }]]), { root }),
          readEveryBlock: false,
        };
      };
      return handle;
    };
    const drawHeader = (toolbar: DocumentToolbar | undefined) => {
      if (toolbar === undefined) throw new Error("the document reported no toolbar");
      return (
        <ConnectionDot
          artifactId={toolbar.artifactId}
          connection={toolbar.connection ?? "connecting"}
          pending={toolbar.pending}
        />
      );
    };
    let header: RenderResult | undefined;
    const { connections, margin, pending, status, sync, toolbar, view } = renderProofDocument({
      fake,
      onCommit: () => commits++,
    });
    try {
      await sync();
      act(() => status("connected"));
      await waitFor(() => {
        expect(toolbar.current?.connection).toBe("connected");
        expect(margin.current?.markPlacements.get("comment")?.top).toBe(120);
      });
      await act(frameAndTasks);
      const initialReads = reads;
      header = render(drawHeader(toolbar.current));
      const initialCommits = commits;
      const paragraph = connections[0]?.doc.getXmlFragment("prosemirror").get(0);
      const text = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
      if (!(text instanceof Y.XmlText)) throw new Error("missing fake editor's text");
      for (let n = 0; n < 20; n++) {
        await act(async () => {
          presses++;
          if (source === "pending") {
            pending({ count: presses, kept: 0, readOnly: false, stored: true });
          } else {
            text.insert(text.length, "x");
          }
          await frameAndTasks();
        });
      }
      if (source === "placement") {
        expect(text.toString()).toBe(`The live document${"x".repeat(20)}`);
        expect(reads - initialReads).toBe(20);
      }
      expect(commits - initialCommits).toBeLessThanOrEqual(1);
      if (source === "pending") {
        act(() => status("offline"));
        await waitFor(() => {
          expect(toolbar.current?.connection).toBe("offline");
          expect(toolbar.current?.pending?.read()?.count).toBe(20);
        });
        header.rerender(drawHeader(toolbar.current));
        expect(
          header.getByText("20 edits saved in this browser, not confirmed by Dispatch yet.")
        ).toBeVisible();
      }
    } finally {
      header?.unmount();
      view.unmount();
    }
  }
);

/** One card, stacked against the mark the live editor reports, as each region of the margin
 *  stacks its cards (`useCardStack`). */
function MarkCard({ id }: { id: string }) {
  const { markPlacements } = useMargin();
  const { cardRef, region, topOf } = useCardStack(
    [id],
    (key) => key,
    (key) => reportedPlacement(markPlacements, key)
  );
  return (
    <section aria-label="Cards" ref={region}>
      <div ref={cardRef(id)} style={{ top: `${topOf(id)}px` }}>
        <article aria-label="Card">A card</article>
      </div>
    </section>
  );
}

/** A read of the live editor that finds the mark "comment" `top` px down `root`, in a layout of
 *  its own. */
function markRead(root: HTMLElement, top: number) {
  return {
    blocks: Object.assign(new Map(), { root }),
    layout: {},
    marks: Object.assign(new Map([["comment", { pos: 5, top }]]), { root }),
    readEveryBlock: false,
  };
}

/**
 * Draws a card stacked against the mark "comment", which the live editor's reader finds 120 px
 * down the editor's box. The box stands 380 px down the page and the card's region 100 px, so the
 * card stands at 400 px. The page has a font set, which the unit DOM has none of. It answers once
 * the host has handed the editor its references, so that what the host does at the mount reads
 * no place a row moves afterwards.
 */
async function drawCardBesideMark() {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  let editorTop = 380;
  const box = (top: number) =>
    ({ bottom: top, height: 0, left: 0, right: 0, top, width: 0, x: 0, y: top }) as DOMRect;
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    root.getBoundingClientRect = () => box(editorTop);
    const editor = fake.editors.at(-1);
    if (editor !== undefined) editor.placements = markRead(root, 120);
    return handle;
  };
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    return box(this.getAttribute("aria-label") === "Cards" ? 100 : 0);
  });
  const sizes = installResizeObserver();
  const fonts = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fonts });
  const { editors, margin, status, sync, view } = renderProofDocument({
    beside: <MarkCard id="comment" />,
    fake,
  });
  const cleanup = () => {
    view.unmount();
    Reflect.deleteProperty(document, "fonts");
    sizes.restore();
    rect.mockRestore();
  };
  try {
    await sync();
    act(() => status("connected"));
    const card = (await screen.findByRole("article", { name: "Card" })).parentElement;
    await waitFor(() => expect(card?.style.top).toBe(`${380 + 120 - 100}px`));
    await waitFor(() => expect(editors[0]?.references).toBeTruthy());
    await act(frameAndTasks);
    const editor = editors[0];
    if (card === null || editor === undefined) throw new Error("the document drew no card");
    const moveEditor = (top: number) => {
      editorTop = top;
    };
    return { card, cleanup, editor, fonts, margin, moveEditor, sizes };
  } catch (error) {
    cleanup();
    throw error;
  }
}

// A read whose layout is unchanged publishes nothing and has the margin's stacks place their
// cards again (`placementsRead`): the editor's box, which each placement is measured from, can
// move while every placement stays the same, and the card follows that box.
test("a read with an unchanged layout moves a card after its editor's box moves", async () => {
  const { card, cleanup, editor, margin, moveEditor, sizes } = await drawCardBesideMark();
  try {
    const published = margin.current?.markPlacements;
    const layout = editor.placements?.layout;
    if (layout === undefined) throw new Error("the editor read no places");
    // Content above the editor moves its box down the page. The editor's next read, at a resize
    // of its root, finds its layout as it was.
    moveEditor(440);
    editor.placements = { ...markRead(editor.root, 120), layout };
    sizes.resize(editor.root);
    await act(frameAndTasks);
    expect(card.style.top).toBe(`${440 + 120 - 100}px`);
    expect(margin.current?.markPlacements).toBe(published);
  } finally {
    cleanup();
  }
});

// A block that changes size with no edit - a fold, which is the reader's own, a picture that
// loads, a decision the caret enters - moves the marks below it, and where the document is
// shorter than the editor's minimum height it resizes no root. The editor's watch of its blocks
// reports that block's resize, which tells the reader the block moved.
test("a card moves to the read after a block of the editor resizes, with no edit", async () => {
  const { card, cleanup, editor } = await drawCardBesideMark();
  try {
    await act(async () => {
      editor.placements = markRead(editor.root, 180);
      for (const onMoved of editor.placementWatches) onMoved();
      await frameAndTasks();
    });
    expect(card.style.top).toBe(`${380 + 180 - 100}px`);
  } finally {
    cleanup();
  }
});

// A face that arrives can move a mark to another line inside a block whose box keeps its size,
// which no block's resize reports.
test("a card moves to the read after the page's fonts load, with no resize and no edit", async () => {
  const { card, cleanup, editor, fonts } = await drawCardBesideMark();
  try {
    editor.movedPlacements = markRead(editor.root, 180);
    await act(async () => {
      fonts.dispatchEvent(new Event("loadingdone"));
      await frameAndTasks();
    });
    expect(card.style.top).toBe(`${380 + 180 - 100}px`);
  } finally {
    cleanup();
  }
});

// A title the host has the editor draw in place of a reference's words changes no document, and
// can move a mark to another line inside a block whose box keeps its size.
test("a card moves to the read after the host hands the editor new reference targets", async () => {
  const { card, cleanup, editor } = await drawCardBesideMark();
  try {
    editor.movedPlacements = markRead(editor.root, 180);
    act(() => {
      editor.references?.onKeys([{ key: "CORE-2", mention: false }]);
    });
    await waitFor(() => expect(editor.references?.targets.get("CORE-2")).toBeTruthy());
    await act(frameAndTasks);
    expect(card.style.top).toBe(`${380 + 180 - 100}px`);
  } finally {
    cleanup();
  }
});

test.each(["block offsets", "ordered blocks", "read watermark", "version list"] as const)(
  "another version does not commit React for unchanged %s presentation",
  async (source) => {
    const queryClient = createQueryClient();
    const readKey = ["document-read", artifact.id];
    const blockKey = ["artifact", artifact.id, "blocks"];
    const artifactKey = ["artifact", artifact.id];
    const blocks = Array.from({ length: 10_000 }, (_, i) => ({
      from: i * 6,
      id: `b${i}`,
      references: { asks: 0, comments: i === 0 ? 1 : 0 },
      to: i * 6 + 5,
      type: "paragraph",
    }));
    queryClient.setQueryData(readKey, {
      artifact_id: artifact.id,
      read_at: null,
      version: source === "ordered blocks" ? 1 : null,
    });
    queryClient.setQueryData(["references", "to", "dispatch://CORE-1/spec", "part_of"], {
      edges: [],
    });
    queryClient.setQueryData(blockKey, blocks);
    queryClient.setQueryData(artifactKey, artifact);
    let commits = 0;
    const { editors, sync, view } = renderProofDocument({
      queryClient,
      onCommit: () => commits++,
    });
    try {
      await sync();
      await waitFor(() => expect(editors).toHaveLength(1));
      await act(frameAndTasks);
      const initialCommits = commits;
      for (let i = 1; i <= 20; i++) {
        await act(async () => {
          if (source === "version list") {
            queryClient.setQueryData(artifactKey, { ...artifact, name: `spec-${i}.md` });
          } else if (source !== "read watermark") {
            queryClient.setQueryData(
              blockKey,
              blocks.map((block) => ({ ...block, from: block.from + i, to: block.to + i }))
            );
          } else {
            queryClient.setQueryData(readKey, {
              artifact_id: artifact.id,
              read_at: "2026-09-09T00:00:00Z",
              version: i,
            });
          }
          await frameAndTasks();
        });
      }
      expect(commits - initialCommits).toBeLessThanOrEqual(1);
    } finally {
      view.unmount();
    }
  }
);

/** Presses Control+Alt+M on `target` through the application's registry, as `KeymapProvider`'s
 *  window listener does, and answers whether a binding claimed it. */
function pressCommentChord(target: Element): boolean {
  const event = new KeyboardEvent("keydown", {
    altKey: true,
    bubbles: true,
    cancelable: true,
    code: "KeyM",
    ctrlKey: true,
    key: "m",
  });
  target.dispatchEvent(event);
  appKeymap.handleKeyDown(event);
  return event.defaultPrevented;
}

test("Ctrl+Alt+M comments on the selection while the editor has focus, and nowhere else", async () => {
  const { editors, rerender, sync, view } = renderProofDocument();
  const composer = document.body.appendChild(document.createElement("textarea"));

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const editor = editors[0];
    if (editor === undefined) throw new Error("no editor");
    expect(
      appKeymap.describe().filter((entry) => entry.id === "comment-on-selection")
    ).toMatchObject([{ keys: ["$mod+Alt+m"], label: "Comment on selection", scope: "document" }]);
    editor.root.contentEditable = "true";
    editor.root.tabIndex = 0;
    editor.root.focus();

    // A caret, not a selection: the bar offers no Comment, so neither does the chord.
    expect(pressCommentChord(editor.root)).toBe(false);
    editor.selectionEmpty = false;
    expect(pressCommentChord(editor.root)).toBe(true);
    expect(editor.commented).toBe(1);

    // Focus in a comment composer: the key is the composer's, and the chord does nothing.
    composer.focus();
    expect(pressCommentChord(composer)).toBe(false);
    expect(editor.commented).toBe(1);

    // A closed issue's document is read-only and cannot hold focus, so the chord stays out of it;
    // the bar's own Comment is how a reader comments there.
    editor.root.focus();
    rerender({ isClosed: true });
    expect(pressCommentChord(editor.root)).toBe(false);
    expect(editor.commented).toBe(1);
  } finally {
    composer.remove();
    view.unmount();
  }
  expect(appKeymap.describe().some((entry) => entry.id === "comment-on-selection")).toBe(false);
});

test("the page's editor takes edits and publishes presence", async () => {
  const page = renderProofDocument();
  try {
    await page.sync();
    await waitFor(() => expect(page.editors).toHaveLength(1));
    expect(page.editors[0]?.options).toMatchObject({
      access: "edit",
      awareness: page.connections[0]?.awareness,
    });
    expect(page.editors[0]?.access).toBe("edit");
  } finally {
    page.view.unmount();
  }
});

test("the page writes a dispatch-search highlight for a routed term", async () => {
  const { highlights, restore } = installCssHighlights();

  try {
    const page = renderProofDocument({
      fake: fakeDocumentRuntime({ text: "The astrolabe reads altitude." }),
      highlightTerm: "astrolabe",
    });
    try {
      await page.sync();
      await waitFor(() =>
        expect(highlights.get("dispatch-search")?.ranges.map(String)).toEqual(["astrolabe"])
      );
    } finally {
      page.view.unmount();
    }
  } finally {
    restore();
  }
});

/** A block id as the editor mints one, and the first eight characters of it, which is how a
 *  person or an agent writes it short. */
const WHOLE_BLOCK = "2a7f1c90-7d5e-4a21-9b3c-6f0e5d4c3b2a";
const OTHER_BLOCK = "2a7f1c90-0000-4000-8000-000000000000";
const SHORT_BLOCK = "2a7f1c90";

/** The fake editor draws no blocks of its own, so a test that links to one draws them: these
 *  are the `[data-block-id]` elements a short id is resolved against and `focusBlock` looks a
 *  whole one up in. */
function runtimeWithBlocks(blockIds: readonly string[]): FakeDocumentRuntime {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const createEditor = fake.runtime.createEditor;
  return {
    ...fake,
    runtime: {
      ...fake.runtime,
      createEditor: async (root, options) => {
        const handle = await createEditor(root, options);
        root.innerHTML = blockIds.map((id) => `<p data-block-id="${id}">a block</p>`).join("");
        return handle;
      },
    },
  };
}

test("ProofDocument focuses the whole block a hash names short and replaces the address with it", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", `#b-${SHORT_BLOCK}`);
  const entries = window.history.length;
  const { editors, sync, view } = renderProofDocument({ fake: runtimeWithBlocks([WHOLE_BLOCK]) });

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK]));
    // The address carries the whole id from here on, and it replaced the short one rather than
    // leaving a second entry in the reader's history.
    expect(window.location.hash).toBe(`#b-${WHOLE_BLOCK}`);
    expect(window.history.length).toBe(entries);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

test("ProofDocument focuses a whole block id as written, resolving nothing against the document", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", `#b-${WHOLE_BLOCK}`);
  // No block of this document is drawn: a whole id is focused as the hash wrote it, as it was
  // before a short one could be written.
  const { editors, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK]));
    expect(window.location.hash).toBe(`#b-${WHOLE_BLOCK}`);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

test("ProofDocument focuses nothing for a short block id two blocks of the document carry", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", `#b-${SHORT_BLOCK}`);
  const { editors, sync, view } = renderProofDocument({
    fake: runtimeWithBlocks([WHOLE_BLOCK, OTHER_BLOCK]),
  });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    // Two blocks start with it, so it names neither; the address stays as the reader wrote it.
    expect(editors[0]?.focusedBlocks).toEqual([]);
    expect(window.location.hash).toBe(`#b-${SHORT_BLOCK}`);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

// INFRA-869: a `#id` names a question of the text's own document, so a reader who follows one
// from the margin stays on the page already open. The editor binds once; the block focus
// follows the address from then on.
test("a hash change on the page already open focuses the block it names, whole and short", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", "/");
  const { connections, editors, sync, view } = renderProofDocument({
    fake: runtimeWithBlocks([WHOLE_BLOCK]),
  });

  const follow = async (fragment: string) => {
    await act(async () => {
      window.history.replaceState(null, "", fragment);
      window.dispatchEvent(new Event("hashchange"));
    });
  };

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    // The page was opened at no block, so the bind focused none.
    expect(editors[0]?.focusedBlocks).toEqual([]);

    await follow(`#b-${WHOLE_BLOCK}`);
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK]));

    // A short id names the one block of this document it starts, and the address carries the
    // whole one from then on.
    await follow(`#b-${SHORT_BLOCK}`);
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK, WHOLE_BLOCK]));
    expect(window.location.hash).toBe(`#b-${WHOLE_BLOCK}`);

    // One editor on one connection throughout: following the address binds nothing again.
    expect(editors).toHaveLength(1);
    expect(connections).toHaveLength(1);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});
