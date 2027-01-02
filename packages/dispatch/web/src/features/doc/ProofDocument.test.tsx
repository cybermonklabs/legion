import { beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  ArtifactText,
  Ask,
  IssueDetails,
  IssueReferenceSummary,
  ReferenceTarget,
  Version,
} from "@legion/contracts";
import { type EditorView, type ProseMirrorNode, Schema, Y } from "@legion/proof-editor/testing";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { Link } from "react-router-dom";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { expectNothingActsAtOnce, noAnswer, refusal } from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { savePriority } from "../../__tests__/save-priority";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { trackQueryFetches } from "../../api/query-refresh";
import { heldSends } from "../conversation/held-sends";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { marginComposeSendKey } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { appKeymap } from "../shell/keymap";
import { colorForLogin } from "./connection";
import { type CreateEditor, createEditor, type EditorHandle } from "./editor";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "./ProofDocument";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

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

test("ProofDocument builds its editor once its connection has the whole document, not while the document still arrives", async () => {
  const fake = fakeDocumentRuntime();
  let builds = 0;
  const counted: CreateEditor = (root, options) => {
    builds += 1;
    return createEditor(root, options);
  };
  const { callbacks, connections, view } = renderProofDocument({
    fake: { ...fake, runtime: { ...fake.runtime, createEditor: counted } },
  });

  try {
    await waitFor(() => expect(connections).toHaveLength(1));
    const arriving = connections[0];
    if (arriving === undefined) throw new Error("the document opened no connection");
    withParagraphs(arriving.doc, 3);
    await act(async () => {
      callbacks[0]?.onAdmission(false);
      callbacks[0]?.onStatus("connected");
      await settle();
    });
    const article = within(view.container).getByRole("article");
    expect(builds, "the editors built before the whole document is there").toBe(0);
    expect(article.querySelectorAll(".ProseMirror")).toHaveLength(0);

    act(() => callbacks[0]?.onSynced());
    await waitFor(() => expect(article.getAttribute(DOCUMENT_DRAWN_ATTRIBUTE)).toBe("true"));
    expect(builds, "the editors built once it is there").toBe(1);
    expect(article.querySelectorAll(".ProseMirror")).toHaveLength(1);
    expect(article.textContent).toContain("Paragraph 2.");
  } finally {
    view.unmount();
  }
});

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
    expect(torn.awareness.getLocalState()?.user).toBeUndefined();
    expect(next.awareness.getLocalState()?.user).toMatchObject({ name: "alice" });
    expect(next.doc.getXmlFragment("prosemirror").toString()).toContain("Typed. Paragraph 0.");
  } finally {
    lastBatches.resolve();
    view.unmount();
  }
});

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

test("a read of the document asked before a version is named does not take the version back off the list", async () => {
  const user = userEvent.setup();
  const queryClient = createQueryClient();
  const before = Promise.withResolvers<Artifact>();
  const getArtifact = spyOn(api, "getArtifactWithVersions")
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
    getArtifact.mockResolvedValueOnce({ ...artifact, versions: [named] });
    await act(async () => {
      answer.resolve(named);
      await settle();
    });
    await waitFor(() => expect(toolbar.current?.versions).toEqual([named]));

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
  class TestHighlight {
    readonly ranges: Range[];

    constructor(...ranges: Range[]) {
      this.ranges = ranges;
    }
  }
  const styleApi = window as unknown as {
    CSS?: { highlights?: Map<string, TestHighlight> };
    Highlight?: typeof TestHighlight;
  };
  const originalCss = Object.getOwnPropertyDescriptor(styleApi, "CSS");
  const originalHighlight = Object.getOwnPropertyDescriptor(styleApi, "Highlight");
  const highlights = new Map<string, TestHighlight>();
  Object.defineProperties(styleApi, {
    CSS: { configurable: true, value: { highlights } },
    Highlight: { configurable: true, value: TestHighlight },
  });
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
    if (originalHighlight === undefined) {
      delete styleApi.Highlight;
    } else {
      Object.defineProperty(styleApi, "Highlight", originalHighlight);
    }
    if (originalCss === undefined) {
      delete styleApi.CSS;
    } else {
      Object.defineProperty(styleApi, "CSS", originalCss);
    }
  }
});

