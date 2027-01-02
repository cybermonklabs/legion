import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { AuthenticatedUser, DisplayTree } from "@legion/contracts";
import type { Definition } from "@legion/contracts/dispatch-api-v2";
import type { ChangeDecorations, DocumentJSON } from "@legion/proof-editor";
import { type ProseMirrorNode, Schema } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { comeBackFromAnotherPage } from "../../__tests__/came-back";
import { fileVersion } from "../../__tests__/document-rows";
import { fakeDocumentRuntime, markedText } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { issueSummary } from "../../__tests__/issue-picks";
import { answerRequests } from "../../__tests__/network";
import { fixture } from "../../__tests__/pmdoc-fixtures";
import { ApiError, api } from "../../api/client";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { FORMS, formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { type ChangeBaseline, changeMarksAgainst } from "./change-marks";
import { type CreateEditor, createEditor, type EditorHandle } from "./editor";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema } from "./schema";
import type { ServedAsk } from "./typed-block-drawing";
import { VersionView } from "./VersionView";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

const signedIn: AuthenticatedUser = { event_head: "7", kind: "user", login: "alice" };

function renderVersionView({
  address = "/",
  changeBaseline,
  createEditor,
  definePlace,
  highlight,
  markdown,
  markdownTree,
  whoAmI = signedIn,
}: {
  address?: string;
  changeBaseline?: ChangeBaseline;
  createEditor?: (inner: CreateEditor) => CreateEditor;
  definePlace?: DefinitionPlace;
  highlight: { by: string; id: string; quote: string } | undefined;
  markdown: string;
  markdownTree?: DisplayTree | null;
  whoAmI?: AuthenticatedUser | null;
}) {
  const runtime = fakeDocumentRuntime();
  if (createEditor !== undefined) {
    runtime.runtime = {
      ...runtime.runtime,
      createEditor: createEditor(runtime.runtime.createEditor),
    };
  }
  const queryClient = createQueryClient();
  if (whoAmI !== null) {
    queryClient.setQueryData<AuthenticatedUser>(["whoami"], whoAmI);
  }
  queryClient.setQueryData(["artifact", "artifact-1", "version", 1], {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    markdown,
    markdown_tree: markdownTree === null ? undefined : (markdownTree ?? treeOf(markdown)),
    named: false,
    number: 1,
    summary: null,
  });
  const tree = (
    shown: { by: string; id: string; quote: string } | undefined,
    servedAsk?: (blockId: string) => ServedAsk | undefined
  ) => (
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <VersionView
            artifactId="artifact-1"
            asks={[]}
            changeBaseline={changeBaseline}
            createdAt="2026-09-09T00:00:00Z"
            definePlace={definePlace}
            highlight={shown}
            issueKey="CORE-1"
            keyScope="document"
            owner={undefined}
            servedAsk={servedAsk}
            version={1}
          />
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(highlight));
  const rerender = (shown: { by: string; id: string; quote: string } | undefined) =>
    view.rerender(tree(shown));
  const serve = (servedAsk: (blockId: string) => ServedAsk | undefined) =>
    view.rerender(tree(highlight, servedAsk));
  const setWhoAmI = (user: AuthenticatedUser) => {
    act(() => {
      queryClient.setQueryData<AuthenticatedUser>(["whoami"], user);
    });
  };
  return { ...runtime, queryClient, rerender, serve, setWhoAmI, view };
}

