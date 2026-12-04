import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { NodeView } from "@milkdown/kit/prose/view";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type Node as ProseMirrorNode, Schema } from "prosemirror-model";
import { MemoryRouter } from "react-router-dom";

import {
  type FakeDocumentRuntime,
  type FakeEditor,
  fakeDocumentRuntime,
} from "../../__tests__/document-runtime";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type { RequirementCoverage } from "../../api/types";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ProofDocument } from "./ProofDocument";
import { DocumentRuntime } from "./runtime";

// The live spec's requirement blocks, each carrying the marks of the coverage read through its
// own node view's two slots: the gaps in the slot `marks`, the Referenced by toggle in the slot
// `references`. The page's own `ProofDocument` stands here with a fake room
// (`fakeDocumentRuntime`), whose editor draws a block where a row asks it to, as ProseMirror
// draws one: the block's node view, its words in the view's content hole, and the block in the
// editor's root. The rows are the table "Spec tab coverage" of INFRA-7676's plan, C1 to C11.

// The Referenced by panel draws through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

answerTextReadsWithTheSeededText();

/** What points at a block, as the Referenced by panel reads it: nothing, here. */
let getReferences: Mock<typeof api.getReferences>;

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
  getReferences = spyOn(api, "getReferences").mockImplementation(async (reference) => ({
    edges: [],
    node: graphNode({ id: reference, kind: "block", ref: reference }),
  }));
});

afterEach(() => {
  getReferences.mockRestore();
});

const WORDS: Readonly<Record<string, string>> = {
  r1: "Every requirement of the spec is drawn once.",
  r2: "A requirement nothing serves carries its gap mark.",
  r3: "A second unserved requirement carries a mark of its own.",
};

/** The requirement block of the spec, as the editor's schema holds one. */
const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "inline*", group: "block" },
    text: { group: "inline" },
    requirement: {
      attrs: { blockId: { default: null } },
      content: "paragraph+",
      group: "block",
    },
  },
});

/** The coverage read's row for the requirement `blockId`, which lacks `gaps`. */
function row(blockId: string, gaps: readonly string[]): RequirementCoverage {
  return {
    block_id: blockId,
    checks: gaps.includes("has no check") ? 0 : 1,
    gaps: [...gaps],
    plan_tasks: gaps.includes("has no plan task") ? 0 : 1,
    ref: `dispatch://CORE-1/spec#b-${blockId}`,
    text: WORDS[blockId] ?? blockId,
  };
}

/** The read the rows answer by default: `r1` lacks nothing, and `r2` lacks a check and a plan
 *  task. */
const ANSWERED = [row("r1", []), row("r2", ["has no check", "has no plan task"])];

/** What the live spec is drawn with: the coverage read's requirements, `undefined` while the read
 *  is out, and whether the issue is closed. */
interface Drawn {
  readonly isClosed?: boolean;
  readonly requirements: readonly RequirementCoverage[] | undefined;
}

/** The live spec of CORE-1 as the Spec panel draws it, its room `fake`, drawn as `first` says and
 *  then as each `redraw` says. */
function renderSpec(fake: FakeDocumentRuntime, first: Drawn) {
  const client = createQueryClient();
  const draw = ({ isClosed = false, requirements }: Drawn) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <ProofDocument
              artifact={artifact}
              highlight={undefined}
              isClosed={isClosed}
              onVersionChange={() => {}}
              owner={{ key: "CORE-1", kind: "issue" }}
              requirementCoverage={{ requirements }}
              showDiff={false}
              user={{ event_head: "0", kind: "user", login: "alice" }}
            />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(first));
  return { redraw: (next: Drawn) => view.rerender(draw(next)), view };
}

/** The room of the `count`th connection the page opened syncs, so the page makes that
 *  connection's editor, and answers the editor once the page has shown it. */