test("ProofDocument opens a hover card for a dispatch:// link in the live editor and navigates in-app", async () => {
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
    referenced_by_count: null,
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
    act(() => {
      root.innerHTML =
        '<p><a href="" data-dispatch-href="dispatch://CORE-1">dispatch://CORE-1</a></p>';
    });
    const anchor = root.querySelector("a");
    if (anchor === null) throw new Error("anchor missing");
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

    const openLink = editors[0]?.options.openLink;
    if (openLink === undefined) throw new Error("editor received no link opener");
    act(() => openLink("dispatch://CORE-1", { newTab: false, source: anchor }));
    expect(within(view.container).getByTestId("current-route").textContent).toBe("/issues/CORE-1");
  } finally {
    getIssue.mockRestore();
    view.unmount();
  }
});

test("ProofDocument opens an explicit link to a long-named document in-app", async () => {
  const slug = "a".repeat(2683);
  const { editors, sync, view } = renderProofDocument();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const openLink = editors[0]?.options.openLink;
    if (openLink === undefined) throw new Error("editor received no link opener");
    act(() => openLink(`dispatch://CORE-1/artifact/${slug}`, { newTab: false }));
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
      expect(toolbar.current?.pending).toEqual({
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
  const { margin, pending, placed, sync, view } = renderProofDocument();

  try {
    await sync();
    await placed();
    const bridge = margin.current?.documentBridge;
    if (bridge === undefined) throw new Error("expected a registered document");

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
    await act(() => waiting);
    expect(answered).toBe(true);

    act(() =>
      pending({
        count: 1,
        readOnly: true,
        kept: 0,
        stored: true,
      })
    );
    await act(() => bridge.whenSent(0));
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
  queryClient.setQueryData(["artifact", artifact.id, "version", 1], {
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
  queryClient.setQueryData(["artifact", artifact.id, "version", 1], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Use SQLite",
    named: false,
    number: 1,
    summary: null,
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const { sync, view } = renderProofDocument({ document, queryClient, showDiff: true, version: 1 });

  try {
    await sync();
    await waitFor(() => {
      const diff = within(view.container).getByTestId("change-view");
      expect(diff.querySelector("del")?.textContent).toBe("SQLite");
      expect(diff.querySelector("ins")?.textContent).toBe("Postgres");
    });
  } finally {
    view.unmount();
  }
});

test.each([
  {
    compared: false,
    current: "gets no answer before it was ever loaded",
    fails: noAnswer,
    loaded: false,
    says: "Could not load the current text of spec.md.",
  },
  {
    compared: true,
    current: "gets no answer after it was loaded",
    fails: noAnswer,
    loaded: true,
    says: "Could not refresh this comparison. Showing what was last loaded.",
  },
  {
    compared: false,
    current: "is refused after it was loaded",
    fails: refusal,
    loaded: true,
    says: "Could not load the current text of spec.md.",
  },
  { compared: false, current: "is still out", loaded: false, says: "Loading version…" },
  { compared: true, current: "has its answer", loaded: true },
])(
  "ProofDocument compares a version with the current text only while that text can be shown: its read $current",
  async ({ compared, fails, loaded, says }) => {
    const textKey = ["artifact", artifact.id, "text"];
    const current = (markdown: string): ArtifactText => ({
      markdown,
      token: "sha256:current",
      unsettled: false,
      version: 2,
    });
    const queryClient = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
    const older = {
      authors: [],
      created_at: "2026-09-09T00:00:00Z",
      markdown: "Use SQLite",
      named: false,
      number: 1,
      summary: null,
    };
    queryClient.setQueryData(["artifact", artifact.id, "version", 1], older);
    const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue(older);
    const answer = Promise.withResolvers<ArtifactText>();
    const getArtifactText = spyOn(api, "getArtifactText");
    if (loaded) getArtifactText.mockResolvedValue(current("Use Postgres"));
    else if (fails === undefined) getArtifactText.mockReturnValue(answer.promise);
    else getArtifactText.mockRejectedValue(fails());
    const { view } = renderProofDocument({
      queryClient,
      showDiff: true,
      version: 1,
      wrapPage: (document) => <main>{document}</main>,
    });
    const page = within(view.container);
    const comparison = () => page.queryByTestId("change-view")?.textContent ?? "none";
    const notes = () =>
      page.queryAllByText(/^(Could not (load|refresh)|Loading) /).map((note) => note.textContent);
    try {
      if (loaded) await waitFor(() => expect(comparison()).toBe("Use SQLitePostgres"));
      if (loaded && fails !== undefined) {
        getArtifactText.mockRejectedValue(fails());
        await act(() => queryClient.refetchQueries({ queryKey: textKey }));
      }
      const ended = loaded || fails !== undefined ? "idle" : "fetching";
      await waitFor(() => expect(queryClient.getQueryState(textKey)?.fetchStatus).toBe(ended));
      expect(comparison()).toBe(compared ? "Use SQLitePostgres" : "none");
      expect(notes()).toEqual(says === undefined ? [] : [says]);

      if (says === undefined) return;
      if (fails !== undefined) {
        getArtifactText.mockClear();
        getArtifactText.mockReturnValue(answer.promise);
        if (fails === refusal) {
          expect(page.queryByRole("button", { name: "Retry" })).toBeNull();
          act(() => void queryClient.refetchQueries({ queryKey: textKey }));
        } else {
          await pressHeld(userEvent.setup(), page.getByRole("button", { name: "Retry" }), {
            name: "Retry",
            sent: () => getArtifactText.mock.calls.length,
          });
        }
        expect(notes()).toEqual([says]);
      }
      await act(async () => answer.resolve(current("Use MySQL")));
      await waitFor(() => expect(comparison()).toBe("Use SQLiteMySQL"));
      expect(notes()).toEqual([]);
      if (fails !== noAnswer) return;
      await afterFrameAndTasks();
      expectNothingActsAtOnce();
    } finally {
      view.unmount();
      queryClient.clear();
      getArtifactText.mockRestore();
      getArtifactVersion.mockRestore();
    }
  }
);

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
    expect(
      await within(view.container).findByText(`Could not load version 1 of ${artifact.name}.`)
    ).toBeInTheDocument();
    expect(within(view.container).queryByTestId("version-view")).not.toBeInTheDocument();
    expect(within(view.container).queryByText("Loading version…")).not.toBeInTheDocument();
    expect(within(view.container).queryByTestId("change-view")).not.toBeInTheDocument();
    expect(getArtifactVersion).toHaveBeenCalledWith(artifact.id, 1);
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("ProofDocument shows the current document when Version changes back to Current", async () => {
  const queryClient = createQueryClient();
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  queryClient.setQueryData(["artifact", artifact.id, "version", 1], {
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

test("the block reference gutter filters the margin and focuses its block, and stays with the focus on it when a later read of the blocks is refused", async () => {
  const user = userEvent.setup();
  const queryClient = createQueryClient();
  trackQueryFetches(queryClient);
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
    const references = await within(view.container).findByRole("button", {
      name: "2 references on block",
    });
    await user.click(references);
    expect(editors[0]?.focusedBlocks).toEqual(["block-1"]);
    expect(margin.current?.blockFilterId).toBe("block-1");

    const refused = spyOn(api, "getArtifactBlocks").mockRejectedValue(refusal());
    try {
      act(() => references.focus());
      await act(() =>
        queryClient.refetchQueries({ queryKey: ["artifact", artifact.id, "blocks"] })
      );
      expect(refused).toHaveBeenCalled();
      expect(references).toHaveFocus();
    } finally {
      refused.mockRestore();
    }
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
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    expect(editors[0]?.focusedBlocks).toEqual(["block-1"]);
  } finally {
    view.unmount();
  }
});

test("a focus in the editor reveals its target until a run has found it, and its re-runs after that do not", async () => {
  const { editors, margin, sync, view } = renderProofDocument();
  const sizes = installResizeObserver();

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const editor = editors[0];
    if (editor === undefined) throw new Error("expected an editor");
    let height = 100;
    editor.root.getBoundingClientRect = () => ({ height, top: 0 }) as DOMRect;
    const grow = async () => {
      height += 50;
      sizes.resize(editor.root);
      const frame = Promise.withResolvers<void>();
      requestAnimationFrame(() => frame.resolve());
      await act(() => frame.promise);
    };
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
    new ApiError(404, { error: "version not found" })
  );
  const { view } = renderProofDocument({ version: 9 });

  try {
    await within(view.container).findByText("No version 9 of spec.md.");
    expect(
      within(view.container).getByRole("link", { name: "View current version" })
    ).toHaveAttribute("href", "/issues/CORE-1/spec");
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("an older version that Dispatch refuses after a save hands the focus of a control in it to View current version", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(noAnswer());
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { view } = renderProofDocument({ queryClient, version: 9 });
  try {
    const retry = await within(view.container).findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await savePriority(queryClient);
    getArtifactVersion.mockRejectedValue(new ApiError(404, { error: "version not found" }));
    await act(() => queryClient.refetchQueries({ type: "active" }));
    const current = await within(view.container).findByRole("link", {
      name: "View current version",
    });
    await waitFor(() => expect(current).toHaveFocus());
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
    stopFocusFixup();
  }
});

test("an older version keeps its text, with Retry, when its read gets no answer, and goes when Dispatch refuses it", async () => {
  const text = {
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "The barges leave at dawn.",
    named: false,
    number: 1,
    summary: null,
  };
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue(text);
  const { view } = renderProofDocument({ queryClient, version: 1 });
  const page = within(view.container);
  const readAgain = () =>
    act(() => queryClient.refetchQueries({ queryKey: ["artifact", artifact.id, "version", 1] }));
  try {
    await page.findByTestId("version-view");

    getArtifactVersion.mockRejectedValue(noAnswer());
    await readAgain();
    expect(page.getByTestId("version-view")).toBeInTheDocument();
    expect(page.queryByText("No version 1 of spec.md.")).toBeNull();
    page.getByText("Could not refresh version 1. Showing what was last loaded.");
    getArtifactVersion.mockResolvedValue(text);
    await userEvent.setup().click(page.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(page.queryByText(/Could not refresh version 1/)).toBeNull());
    expect(page.getByTestId("version-view")).toBeInTheDocument();

    getArtifactVersion.mockRejectedValue(new ApiError(404, { error: "version not found" }));
    await readAgain();
    expect(page.getByText("No version 1 of spec.md.")).toBeInTheDocument();
    expect(page.queryByTestId("version-view")).toBeNull();
  } finally {
    view.unmount();
    getArtifactVersion.mockRestore();
  }
});

test("an older version whose first read gets no answer says so, with Retry, and not that there is no such version", async () => {
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(noAnswer());
  const { view } = renderProofDocument({ version: 1 });
  try {
    await within(view.container).findByText("Could not load version 1 of spec.md.");
    expect(within(view.container).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(within(view.container).queryByText("No version 1 of spec.md.")).toBeNull();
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
    if (compose?.open?.anchor === undefined) throw new Error("expected an open anchored compose");
    return { anchor: compose.open.anchor, kind: compose.open.kind, seq: compose.seq };
  };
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
          placement: "apart",
          quote: "brown\nfox",
          to: 16,
        })
      );
      void ask.catch(() => {});
    });
    if (ask === undefined) {
      throw new Error("The ask action did not return a promise.");
    }
    const asked = margin.current?.composes.get(artifact.id)?.open;
    expect(asked?.kind).toBe("ask");
    expect(asked?.anchor).toEqual({
      apart: true,
      artifact: artifact.id,
      mark_id: "m-11",
      quote: "brown\nfox",
    });
    act(() => margin.current?.cancelCompose(artifact.id, openCompose().seq));
    await expect(ask).rejects.toThrow("composer closed");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

test("the caret of a comment on several cells goes back by its mark alone, and that of another comment by its place", async () => {
  const fake = fakeDocumentRuntime({ text: "brown fox" });
  const createEditor = fake.runtime.createEditor;
  const placements: unknown[] = [];
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    handle.focusComment = ({ placement }) => void placements.push(placement);
    return handle;
  };
  const { editors, margin, sync, view } = renderProofDocument({ fake });
  const placement = { blockId: "b-1", prefix: "", readings: 1, suffix: " fox" };

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    const bridge = margin.current?.documentBridge;
    const at = { artifact: artifact.id, mark_id: "m-9", quote: "brown" };
    bridge?.focusComment?.({ ...at, apart: true });
    bridge?.focusComment?.({ ...at, placement });
    expect(placements).toEqual(["apart", placement]);
  } finally {
    view.unmount();
  }
});

test("a closed document's Comment opens a quote composer with no mark, which posts the quote and its occurrence", async () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      paragraph: { content: "text*", group: "block" },
      text: {},
    },
  });
  const document = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("brown fox brown")]),
  ]);
  const fake = fakeDocumentRuntime({ text: "brown fox brown" });
  const removed: string[] = [];
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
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
    const cancelledAnchor = compose?.open?.anchor;
    if (cancelledAnchor === undefined) throw new Error("expected an open anchored compose");
    expect(cancelledAnchor.mark_id).toBeUndefined();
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