test("VersionView keeps its editor when the parent renders again with an equal highlight, and builds a new one for another comment", async () => {
  jest.useFakeTimers();
  const markdown = "Read the current specification and the older note";
  const { editors, rerender, view } = renderVersionView({
    highlight: { by: "user:alice", id: "comment-1", quote: "current" },
    markdown,
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    rerender({ by: "user:alice", id: "comment-1", quote: "current" });
    rerender({ by: "user:alice", id: "comment-1", quote: "current" });
    await tick(20);
    expect(editors).toHaveLength(1);
    expect(editors[0]?.destroyed).toBe(false);
    expect(editors[0]?.focused).toEqual(["comment-1"]);

    rerender({ by: "user:bob", id: "comment-2", quote: "older" });
    await waitFor(() => expect(editors).toHaveLength(2));
    expect(editors[0]?.destroyed).toBe(true);
    expect(editors[1]?.focused).toEqual(["comment-2"]);
  } finally {
    realClock();
    view.unmount();
  }
});

test("VersionView keeps its editor when the signed-in person is read again with a later event head", async () => {
  jest.useFakeTimers();
  const { editors, setWhoAmI, view } = renderVersionView({
    highlight: undefined,
    markdown: "Read the current specification",
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    setWhoAmI({ ...signedIn, event_head: "12" });
    setWhoAmI({ ...signedIn, event_head: "13" });
    await tick(20);
    expect(editors).toHaveLength(1);
    expect(editors[0]?.destroyed).toBe(false);
  } finally {
    realClock();
    view.unmount();
  }
});

test("VersionView builds its editor when the signed-in person arrives after the version's text", async () => {
  const { editors, setWhoAmI, view } = renderVersionView({
    highlight: undefined,
    markdown: "Read the current specification",
    whoAmI: null,
  });

  try {
    await waitFor(() =>
      expect(
        within(view.container).getByRole("region", { name: "Document version 1" })
      ).toBeDefined()
    );
    expect(editors).toHaveLength(0);

    setWhoAmI(signedIn);
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.options.user.name).toBe("alice");
  } finally {
    view.unmount();
  }
});

test("VersionView renders the version read-only with the highlighted quote focused", async () => {
  const { editors, view } = renderVersionView({
    highlight: { by: "user:alice", id: "comment-1", quote: "current" },
    markdown: "Read the current specification",
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(
      within(view.container).getByRole("region", { name: "Document version 1" })
    ).toBeDefined();
    expect(editors[0]).toMatchObject({ access: "read", focused: ["comment-1"] });
    expect(editors[0]?.markdown).toBeUndefined();
    expect(editors[0]?.root.textContent).toBe("Read the current specification");
    expect(markedText(editors[0]?.documentJSON, "proofComment")).toEqual(["current"]);
    expect(editors[0]?.options.awareness).toBeNull();
  } finally {
    view.unmount();
  }
});

test("VersionView keeps a saved issue query visible where a comment quotes it", async () => {
  const query = "dispatch://issues?label=triage";
  const otherQuery = "dispatch://issues?label=follow-up";
  const issues = [
    { ...issueSummary, labels: ["triage"] },
    {
      ...issueSummary,
      key: "CORE-2",
      labels: ["follow-up"],
      number: 2,
      title: "Compare the notes",
    },
  ];
  answerRequests(
    http.get("/api/v1/me/state", () => Response.json({})),
    http.get("/api/v2/issues", ({ request }) => {
      const params = new URL(request.url).searchParams;
      const label = params.get("label");
      const items = issues.filter((issue) => label !== null && issue.labels.includes(label));
      return Response.json({
        items,
        limit: Number(params.get("limit")),
        offset: Number(params.get("offset")),
        total: items.length,
      });
    })
  );
  const { view } = renderVersionView({
    createEditor: () => createEditor,
    highlight: { by: "user:alice", id: "comment-1", quote: query },
    markdown: `${query}\n\n${otherQuery}`,
  });
  const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  try {
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get() {
        if (this.dataset.testid === "list1-scroll" || this.dataset.testid === "list2-scroll") {
          return 600;
        }
        return height?.get?.call(this) ?? 0;
      },
    });
    const version = within(view.container).getByRole("region", { name: "Document version 1" });
    const body = within(version);
    const table = await body.findByRole("table", { name: "Issues: Label triage table" });
    expect(
      await within(table).findByRole("link", { name: "CORE-1 Review the spec" })
    ).toBeVisible();
    const otherTable = await body.findByRole("table", { name: "Issues: Label follow-up table" });
    expect(
      await within(otherTable).findByRole("link", { name: "CORE-2 Compare the notes" })
    ).toBeVisible();

    const marks = version.querySelectorAll('[data-proof="comment"][data-id="comment-1"]');
    expect(marks).toHaveLength(1);
    const mark = marks[0];
    expect(mark).toHaveTextContent(query);
    expect(mark?.closest("p")).toHaveTextContent(query);
    expect(
      (mark?.compareDocumentPosition(table) ?? 0) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(mark).toBeVisible();

    const otherSource = body.queryByText(otherQuery);
    if (otherSource !== null) expect(otherSource).not.toBeVisible();
  } finally {
    view.unmount();
    if (height === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    else Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
  }
});

test("VersionView's Define names the version it draws", async () => {
  const definition: Definition = {
    agent: { state: "none" },
    artifact_id: "artifact-1",
    ask_id: null,
    calls: null,
    created_at: "2026-10-08T00:00:00Z",
    definitions: [{ links: null, meaning: "What the document says now.", words: "current" }],
    id: "def-1",
    inputs: null,
    person: "alice",
    version: 1,
    words: ["current"],
  };
  const defineWords = spyOn(api, "defineWords").mockResolvedValue(definition);
  const { editors, view } = renderVersionView({
    definePlace: { document: "artifact-1" },
    highlight: undefined,
    markdown: "Read the current specification",
  });
  try {
    await waitFor(() =>
      expect(editors[0]?.root.textContent).toBe("Read the current specification")
    );
    const text = editors[0]?.root.firstChild;
    if (!(text instanceof Text)) throw new Error("the version drew no text");
    const range = document.createRange();
    range.setStart(text, "Read the ".length);
    range.setEnd(text, "Read the current".length);
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    act(() => editors[0]?.options.onDefine?.());
    expect(await within(document.body).findByText("What the document says now.")).toBeTruthy();
    expect(defineWords.mock.calls.map(([input]) => input)).toEqual([
      { document: "artifact-1", version: 1, words: ["current"] },
    ]);
  } finally {
    view.unmount();
    window.getSelection()?.removeAllRanges();
    defineWords.mockRestore();
  }
});

test("VersionView reveals the editor's root once the past version is drawn", async () => {
  const { editors, view } = renderVersionView({
    highlight: undefined,
    markdown: "Read the past specification",
  });

  try {
    await waitFor(() => expect(editors[0]?.documentJSON).toBeDefined());
    expect(editors[0]?.revealed).toBe(true);
    expect(editors[0]?.root.style.display).not.toBe("none");
  } finally {
    view.unmount();
  }
});

for (const cameBack of [false, true]) {
  test(`VersionView ${cameBack ? "leaves the reader where they came back to, not at" : "goes to"} the block its address names`, async () => {
    jest.useFakeTimers();
    const leave = cameBack ? comeBackFromAnotherPage() : undefined;
    const { editors, view } = renderVersionView({
      address: "/#b-block-1",
      highlight: undefined,
      markdown: "Read the past specification",
    });
    try {
      await waitFor(() => expect(editors[0]?.revealed).toBe(true));
      await tick(20);
      expect(editors[0]?.focusedBlocks.includes("block-1")).toBe(!cameBack);
    } finally {
      realClock();
      view.unmount();
      leave?.();
    }
  });
}

for (const [name, stored, unread] of [
  [
    "a text's version is drawn from",
    () => ({
      markdown: "Read the past specification",
      markdown_tree: treeOf("Read the past specification"),
    }),
    0,
  ],
  ["a file's version says that it cannot be drawn after", () => ({}), 1],
] as const) {
  test(`${name} one read, which asks for the version with its text`, async () => {
    const asked: string[] = [];
    const text = stored();
    answerRequests(
      http.get("/api/v2/artifacts/:id", ({ request }) => {
        const { pathname, search } = new URL(request.url);
        asked.push(`${pathname}${search}`);
        return Response.json({ id: "artifact-1", ...text, selected_version: fileVersion(1) });
      })
    );
    const { editors, queryClient, view } = renderVersionView({
      highlight: undefined,
      markdown: "The text before the read",
    });
    const key = ["artifact", "artifact-1", "version", 1];
    try {
      await waitFor(() => expect(editors).toHaveLength(1));
      await act(() => queryClient.resetQueries({ exact: true, queryKey: key }));
      expect(asked).toEqual(["/api/v2/artifacts/artifact-1?include=text&version=1"]);
      await waitFor(() =>
        expect(view.queryAllByText("Could not load this document version.")).toHaveLength(unread)
      );
      expect(view.queryAllByLabelText("Document version 1")).toHaveLength(1 - unread);
      expect(queryClient.getQueryData<object>(key)).toEqual({ ...fileVersion(1), ...text });
    } finally {
      view.unmount();
    }
  });
}

for (const { error, refused } of [
  { error: new ApiError(403, { error: "You no longer see this document." }), refused: true },
  { error: new ApiError(503, { error: "Dispatch could not read the version." }), refused: false },
]) {
  test(`VersionView ${refused ? "draws the refusal in place of the version when Dispatch refuses" : "keeps the version drawn when Dispatch fails"} a later read of it`, async () => {
    const getArtifactVersion = spyOn(api, "getArtifactVersion").mockRejectedValue(error);
    const { editors, queryClient, view } = renderVersionView({
      highlight: undefined,
      markdown: "Read the past specification",
    });
    const key = ["artifact", "artifact-1", "version", 1];
    try {
      await waitFor(() => expect(editors[0]?.documentJSON).toBeDefined());
      await act(() => queryClient.refetchQueries({ exact: true, queryKey: key }));
      expect(getArtifactVersion).toHaveBeenCalledTimes(1);
      expect(queryClient.getQueryState(key)?.status).toBe("error");
      expect(view.queryByLabelText("Document version 1") === null).toBe(refused);
      expect(view.queryByText("Could not load this document version.") === null).toBe(!refused);
    } finally {
      view.unmount();
      getArtifactVersion.mockRestore();
    }
  });
}

test("VersionView renders a typed callout with the manifest the page was built with", async () => {
  const markdown = ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n';
  const markdownTree = treeOf(markdown);
  const { editors, view } = renderVersionView({
    highlight: undefined,
    markdown,
    markdownTree,
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(editors[0]?.options.blockSchema).toBe(compiledBlockSchema);
    expect(editors[0]?.documentJSON).toEqual(markdownTree as DocumentJSON);
  } finally {
    view.unmount();
  }
});

const askSchema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    ask: {
      attrs: {
        answer: { default: undefined },
        answered_at: { default: undefined },
        answered_by: { default: undefined },
        blockId: { default: null },
        invalid: { default: undefined },
        multiple: { default: false },
        selected: { default: undefined },
        state: { default: undefined },
        urgency: { default: "med" },
      },
      content: "paragraph+",
      group: "block",
    },
  },
});