async function syncedEditor(fake: FakeDocumentRuntime, count: number): Promise<FakeEditor> {
  await waitFor(() => expect(fake.connections).toHaveLength(count));
  await act(async () => fake.callbacks.at(-1)?.onSynced());
  await waitFor(() => expect(fake.editors.at(-1)?.revealed).toBe(true));
  expect(fake.editors).toHaveLength(count);
  return fake.editors.at(-1) as FakeEditor;
}

/** The editor `editor` draws the requirement `blockId` as ProseMirror does: its node view, the
 *  block's words in the view's content hole, and the block in the editor's root, last, or just
 *  before the block of `before`. */
async function drawRequirement(
  editor: FakeEditor,
  blockId: string,
  before?: NodeView
): Promise<NodeView> {
  const nodeViews = editor.viewProps.nodeViews as Record<
    string,
    ((node: ProseMirrorNode) => NodeView) | undefined
  >;
  const construct = nodeViews.requirement;
  if (construct === undefined) throw new Error("the editor installed no requirement node view");
  const words = WORDS[blockId] ?? blockId;
  const drawn: NodeView[] = [];
  await act(async () => {
    const view = construct(
      schema.node("requirement", { blockId }, [
        schema.node("paragraph", null, [schema.text(words)]),
      ])
    );
    const paragraph = document.createElement("p");
    paragraph.textContent = words;
    view.contentDOM?.append(paragraph);
    if (before === undefined) editor.root.append(view.dom);
    else before.dom.before(view.dom);
    drawn.push(view);
  });
  return drawn[0] as NodeView;
}

/** The block of the requirement `blockId` the page draws, where it draws one. */
function requirementBlock(container: HTMLElement, blockId: string): HTMLElement {
  const block = container.querySelector<HTMLElement>(
    `[data-proof-block-type="requirement"][data-block-id="${blockId}"]`
  );
  if (block === null) throw new Error(`the page draws no block of the requirement ${blockId}`);
  return block;
}

/** What `block` carries of the coverage read: its words, its gap marks in order, whether its
 *  toggle is there and closed, and what each of its slots holds. */
function carried(block: HTMLElement) {
  const toggle = within(block).queryByRole("button", { name: "Referenced by" });
  return {
    gaps: within(block)
      .queryAllByTestId("requirement-gap")
      .map((gap) => gap.textContent),
    slots: [...block.querySelectorAll<HTMLElement>("[data-requirement-slot]")].map(
      (slot) => slot.dataset.requirementSlot
    ),
    toggle: toggle === null ? "none" : toggle.getAttribute("aria-expanded"),
    words: block.querySelector("[data-proof-block-content]")?.textContent,
  };
}

/** Each gap mark and each toggle the page draws, by their words. */
function chrome(container: HTMLElement) {
  return {
    gaps: within(container)
      .queryAllByTestId("requirement-gap")
      .map((gap) => gap.textContent),
    toggles: within(container).queryAllByRole("button", { name: "Referenced by" }).length,
  };
}

test("C1: while the coverage read is out, each requirement draws its words, and no mark and no toggle", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, { requirements: undefined });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    await drawRequirement(editor, "r2");

    for (const blockId of ["r1", "r2"]) {
      expect(carried(requirementBlock(view.container, blockId)), blockId).toEqual({
        gaps: [],
        slots: ["marks", "references"],
        toggle: "none",
        words: WORDS[blockId],
      });
    }
    expect(chrome(view.container)).toEqual({ gaps: [], toggles: 0 });
  } finally {
    view.unmount();
  }
});