test("a closed document's Comment on a selection with no text to quote says so and opens no composer", async () => {
  const schema = new Schema({
    nodes: {
      doc: { content: "paragraph+" },
      image: { group: "inline", inline: true },
      paragraph: { content: "inline*", group: "block" },
      text: { group: "inline" },
    },
  });
  const document = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("brown "), schema.node("image")]),
  ]);
  const fake = fakeDocumentRuntime({ text: "brown " });
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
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

test("a highlight click focuses its margin item and hover does not redraw the document", async () => {
  const queryClient = createQueryClient();
  const normalise = spyOn(queryClient, "defaultQueryOptions");
  const documentReads = () =>
    normalise.mock.calls.filter(
      ([options]) => options.queryKey[0] === "artifact" && options.queryKey[1] === artifact.id
    ).length;
  const { editors, margin, sync, view } = renderProofDocument({ queryClient });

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
    expect(documentReads()).toBeGreaterThan(0);
    normalise.mockClear();

    act(() => onMarkHover("m-9"));
    expect(margin.current?.hoveredMarkId).toBe("m-9");
    act(() => onMarkHover(null));
    expect(margin.current?.hoveredMarkId).toBeUndefined();
    expect(documentReads()).toBe(0);

    act(() => margin.current?.documentBridge?.focusMark("m-9"));
    expect(editors[0]?.focused).toEqual(["m-9"]);
  } finally {
    view.unmount();
    normalise.mockRestore();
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
  const schema = new Schema({
    marks: {
      dispatchAsk: { attrs: { by: {}, id: {} } },
      proofComment: { attrs: { by: {}, id: {} } },
    },
    nodes: {
      doc: { content: "paragraph+" },
      paragraph: { content: "inline*", group: "block" },
      text: { group: "inline" },
    },
  });
  const comment = schema.marks.proofComment.create({ by: "alice", id: "c-1" });
  const ask = schema.marks.dispatchAsk.create({ by: "bob", id: "a-1" });
  const initialDocument = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("The "), schema.text("quick", [comment])]),
  ]);
  const changedDocument = schema.node("doc", undefined, [
    schema.node("paragraph", undefined, [schema.text("The "), schema.text("quick", [ask])]),
  ]);
  const fake = fakeDocumentRuntime({ text: "The live document" });
  let editorState: { doc: ProseMirrorNode } | undefined;
  const createEditor = fake.runtime.createEditor;
  fake.runtime.createEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    editorState = handle.view.state as unknown as { doc: ProseMirrorNode };
    editorState.doc = initialDocument;
    handle.markOffsets = () =>
      new Map([
        ["c-1", 40],
        ["a-1", 72],
      ]);
    return handle;
  };
  const { connections, editors, margin, sync, view } = renderProofDocument({ fake });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    await waitFor(() =>
      expect(margin.current?.markPlacements.get("c-1")).toEqual({ pos: 5, top: 40 })
    );

    if (editorState === undefined) {
      throw new Error("The editor state was not captured.");
    }
    editorState.doc = changedDocument;
    act(() => connections[0]?.doc.getXmlFragment("prosemirror").delete(0, 1));
    await waitFor(() => {
      expect(margin.current?.markPlacements.get("c-1")).toBeUndefined();
      expect(margin.current?.markPlacements.get("a-1")).toEqual({ pos: 5, top: 72 });
    });
  } finally {
    view.unmount();
  }
});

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

    expect(pressCommentChord(editor.root)).toBe(false);
    editor.selectionEmpty = false;
    expect(pressCommentChord(editor.root)).toBe(true);
    expect(editor.commented).toBe(1);

    composer.focus();
    expect(pressCommentChord(composer)).toBe(false);
    expect(editor.commented).toBe(1);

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

