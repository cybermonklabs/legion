import { beforeEach, expect, test } from "bun:test";
import { installResizeObserver } from "@legion/design/testing/scroll-box";
import type { NodeView, ProseMirrorNode } from "@legion/proof-editor/testing";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { requirementSchema } from "../../__tests__/requirement-blocks";
import { KEPT_SCROLLER } from "../../components/scroll-box-names";
import { STAGED_DOCUMENT_LABEL } from "../../components/scroller-labels";
import type { EditorHandle } from "../doc/editor";
import { DocumentRuntime, type DocumentRuntimeValue } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import {
  DocumentAdmissionProvider,
  type DocumentAdmissions,
  useDocumentAdmissions,
} from "./document-admission";
import { EDITOR_BOX_ATTRIBUTE } from "./node-caret";
import { StagedDocument } from "./StagedDocument";

// What the editor of the document a row is edited in tells the page of its room's admission
// (`document-admission.tsx`), which the outline's rows read: no row of a document its room
// admitted read-only draws the cue that it takes typing. The page's own `ProofDocument` stands
// here, with a fake room whose answers each test gives (`fakeDocumentRuntime`): as the real
// room does, it admits the socket before it syncs, and the editor is made only once it has.

answerTextReadsWithTheSeededText();

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

/** What the page holds of each document's admission, as the outline's rows read it. */
function AdmissionsProbe({ seen }: { seen: { admissions?: DocumentAdmissions } }): ReactNode {
  seen.admissions = useDocumentAdmissions();
  return null;
}

/** What the page's editor of `artifact` is drawn with: drawn or not, on an issue closed or open,
 *  and the runtime its connections are opened by. */
interface Drawn {
  readonly drawn?: boolean;
  readonly isClosed?: boolean;
  readonly runtime?: DocumentRuntimeValue;
}

/** The page's editor of `artifact`, its room `fake` unless `runtime` names another, under the
 *  page's admissions, drawn while `drawn` on an issue closed while `isClosed`. It hands back what
 *  the page holds of the document's admission and every editor the document handed the row. */
function renderStaged(fake: FakeDocumentRuntime) {
  const client = createQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const seen: { admissions?: DocumentAdmissions } = {};
  const handed: (EditorHandle | undefined)[] = [];
  const draw = ({ drawn = true, isClosed = false, runtime = fake.runtime }: Drawn) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <MarginProvider>
            <DocumentAdmissionProvider>
              <AdmissionsProbe seen={seen} />
              {drawn ? (
                <StagedDocument
                  artifact={artifact}
                  isClosed={isClosed}
                  issueKey="CORE-1"
                  onEditorHandle={(handle) => handed.push(handle)}
                  onToolbarChange={() => {}}
                  onVersionChange={() => {}}
                  showDiff={false}
                />
              ) : null}
            </DocumentAdmissionProvider>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw({}));
  return {
    admission: () => seen.admissions?.get(artifact.id),
    handed,
    redraw: (next: Drawn) => view.rerender(draw(next)),
    view,
  };
}

/** The room of the newest connection the page opened answers its socket: it admits it, read-only
 *  or not, and then syncs, so the page makes that connection's editor. */
async function admitAndSync(fake: FakeDocumentRuntime, count: number, readOnly: boolean) {
  await waitFor(() => expect(fake.connections).toHaveLength(count));
  const room = fake.callbacks.at(-1);
  await act(async () => room?.onAdmission(readOnly));
  await act(async () => room?.onSynced());
}

