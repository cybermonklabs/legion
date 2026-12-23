import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { ChangeDecorations, DocumentJSON } from "@legion/proof-editor";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime, markedText } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { fixture } from "../../__tests__/pmdoc-fixtures";
import { api } from "../../api/client";
import type { AuthenticatedUser, Definition, DisplayTree } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { FORMS, formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { type ChangeBaseline, changeMarksAgainst } from "./change-marks";
import type { CreateEditor, EditorHandle } from "./editor";
import { DocumentRuntime } from "./runtime";
import { compiledBlockSchema } from "./schema";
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
  changeBaseline,
  createEditor,
  definePlace,
  highlight,
  markdown,
  markdownTree,
  whoAmI = signedIn,
}: {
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
    markdown_tree:
      markdownTree === null || markdown === "" ? undefined : (markdownTree ?? treeOf(markdown)),
    named: false,
    number: 1,
    summary: null,
  });
  const tree = (shown: { by: string; id: string; quote: string } | undefined) => (
    <MemoryRouter>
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
            version={1}
          />
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(highlight));
  const rerender = (shown: { by: string; id: string; quote: string } | undefined) =>
    view.rerender(tree(shown));
  const setWhoAmI = (user: AuthenticatedUser) => {
    act(() => {
      queryClient.setQueryData<AuthenticatedUser>(["whoami"], user);
    });
  };
  return { ...runtime, rerender, setWhoAmI, view };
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

// The server builds no reading of an empty text (`text_trees.go`), so a version that holds no
// text arrives with its markdown alone. It is drawn from that markdown, as the empty document it
// is, rather than refused as a version that could not be loaded.
test("VersionView draws a version whose text is empty from its markdown", async () => {
  const { editors, view } = renderVersionView({ highlight: undefined, markdown: "" });

  try {
    await waitFor(() => expect(editors[0]?.markdown).toBe(""));
    expect(editors[0]?.documentJSON).toBeUndefined();
    expect(within(view.container).queryByText("Could not load this document version.")).toBeNull();
    expect(within(view.container).getByRole("heading").textContent).toMatch(/^Version 1 · /);
  } finally {
    view.unmount();
  }
});

// The server leaves out a tree it could not encode, and its reader falls back to the markdown
// beside it (`pmdoc/display_json.go`'s `encodeDisplayTree`). The version is a stored text like
// every other, so it is drawn by parsing that markdown rather than refused: a reader who is told
// the version could not be loaded has lost a document the answer carried.
test("VersionView draws a version whose tree failed to encode from its markdown", async () => {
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

// The reader who followed a comment's deep link into such a version must still be taken to the
// quote: the highlight is embedded in a tree, and where the answer carried none it is embedded
// in the editor's own reading of the markdown the view has just drawn. Telling that reader the
// range is gone, with the quote right there in the text, is the one reading this view must not
// make.
test("VersionView marks the highlighted quote of a version whose tree failed to encode", async () => {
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

  test(`VersionView hands a version of ${name} whose tree failed to encode its markdown, comment and all`, async () => {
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