const openDecision: Ask = {
  anchor: null,
  answer: null,
  author: { id: "01a086ad", kind: "session", origin: { session_title: "Architect for CORE-1" } },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "ship_it",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ label: "Ship" }, { label: "Hold" }],
  question: "Should we ship?",
  state: "open",
  urgency: "high",
};

test("a pane's editor is read-only and publishes no presence, where the page's takes edits and does", async () => {
  const pane = renderProofDocument({ surface: "pane" });
  try {
    await pane.sync();
    await waitFor(() => expect(pane.editors).toHaveLength(1));
    expect(pane.editors[0]?.options).toMatchObject({ access: "read", awareness: null });
    expect(pane.editors[0]?.access).toBe("read");
  } finally {
    pane.view.unmount();
  }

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

test("a read-only admission and a close each leave a pane read-only", async () => {
  const { admit, editors, rerender, sync, view } = renderProofDocument({ surface: "pane" });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    act(() => admit(false));
    expect(editors[0]?.access).toBe("read");
    act(() => rerender({ isClosed: true }));
    expect(editors[0]?.access).toBe("read");
    act(() => rerender({ isClosed: false }));
    expect(editors[0]?.access).toBe("read");
  } finally {
    view.unmount();
  }
});

test("a pane registers no document with the margin, reports no toolbar and shows no Open-decisions navigator", async () => {
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([
    { ...openDecision, last_reply: null },
  ]);
  const paneClient = createQueryClient();
  paneClient.setQueryData(["asks", "CORE-1"], [openDecision]);
  const pane = renderProofDocument({ queryClient: paneClient, surface: "pane" });
  try {
    await pane.sync();
    await waitFor(() => expect(pane.editors).toHaveLength(1));
    expect(pane.margin.current?.documentBridge).toBeUndefined();
    expect(pane.toolbarChanges).toEqual([]);
    expect(
      within(pane.view.container).queryByRole("navigation", { name: "Open decisions" })
    ).not.toBeInTheDocument();
  } finally {
    pane.view.unmount();
  }
  expect(pane.toolbarChanges).toEqual([]);

  const pageClient = createQueryClient();
  pageClient.setQueryData(["asks", "CORE-1"], [openDecision]);
  const page = renderProofDocument({ queryClient: pageClient });
  try {
    await page.sync();
    await waitFor(() => expect(page.margin.current?.documentBridge).toBeDefined());
    expect(page.toolbar.current).not.toBeUndefined();
    expect(
      await within(page.view.container).findByRole("navigation", { name: "Open decisions" })
    ).toBeDefined();
  } finally {
    page.view.unmount();
    listIssueAsks.mockRestore();
  }
});

test("a pane writes no dispatch-search highlight, where the page writes one for the same term", async () => {
  class TestHighlight {
    readonly ranges: Range[];

    constructor(...ranges: Range[]) {
      this.ranges = ranges;
    }
  }
  const styleApi = window as unknown as {
    CSS?: { highlights?: Map<string, TestHighlight> };
    Highlight?: typeof TestHighlight;
  };
  const originalCss = Object.getOwnPropertyDescriptor(styleApi, "CSS");
  const originalHighlight = Object.getOwnPropertyDescriptor(styleApi, "Highlight");
  const highlights = new Map<string, TestHighlight>();
  Object.defineProperties(styleApi, {
    CSS: { configurable: true, value: { highlights } },
    Highlight: { configurable: true, value: TestHighlight },
  });

  try {
    const pane = renderProofDocument({
      fake: fakeDocumentRuntime({ text: "The astrolabe reads altitude." }),
      highlightTerm: "astrolabe",
      surface: "pane",
    });
    try {
      await pane.sync();
      await waitFor(() => expect(pane.editors).toHaveLength(1));
      pane.rerender({ highlightTerm: "altitude" });
      act(() => pane.connections[0]?.doc.getXmlFragment("prosemirror").delete(0, 1));
      expect(highlights.has("dispatch-search")).toBe(false);
    } finally {
      pane.view.unmount();
    }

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
    if (originalHighlight === undefined) {
      delete styleApi.Highlight;
    } else {
      Object.defineProperty(styleApi, "Highlight", originalHighlight);
    }
    if (originalCss === undefined) {
      delete styleApi.CSS;
    } else {
      Object.defineProperty(styleApi, "CSS", originalCss);
    }
  }
});

test("a pane pushes no document keymap scope and registers no binding of its own", async () => {
  const { editors, sync, view } = renderProofDocument({ surface: "pane" });

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(appKeymap.describe().some((entry) => entry.id === "comment-on-selection")).toBe(false);
  } finally {
    view.unmount();
  }
});