// The room's read-only answer is the page's as soon as the article says so, before the editor is
// made: the rows of that document drop the cue while the row being edited waits for its editor.
test("an open issue's editor tells the page its room admitted the document read-only, and each later admission", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    await act(async () => fake.callbacks.at(-1)?.onAdmission(true));
    await waitFor(() =>
      expect(
        staged.admission(),
        "the room's read-only admission of an open issue's document did not reach the page"
      ).toBe(true)
    );
    expect(staged.handed, "the editor was made before its room's socket synced").toEqual([]);
    await act(async () => fake.callbacks.at(-1)?.onSynced());
    await waitFor(() => expect(staged.handed.at(-1), "no editor was handed over").toBeDefined());
    expect(staged.admission(), "the editor's making took the read-only admission off").toBe(true);

    // The socket reconnects and the room admits it to write, then read-only again.
    await act(async () => fake.admit(false));
    await waitFor(() =>
      expect(staged.admission(), "a later admission to write did not reach the page").toBe(false)
    );
    await act(async () => fake.admit(true));
    await waitFor(() =>
      expect(staged.admission(), "a later read-only admission did not reach the page").toBe(true)
    );
  } finally {
    staged.view.unmount();
  }
});

// The article says the document takes typing from the moment it is drawn, as `ProofDocument`
// starts every connection, and no room has answered then: that is no admission, and it does not
// replace the one the page holds from an editor of the document before.
test("a room's admission stands after its editor closes, until the next editor's room answers", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    expect(
      staged.admission(),
      "the page held an admission for the document before its room answered"
    ).toBeUndefined();
    await admitAndSync(fake, 1, true);
    await waitFor(() =>
      expect(staged.admission(), "the room's read-only admission did not reach the page").toBe(true)
    );

    staged.redraw({ drawn: false });
    expect(staged.admission(), "the room's admission went with its editor").toBe(true);

    staged.redraw({ drawn: true });
    await waitFor(() => expect(fake.connections).toHaveLength(2));
    expect(
      staged.view.container.querySelector(".dispatch-doc")?.getAttribute("data-read-only"),
      "the next editor's article does not say the document takes typing before its room answers"
    ).toBe("false");
    expect(
      staged.admission(),
      "the next editor took the admission the page held off before its room answered"
    ).toBe(true);

    await admitAndSync(fake, 2, false);
    await waitFor(() =>
      expect(
        staged.admission(),
        "the next editor's room admitted the document to write, and the page still holds it read-only"
      ).toBe(false)
    );
  } finally {
    staged.view.unmount();
  }
});

// An editor that opens a new connection to its room - here as the runtime it connects by changes -
// tears its editor down and marks its article as taking typing again, as it starts every
// connection: the mark changes, but no room has answered, and the admission the page holds stands.
test("an editor's new connection leaves the page's admission as it was until its room answers", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await admitAndSync(fake, 1, true);
    await waitFor(() =>
      expect(staged.admission(), "the room's read-only admission did not reach the page").toBe(true)
    );

    const next = fakeDocumentRuntime({ text: "The live document" });
    staged.redraw({ runtime: next.runtime });
    await waitFor(() => expect(next.connections).toHaveLength(1));
    expect(
      staged.view.container.querySelector(".dispatch-doc")?.getAttribute("data-read-only"),
      "the new connection's article does not say the document takes typing before its room answers"
    ).toBe("false");
    expect(
      staged.admission(),
      "the new connection took the admission the page held off before its room answered"
    ).toBe(true);

    await admitAndSync(next, 1, false);
    await waitFor(() =>
      expect(
        staged.admission(),
        "the new connection's room admitted the document to write, and the page still holds it read-only"
      ).toBe(false)
    );
  } finally {
    staged.view.unmount();
  }
});

