import { beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { Y } from "@legion/proof-editor/testing";
import { act, type RenderResult, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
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
import type { IssueReferenceSummary, ReferenceTarget } from "../../api/types";
import { reportedPlacement, useCardStack } from "../margin/card-stack";
import { useMargin } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ConnectionDot } from "./ConnectionDot";
import type { DocumentToolbar } from "./ProofDocument";

// The live body's rows (`LiveDocumentBody`): what React commits for unchanged placements and
// versions, and where a margin card stands as the editor's placements change. They render the
// body through the page that mounts it (`renderProofDocument`).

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