const WHOLE_BLOCK = "2a7f1c90-7d5e-4a21-9b3c-6f0e5d4c3b2a";
const OTHER_BLOCK = "2a7f1c90-0000-4000-8000-000000000000";
const SHORT_BLOCK = "2a7f1c90";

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
  window.history.replaceState({ idx: 3 }, "", `#b-${SHORT_BLOCK}`);
  const entries = window.history.length;
  const { editors, sync, view } = renderProofDocument({ fake: runtimeWithBlocks([WHOLE_BLOCK]) });

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK]));
    expect(window.location.hash).toBe(`#b-${WHOLE_BLOCK}`);
    expect(window.history.length).toBe(entries);
    expect(window.history.state, "the router's own record of the entry").toEqual({ idx: 3 });
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

test("ProofDocument focuses a whole block id as written, resolving nothing against the document", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", `#b-${WHOLE_BLOCK}`);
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
    expect(editors[0]?.focusedBlocks).toEqual([]);
    expect(window.location.hash).toBe(`#b-${SHORT_BLOCK}`);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

test("a link that names the whole block brings a document opened by the short one back to it", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", `#b-${SHORT_BLOCK}`);
  const { editors, sync, view } = renderProofDocument({
    fake: runtimeWithBlocks([WHOLE_BLOCK]),
    wrapPage: (page) => (
      <>
        {page}
        <Link to={`#b-${WHOLE_BLOCK}`}>Source document</Link>
      </>
    ),
  });

  try {
    await sync();
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK]));
    const link = within(view.container).getByRole("link", { name: "Source document" });
    await userEvent.click(link);
    expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK, WHOLE_BLOCK]);
    await userEvent.click(link);
    expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK, WHOLE_BLOCK, WHOLE_BLOCK]);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});

test("a hash change on the page already open focuses the block it names, whole and short", async () => {
  const originalHash = window.location.hash;
  window.history.replaceState(null, "", "/");
  const { connections, editors, sync, view } = renderProofDocument({
    fake: runtimeWithBlocks([WHOLE_BLOCK]),
  });

  const follow = async (fragment: string) => {
    await act(async () => {
      window.history.replaceState(null, "", fragment);
      window.dispatchEvent(new PopStateEvent("popstate"));
      window.dispatchEvent(new Event("hashchange"));
    });
  };

  try {
    await sync();
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.focusedBlocks).toEqual([]);

    await follow(`#b-${WHOLE_BLOCK}`);
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK]));

    await follow(`#b-${SHORT_BLOCK}`);
    await waitFor(() => expect(editors[0]?.focusedBlocks).toEqual([WHOLE_BLOCK, WHOLE_BLOCK]));
    expect(window.location.hash).toBe(`#b-${WHOLE_BLOCK}`);

    expect(editors).toHaveLength(1);
    expect(connections).toHaveLength(1);
  } finally {
    window.history.replaceState(null, "", originalHash || "/");
    view.unmount();
  }
});