// A closed issue's article says read-only for the close itself, and the server admits every socket
// of a closed issue read-only: none of it is the room's answer about the document, and held, it
// would keep the cue off the document's rows once the issue is reopened.
test("the editor tells the page no admission while the issue is closed", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await admitAndSync(fake, 1, false);
    await waitFor(() =>
      expect(staged.admission(), "the room's admission to write did not reach the page").toBe(false)
    );

    staged.redraw({ isClosed: true });
    expect(
      staged.view.container.querySelector(".dispatch-doc")?.getAttribute("data-read-only"),
      "the closed issue's article does not say read-only"
    ).toBe("true");
    await act(async () => fake.admit(true));
    expect(staged.admission(), "the page held a closed issue's admission as its room's").toBe(
      false
    );

    // An editor opened on the closed issue, its room admitting it read-only for the close.
    staged.redraw({ drawn: false, isClosed: true });
    staged.redraw({ isClosed: true });
    await admitAndSync(fake, 2, true);
    await waitFor(() => expect(staged.handed.at(-1), "no editor was handed over").toBeDefined());
    expect(
      staged.admission(),
      "the page held the admission of an editor opened on a closed issue as its room's"
    ).toBe(false);
  } finally {
    staged.view.unmount();
  }
});

/** The box the page's editor of `artifact` scrolls in. */
function editorBox(view: { container: HTMLElement }): HTMLElement {
  const box = view.container.querySelector<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
  if (box === null) throw new Error("the page drew no box for the editor");
  return box;
}

/** Fails unless `box` is a region named `STAGED_DOCUMENT_LABEL` that keeps the stop the
 *  engine gives a box that scrolls (no `tabindex`). It says nothing of the mark of a scroller
 *  that keeps its stop (`KEPT_SCROLLER`): the box carries that only while its content runs past
 *  it. `when` says when, for the failure. */
function expectNamedRegion(box: HTMLElement, when: string): void {
  expect(box.getAttribute("role"), `${when}: the box is no region`).toBe("region");
  expect(box.getAttribute("aria-label"), `${when}: the box is not named`).toBe(
    STAGED_DOCUMENT_LABEL
  );
  expect(box.hasAttribute("tabindex"), `${when}: the box is kept out of the tab order`).toBe(false);
}

/** Fails unless `box` is kept out of the tab order, says nothing of itself as a region and
 *  carries no mark of a scroller that keeps its stop: the editor in it takes the focus. `when`
 *  says when, for the failure. */
function expectKeptOut(box: HTMLElement, when: string): void {
  expect(box.getAttribute("tabindex"), `${when}: the box is not kept out of the tab order`).toBe(
    "-1"
  );
  expect(box.hasAttribute("role"), `${when}: the box that takes typing is a region`).toBe(false);
  expect(box.hasAttribute("aria-label"), `${when}: the box that takes typing is named`).toBe(false);
  expect(
    box.hasAttribute(KEPT_SCROLLER),
    `${when}: the box that takes typing carries the mark`
  ).toBe(false);
}

// A document that takes typing puts the caret in its editor, which scrolls the box, so the box
// keeps out of the tab order. One that takes none holds no caret, and a document that runs past
// the box with no link in it has nothing else to Tab to: the box keeps its stop, as a named
// region, and so does it while no room has answered and no editor is made.
test("the box of an open issue's editor is kept out of the tab order only while the document takes typing, and a named region otherwise", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    expect(
      staged.view.container.querySelector(".dispatch-doc")?.getAttribute("data-read-only"),
      "the article does not say the document takes typing before its room answers"
    ).toBe("false");
    expectNamedRegion(editorBox(staged.view), "before the room answered");

    await admitAndSync(fake, 1, false);
    await waitFor(() => expectKeptOut(editorBox(staged.view), "once the room admitted to write"));

    await act(async () => fake.admit(true));
    await waitFor(() =>
      expectNamedRegion(editorBox(staged.view), "once the room admitted read-only")
    );
    expect(
      within(staged.view.container).getAllByRole("region", { name: STAGED_DOCUMENT_LABEL }),
      "the staged document's name stands on one region"
    ).toHaveLength(1);

    await act(async () => fake.admit(false));
    await waitFor(() =>
      expectKeptOut(editorBox(staged.view), "once the room admitted to write again")
    );
  } finally {
    staged.view.unmount();
  }
});