test("C2: a read that answers marks each block with its own gaps, in the read's order, and a closed toggle, and reads no references", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { redraw, view } = renderSpec(fake, { requirements: undefined });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    await drawRequirement(editor, "r2");
    await act(async () => redraw({ requirements: ANSWERED }));

    expect(carried(requirementBlock(view.container, "r1"))).toEqual({
      gaps: [],
      slots: ["marks", "references"],
      toggle: "false",
      words: WORDS.r1,
    });
    expect(carried(requirementBlock(view.container, "r2"))).toEqual({
      gaps: ["has no check", "has no plan task"],
      slots: ["marks", "references"],
      toggle: "false",
      words: WORDS.r2,
    });
    // The gaps are in the block's header, and the toggle after its words.
    const r2 = requirementBlock(view.container, "r2");
    expect(
      within(
        r2.querySelector(
          '[data-proof-block-summary] > [data-requirement-slot="marks"]'
        ) as HTMLElement
      )
        .getAllByTestId("requirement-gap")
        .map((gap) => gap.textContent)
    ).toEqual(["has no check", "has no plan task"]);
    expect(
      within(
        r2.querySelector(
          '[data-proof-block-content] + [data-requirement-slot="references"]'
        ) as HTMLElement
      ).getByRole("button", { name: "Referenced by" })
    ).toBeDefined();
    expect(getReferences).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("C3: a read answered before the editor draws marks each block as it mounts", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, { requirements: ANSWERED });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    expect(carried(requirementBlock(view.container, "r1"))).toMatchObject({
      gaps: [],
      toggle: "false",
    });
    await drawRequirement(editor, "r2");
    expect(carried(requirementBlock(view.container, "r2"))).toMatchObject({
      gaps: ["has no check", "has no plan task"],
      toggle: "false",
    });
  } finally {
    view.unmount();
  }
});

test("C4: a new read redraws the marks it changes, leaves the others, and builds no new editor", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { redraw, view } = renderSpec(fake, { requirements: ANSWERED });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    await drawRequirement(editor, "r2");
    const before = carried(requirementBlock(view.container, "r1"));

    await act(async () =>
      redraw({ requirements: [row("r1", []), row("r2", ["has no plan task"])] })
    );
    expect(carried(requirementBlock(view.container, "r2")).gaps).toEqual(["has no plan task"]);
    expect(carried(requirementBlock(view.container, "r1"))).toEqual(before);
    expect(fake.connections).toHaveLength(1);
    expect(fake.editors).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("C5: a requirement a live edit adds is marked once it mounts", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, {
    requirements: [...ANSWERED, row("r3", ["has no check"])],
  });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    await drawRequirement(editor, "r2");
    expect(chrome(view.container)).toEqual({
      gaps: ["has no check", "has no plan task"],
      toggles: 2,
    });

    await drawRequirement(editor, "r3");
    expect(carried(requirementBlock(view.container, "r3"))).toMatchObject({
      gaps: ["has no check"],
      toggle: "false",
    });
  } finally {
    view.unmount();
  }
});

test("C6: a requirement a live edit removes leaves no mark of its own, and the others stand", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, { requirements: ANSWERED });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    const removed = await drawRequirement(editor, "r2");
    const r1 = carried(requirementBlock(view.container, "r1"));

    // ProseMirror destroys the view of a block the edit removed and takes its DOM out.
    await act(async () => {
      removed.destroy?.();
      removed.dom.remove();
    });
    expect(chrome(view.container)).toEqual({ gaps: [], toggles: 1 });
    expect((removed.dom as HTMLElement).querySelectorAll("[data-requirement-slot] *")).toHaveLength(
      0
    );
    expect(carried(requirementBlock(view.container, "r1"))).toEqual(r1);
  } finally {
    view.unmount();
  }
});