test("VersionView shows the state a version's question records, and the server's only for one that records none, once it is read", async () => {
  const { editors, serve, view } = renderVersionView({
    highlight: undefined,
    markdown: "The saved version",
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    const editor = editors[0];
    if (editor === undefined) throw new Error("the version's editor is missing");
    const nodeViews = editor.viewProps.nodeViews as Record<
      string,
      (node: ProseMirrorNode) => { dom: HTMLElement }
    >;
    const construct = nodeViews.ask;
    if (construct === undefined) throw new Error("the ask node view was not installed");
    const draw = (attrs: Record<string, unknown>) => {
      const frame = document.createElement("div");
      editor.root.append(frame);
      act(() => {
        frame.append(
          construct(
            askSchema.node("ask", attrs, [
              askSchema.node("paragraph", undefined, [askSchema.text("Should we ship?")]),
            ])
          ).dom
        );
      });
      const section = frame.querySelector<HTMLElement>("[data-dispatch-ask-block]");
      if (section === null) throw new Error("the ask block was not drawn");
      return section;
    };
    const answered = draw({
      answer: "Ship it.",
      answered_at: "2026-11-16T09:00:00Z",
      answered_by: "bob",
      blockId: "answered",
      state: "answered",
    });
    const resolved = draw({ blockId: "resolved", state: "resolved" });
    const unrecorded = draw({ blockId: "unrecorded" });
    const wordless = draw({ answered_by: "bob", blockId: "wordless", state: "answered" });
    const shown = (section: HTMLElement) => ({
      answer: section.querySelector("[data-dispatch-ask-answer]")?.textContent ?? null,
      label: section.querySelector("[data-ask-state-label]")?.textContent ?? null,
      stamp: section.getAttribute("data-dispatch-ask-state"),
    });
    const recorded = () => {
      expect(shown(answered)).toEqual({ answer: "Ship it.", label: "Answered", stamp: "answered" });
      expect(answered).toHaveTextContent("Answered by bob");
      expect(shown(resolved)).toEqual({ answer: null, label: "Resolved", stamp: "resolved" });
    };
    await within(unrecorded).findByText("Decision");
    recorded();
    expect(shown(unrecorded)).toEqual({ answer: null, label: null, stamp: null });
    expect(unrecorded).not.toHaveTextContent("Answered by");
    expect(shown(wordless)).toEqual({ answer: null, label: "Answered", stamp: "answered" });
    expect(wordless).toHaveTextContent("Answered by bob");

    serve(() => ({
      rendered: {
        answerText: "Wait a week.",
        answeredAt: "2026-11-17T09:00:00Z",
        answeredBy: "carol",
        copiedFrom: undefined,
        selected: [],
        state: "answered",
      },
    }));
    recorded();
    for (const read of [unrecorded, wordless]) {
      expect(shown(read)).toEqual({
        answer: "Wait a week.",
        label: "Answered",
        stamp: "answered",
      });
      expect(read).toHaveTextContent("Answered by carol");
    }
  } finally {
    view.unmount();
  }
});

test("VersionView reports an ambiguous or missing quote as changed text", async () => {
  const { editors, view } = renderVersionView({
    highlight: { by: "user:alice", id: "comment-1", quote: "o" },
    markdown: "o o",
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    expect(markedText(editors[0]?.documentJSON, "proofComment")).toEqual([]);
    const status = await within(view.container).findByRole("status");
    expect(status.textContent).toBe(
      "Text changed. The selected range no longer exists in this document."
    );
  } finally {
    view.unmount();
  }
});

test("VersionView shows what refused the version instead of an empty document", async () => {
  const { editors, view } = renderVersionView({
    createEditor: (inner) => async (root, options) => {
      const handle = await inner(root, options);
      handle.setDocumentJSON = () => {
        throw new Error("this version cannot be drawn");
      };
      return handle;
    },
    highlight: undefined,
    markdown: "Some version text.",
  });

  try {
    await waitFor(() =>
      expect(within(view.container).getByRole("alert").textContent).toBe(
        "This version could not be rendered: this version cannot be drawn"
      )
    );
    expect(editors[0]?.destroyed).toBe(true);
    expect(within(view.container).getByRole("heading").textContent).toMatch(/^Version 1 · /);
  } finally {
    view.unmount();
  }
});

test("VersionView draws a version whose answer carried no reading from its markdown", async () => {
  const markdown = "The plan **ships** behind a canary.";
  const { editors, view } = renderVersionView({
    highlight: undefined,
    markdown,
    markdownTree: null,
  });

  try {
    await waitFor(() => expect(editors[0]?.markdown).toBe(markdown));
    expect(editors[0]?.documentJSON).toBeUndefined();
    expect(within(view.container).queryByText("Could not load this document version.")).toBeNull();
    expect(within(view.container).getByRole("heading").textContent).toMatch(/^Version 1 · /);
  } finally {
    view.unmount();
  }
});

test("VersionView marks the highlighted quote of a version drawn from its markdown", async () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";
  const { editors, view } = renderVersionView({
    createEditor: (inner) => async (root, options) => {
      const handle: EditorHandle = await inner(root, options);
      const state = handle.view.state as unknown as { doc: ProseMirrorNode };
      state.doc = renderedDocument(markdown);
      return handle;
    },
    highlight: { by: "user:alice", id: "comment-1", quote: "canary" },
    markdown,
    markdownTree: null,
  });

  try {
    await waitFor(() => expect(editors[0]?.documentJSON).toBeDefined());
    expect(editors[0]?.markdown).toBe(markdown);
    expect(markedText(editors[0]?.documentJSON, "proofComment")).toEqual(["canary"]);
    expect(editors[0]?.focused).toEqual(["comment-1"]);
    expect(
      within(view.container).queryByText(
        "Text changed. The selected range no longer exists in this document."
      )
    ).toBeNull();
    expect(within(view.container).queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
  }
});

function renderedDocument(markdown: string): ProseMirrorNode {
  const doc = loadedEngine()?.parse(markdown);
  if (doc === undefined) throw new Error(`the engine rendered nothing for "${markdown}"`);
  return doc;
}

function treeOf(markdown: string): DisplayTree {
  return renderedDocument(markdown).toJSON() as DisplayTree;
}

function baselineOf(markdown: string): ChangeBaseline {
  return { markdown, tree: treeOf(markdown) };
}

function recordMarks(
  doc: ProseMirrorNode,
  drawn: ChangeDecorations[]
): (inner: CreateEditor) => CreateEditor {
  return (inner) => async (root, options) => {
    const handle: EditorHandle = await inner(root, options);
    const state = handle.view.state as unknown as { doc: ProseMirrorNode };
    state.doc = doc;
    handle.setChangeDecorations = (decorations) => drawn.push(decorations);
    return handle;
  };
}

test("VersionView draws the marks its baseline computes over the version it renders", async () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n\nThe end.\n";
  const baseline = "# Plan\n\nThe plan ships behind a flag today.\n\nThe old note.\n\nThe end.\n";
  const drawn: ChangeDecorations[] = [];
  const { view } = renderVersionView({
    changeBaseline: baselineOf(baseline),
    createEditor: recordMarks(renderedDocument(markdown), drawn),
    highlight: undefined,
    markdown,
  });

  try {
    await waitFor(() => expect(drawn).toHaveLength(1));
    const marks = changeMarksAgainst(baselineOf(baseline), renderedDocument(markdown));
    expect(marks.text.length).toBeGreaterThan(0);
    expect(marks.widgets.length).toBeGreaterThan(0);
    expect(drawn[0]).toEqual(marks);
  } finally {
    view.unmount();
  }
});

test("VersionView shows its text only once the marks its baseline computes are drawn", async () => {
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";
  const steps: string[] = [];
  const { view } = renderVersionView({
    changeBaseline: baselineOf("# Plan\n\nThe plan ships behind a flag today.\n"),
    createEditor: (inner) => async (root, options) => {
      const handle: EditorHandle = await inner(root, options);
      (handle.view.state as unknown as { doc: ProseMirrorNode }).doc = renderedDocument(markdown);
      handle.setChangeDecorations = () => steps.push("marks");
      handle.reveal = () => steps.push("text");
      return handle;
    },
    highlight: undefined,
    markdown,
  });

  try {
    await waitFor(() => expect(steps).toHaveLength(2));
    expect(steps).toEqual(["marks", "text"]);
  } finally {
    view.unmount();
  }
});

test("VersionView draws nothing when it is given no baseline", async () => {
  jest.useFakeTimers();
  const markdown = "# Plan\n\nThe plan ships behind a canary today.\n";
  const markdownTree = treeOf(markdown);
  const drawn: ChangeDecorations[] = [];
  const { editors, view } = renderVersionView({
    createEditor: recordMarks(renderedDocument(markdown), drawn),
    highlight: undefined,
    markdown,
    markdownTree,
  });

  try {
    await waitFor(() => expect(editors).toHaveLength(1));
    await tick(20);
    expect(editors[0]?.documentJSON).toEqual(markdownTree as DocumentJSON);
    expect(drawn).toEqual([]);
  } finally {
    realClock();
    view.unmount();
  }
});

for (const { checked, name } of FORMS) {
  test(`VersionView hands its read-only editor the version's tree of ${name} whole, the comment, the ${checked ? "ticked" : "unticked"} box and the block kept`, async () => {
    const tree = formTree(name);
    const before = structuredClone(tree);
    const { editors, view } = renderVersionView({
      highlight: undefined,
      markdown: fixture(name).markdown,
      markdownTree: tree,
    });
    try {
      await waitFor(() => expect(editors[0]?.documentJSON).toBeDefined());
      expect(editors[0]).toMatchObject({ access: "read" });
      expect(editors[0]?.markdown).toBeUndefined();
      expect(editors[0]?.documentJSON).toEqual(before as DocumentJSON);
      expect(editors[0]?.documentJSON, "not the reference with the comment cut out").not.toEqual(
        withoutFormComments(before) as DocumentJSON
      );
      expect(JSON.stringify(editors[0]?.documentJSON)).toContain(`"checked":${checked}`);
      expect(tree, "the version's tree reads as it did before").toEqual(before);
    } finally {
      view.unmount();
    }
  });

  test(`VersionView hands a version of ${name} with no reading its markdown, comment and all`, async () => {
    const { markdown } = fixture(name);
    const { editors, view } = renderVersionView({
      highlight: undefined,
      markdown,
      markdownTree: null,
    });
    try {
      await waitFor(() => expect(editors[0]?.markdown).toBe(markdown));
      expect(editors[0]).toMatchObject({ access: "read" });
      expect(editors[0]?.markdown).toContain("<!-- -->");
      expect(editors[0]?.documentJSON).toBeUndefined();
    } finally {
      view.unmount();
    }
  });
}