// A closed issue's editor stays made, and the server admits it read-only for the close, so its
// box is a named region at once, and is kept out of the tab order again as the issue is reopened
// and its room admits the document to write.
test("the box of a closed issue's editor is a named region, and is kept out of the tab order again once the issue is reopened", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await admitAndSync(fake, 1, false);
    await waitFor(() => expectKeptOut(editorBox(staged.view), "on the open issue"));

    staged.redraw({ isClosed: true });
    expectNamedRegion(editorBox(staged.view), "as the issue closed");

    staged.redraw({ isClosed: false });
    await waitFor(() => expectKeptOut(editorBox(staged.view), "as the issue reopened"));
  } finally {
    staged.view.unmount();
  }
});

// An editor opened on a closed issue never takes typing, whatever its room answers.
test("the box of an editor opened on a closed issue is a named region", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    staged.redraw({ drawn: false, isClosed: true });
    staged.redraw({ isClosed: true });
    await admitAndSync(fake, 2, true);
    await waitFor(() => expect(staged.handed.at(-1), "no editor was handed over").toBeDefined());
    expect(
      staged.view.container.querySelector(".dispatch-doc")?.getAttribute("data-read-only"),
      "the closed issue's article does not say read-only"
    ).toBe("true");
    expectNamedRegion(editorBox(staged.view), "on the closed issue");
  } finally {
    staged.view.unmount();
  }
});

/** The heights of a box and of what it holds: happy-dom lays nothing out, so `clientHeight` and
 *  `scrollHeight` read 0 and no box runs past itself until a test says so. A test may change
 *  either afterwards, and then reports the change (`ResizeControl.resize`). */
interface BoxHeights {
  client: number;
  scroll: number;
}

/** `box` reads its heights from `heights`. */
function layOutHeights(box: HTMLElement, heights: BoxHeights): void {
  Object.defineProperties(box, {
    clientHeight: { configurable: true, get: () => heights.client },
    scrollHeight: { configurable: true, get: () => heights.scroll },
  });
}

// A box that fits its document is no Tab stop, and a link in a read-only document in it is a
// control of its row, which the tree's own keys reach: the mark that hands a key the browser
// scrolls by to the browser (`KEPT_SCROLLER`) would take those keys from the link and scroll
// nothing. So the box carries it only while its content runs past it, and loses it as soon as
// the content fits, whether the box or what it holds changed size.
test("the box of a read-only document carries the kept mark only while its content runs past it", async () => {
  const sizes = installResizeObserver();
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    const box = editorBox(staged.view);
    const heights: BoxHeights = { client: 400, scroll: 300 };
    layOutHeights(box, heights);
    await admitAndSync(fake, 1, true);
    await waitFor(() => expectNamedRegion(box, "once the room admitted read-only"));
    expect(box.hasAttribute(KEPT_SCROLLER), "a document that fits its box carries the mark").toBe(
      false
    );
    const content = box.firstElementChild;
    if (content === null) throw new Error("the box holds nothing");
    expect(sizes.observed(), "the box's size is not watched").toContain(box);
    expect(sizes.observed(), "the size of what the box holds is not watched").toContain(content);

    // The content grows past the box as the document draws: only what the box holds changes size.
    heights.scroll = 900;
    sizes.resize(content);
    expect(box.hasAttribute(KEPT_SCROLLER), "a document that runs past its box has no mark").toBe(
      true
    );
    expectNamedRegion(box, "while the document runs past the box");

    // The content fits again as the window grows the box: only the box changes size.
    heights.client = 1000;
    sizes.resize(box);
    expect(box.hasAttribute(KEPT_SCROLLER), "a document that fits again keeps the mark").toBe(
      false
    );
    expectNamedRegion(box, "once the document fits the box again");

    heights.client = 400;
    sizes.resize(box);
    expect(box.hasAttribute(KEPT_SCROLLER), "a document that runs past again has no mark").toBe(
      true
    );

    // Content that runs past the box's width alone makes it scroll, and a Tab stop, all the same.
    heights.client = 1000;
    Object.defineProperties(box, {
      clientWidth: { configurable: true, get: () => 600 },
      scrollWidth: { configurable: true, get: () => 900 },
    });
    sizes.resize(box);
    expect(
      box.hasAttribute(KEPT_SCROLLER),
      "a document that runs past the box's width alone has no mark"
    ).toBe(true);
  } finally {
    staged.view.unmount();
    sizes.restore();
  }
});