test("C7: a block drawn again under another id carries the marks of that id", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, {
    requirements: [row("r2", ["has no check", "has no plan task"]), row("r3", ["has no check"])],
  });
  try {
    const editor = await syncedEditor(fake, 1);
    const old = await drawRequirement(editor, "r2");
    expect(carried(requirementBlock(view.container, "r2")).gaps).toEqual([
      "has no check",
      "has no plan task",
    ]);

    // The view refuses the block under its new id, so ProseMirror draws it again in its place
    // and destroys the view it had.
    expect(
      old.update?.(
        schema.node("requirement", { blockId: "r3" }, [
          schema.node("paragraph", null, [schema.text(WORDS.r2 ?? "")]),
        ]),
        [],
        null as never
      )
    ).toBe(false);
    await drawRequirement(editor, "r3", old);
    await act(async () => {
      old.destroy?.();
      old.dom.remove();
    });
    expect(carried(requirementBlock(view.container, "r3")).gaps).toEqual(["has no check"]);
    expect(chrome(view.container)).toEqual({ gaps: ["has no check"], toggles: 1 });
  } finally {
    view.unmount();
  }
});

test("C8: a row of the read for a block the document does not hold draws nothing", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, {
    requirements: [row("r1", ["has no check"]), row("r9", ["has no plan task"])],
  });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    expect(carried(requirementBlock(view.container, "r1")).gaps).toEqual(["has no check"]);
    expect(chrome(view.container)).toEqual({ gaps: ["has no check"], toggles: 1 });
    expect(view.container.textContent).not.toContain("has no plan task");
  } finally {
    view.unmount();
  }
});

test("C9: a second editor of the same mount draws each mark once", async () => {
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, { requirements: ANSWERED });
  try {
    const first = await syncedEditor(fake, 1);
    const firstViews = [await drawRequirement(first, "r1"), await drawRequirement(first, "r2")];
    expect(chrome(view.container)).toEqual({
      gaps: ["has no check", "has no plan task"],
      toggles: 2,
    });

    // The server refuses the socket, so the page tears its editor down and connects again, and
    // builds a second editor in the same root, which draws the blocks again.
    act(() => fake.refuse());
    const second = await syncedEditor(fake, 2);
    await drawRequirement(second, "r1");
    await drawRequirement(second, "r2");

    expect(chrome(view.container)).toEqual({
      gaps: ["has no check", "has no plan task"],
      toggles: 2,
    });
    for (const old of firstViews) {
      expect((old.dom as HTMLElement).querySelectorAll("[data-requirement-slot] *")).toHaveLength(
        0
      );
    }
  } finally {
    view.unmount();
  }
});

test("C10: on a closed issue the marks are drawn, and the toggle opens its list", async () => {
  const user = userEvent.setup();
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, { isClosed: true, requirements: ANSWERED });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    await drawRequirement(editor, "r2");
    const r2 = requirementBlock(view.container, "r2");
    expect(carried(r2)).toMatchObject({
      gaps: ["has no check", "has no plan task"],
      toggle: "false",
    });

    await user.click(within(r2).getByRole("button", { name: "Referenced by" }));
    const list = await within(r2).findByRole("region", { name: "Referenced by" });
    expect(await within(list).findByText("Nothing references this yet.")).toBeDefined();
    expect(carried(r2).toggle).toBe("true");
  } finally {
    view.unmount();
  }
});

test("C11: opening a block's toggle reads what references that block alone, and lists it in the block", async () => {
  const user = userEvent.setup();
  const fake = fakeDocumentRuntime({ text: "The live spec" });
  const { view } = renderSpec(fake, { requirements: ANSWERED });
  try {
    const editor = await syncedEditor(fake, 1);
    await drawRequirement(editor, "r1");
    await drawRequirement(editor, "r2");
    const r1 = requirementBlock(view.container, "r1");

    await user.click(within(r1).getByRole("button", { name: "Referenced by" }));
    const list = await within(r1).findByRole("region", { name: "Referenced by" });
    expect(await within(list).findByText("Nothing references this yet.")).toBeDefined();
    expect(getReferences.mock.calls).toEqual([["dispatch://CORE-1/spec#b-r1"]]);
    expect(within(view.container).getAllByRole("region", { name: "Referenced by" })).toEqual([
      list,
    ]);
    expect(r1.querySelector('[data-requirement-slot="references"]')?.contains(list)).toBe(true);
  } finally {
    view.unmount();
  }
});