// The document in a box takes typing: the editor holds the caret and the box is out of the tab
// order, so it carries no mark however far the content runs past it, and carries it again where
// the document takes none and runs past the box.
test("the box carries no kept mark while the document takes typing, however far its content runs past it", async () => {
  const sizes = installResizeObserver();
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    const box = editorBox(staged.view);
    layOutHeights(box, { client: 400, scroll: 900 });
    sizes.resize(box);
    await admitAndSync(fake, 1, true);
    await waitFor(() => expectNamedRegion(box, "once the room admitted read-only"));
    expect(
      box.hasAttribute(KEPT_SCROLLER),
      "a read-only document that runs past it has no mark"
    ).toBe(true);

    await act(async () => fake.admit(false));
    await waitFor(() => expectKeptOut(box, "once the room admitted to write"));

    await act(async () => fake.admit(true));
    await waitFor(() => expect(box.hasAttribute(KEPT_SCROLLER)).toBe(true));
    expectNamedRegion(box, "once the room admitted read-only again");
  } finally {
    staged.view.unmount();
    sizes.restore();
  }
});

// A closed issue's document takes no typing, so its box follows the same rule: the mark only
// while the content runs past it.
test("the box of a closed issue's document carries the kept mark only while its content runs past it", async () => {
  const sizes = installResizeObserver();
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    const box = editorBox(staged.view);
    const heights: BoxHeights = { client: 400, scroll: 300 };
    layOutHeights(box, heights);
    await admitAndSync(fake, 1, false);
    await waitFor(() => expectKeptOut(box, "on the open issue"));

    staged.redraw({ isClosed: true });
    expectNamedRegion(box, "as the issue closed");
    expect(
      box.hasAttribute(KEPT_SCROLLER),
      "a closed issue's document that fits has the mark"
    ).toBe(false);

    heights.scroll = 900;
    sizes.resize(box);
    expect(
      box.hasAttribute(KEPT_SCROLLER),
      "a closed issue's document that runs past its box has no mark"
    ).toBe(true);

    staged.redraw({ isClosed: false });
    await waitFor(() => expectKeptOut(box, "as the issue reopened"));
  } finally {
    staged.view.unmount();
    sizes.restore();
  }
});

// The coverage marks of a requirement are the Spec panel's alone (`ProofDocument`'s
// `requirementCoverage`): the outline's editor of a document draws a requirement as the typed
// block's own view draws it, with no slot for a mark.
test("the outline's editor of a document draws a requirement with no slot", async () => {
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const staged = renderStaged(fake);
  try {
    await admitAndSync(fake, 1, false);
    await waitFor(() => expect(staged.handed.at(-1), "no editor was handed over").toBeDefined());
    const nodeViews = fake.editors.at(-1)?.viewProps.nodeViews as Record<
      string,
      ((node: ProseMirrorNode) => NodeView) | undefined
    >;
    const drawn = nodeViews.requirement?.(
      requirementSchema.node("requirement", { blockId: "r1" }, [
        requirementSchema.node("paragraph", null, [
          requirementSchema.text("The page draws each requirement once."),
        ]),
      ])
    ).dom as HTMLElement | undefined;
    expect(drawn?.dataset.blockId, "the editor drew no requirement").toBe("r1");
    expect(drawn?.querySelectorAll("[data-requirement-slot]")).toHaveLength(0);
  } finally {
    staged.view.unmount();
  }
});
