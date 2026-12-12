import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the presses below are one mousedown (and a touch's pointerdown) with no release, read before any default action: user-event performs its own press default, which moves the selection to the press, so a row could not read what the page's handler left.
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import type { Ask, DefineInput, Definition } from "../../api/types";
import type { DefinitionPlace } from "../inbox/ask-rewrite";
import { quotableSelection } from "../threads/quote-reply";
import { useDisplayDocumentDefine, useDocumentDefine } from "./document-define";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  for (const mock of restores.splice(0)) mock.mockRestore();
  cleanup();
});

function DocumentHost({
  asks,
  place,
  retryKey,
}: {
  asks: readonly Pick<Ask, "block_id" | "id">[];
  place: DefinitionPlace;
  retryKey: string;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const { define, popover } = useDocumentDefine(root, place, asks, retryKey);
  return (
    <div>
      <button onClick={define} type="button">
        Define
      </button>
      <div ref={root}>
        <p data-testid="before">Before the block.</p>
        <div data-block-id="b-1" data-proof-block-type="ask">
          <p data-testid="block-1">Which shard moves first?</p>
        </div>
        <p data-testid="after">After the block in the document.</p>
        <div data-block-id="b-2" data-proof-block-type="ask">
          <p data-testid="block-2">Second block question.</p>
        </div>
      </div>
      {popover}
    </div>
  );
}

/** `children` under a router and a query client that retries nothing. */
function renderWithClient(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
}

/** The document `doc-1` drawn live, or at the saved version `version`. */
function renderHost(retryKey: string, version?: number) {
  return renderWithClient(
    <DocumentHost
      asks={[
        { block_id: "b-1", id: "ask-1" },
        { block_id: "b-2", id: "ask-2" },
      ]}
      place={version === undefined ? { document: "doc-1" } : { document: "doc-1", version }}
      retryKey={retryKey}
    />
  );
}

/** The paragraph of the document drawn without an editor, and the words Define defines in it. */
const PARAGRAPH = "The harbour crane lifts every crate before the tide turns.";
const DEFINED = "harbour crane lifts";

/** The document `doc-1` drawn without an editor (`useDisplayDocumentDefine`), whose Define the
 *  page's `d` and the app's selected-words bar open on its selected words (`quotableSelection`). */
function DisplayDocumentHost(): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const popover = useDisplayDocumentDefine(root, { document: "doc-1" }, [], "d");
  return (
    <div>
      <div ref={root}>
        <p data-testid="paragraph">{PARAGRAPH}</p>
      </div>
      {popover}
    </div>
  );
}

/** Selects `words` in the one text of `element`, and answers that text. */
function selectWordsOf(element: Element, words: string): Node {
  const text = element.firstChild;
  const at = text?.textContent?.indexOf(words) ?? -1;
  if (text === null || at < 0) throw new Error(`no ${JSON.stringify(words)} here`);
  const range = document.createRange();
  range.setStart(text, at);
  range.setEnd(text, at + words.length);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  return text;
}

/** Has every press's caret land at `offset` of `node`, wherever the press is: happy-dom lays
 *  nothing out, so it places none itself (`caretPositionFromPoint`). */
function caretAtPresses(node: Node, offset: number): void {
  Object.defineProperty(document, "caretPositionFromPoint", {
    configurable: true,
    value: () => ({ getClientRect: () => null, offset, offsetNode: node }),
  });
  restores.push({ mockRestore: () => Reflect.deleteProperty(document, "caretPositionFromPoint") });
}

/** Presses a button on `element` and does nothing more: one `mousedown`, the primary button's
 *  first click unless `init` says otherwise. */
function mouseDownOnly(element: Element, init: MouseEventInit = {}): void {
  // user-event has no press without its own default, which moves the selection to the press;
  // the row reads what the page's own handler left before any default runs.
  fireEvent.mouseDown(element, { button: 0, detail: 1, ...init });
}

/** Starts a press of `pointerType` on `element`: the `pointerdown` the page reads the press's
 *  pointer from. */
function pointerDownOnly(element: Element, pointerType: string): void {
  // user-event has no pointerdown alone: its press goes on to a mousedown and its default.
  fireEvent.pointerDown(element, { pointerType });
}

/** Defines `DEFINED` in the document drawn without an editor, as `d` and the bar's Define do,
 *  then closes Define with Escape, which leaves the words selected; answers the paragraph's
 *  text. */
async function defineThenEscape(): Promise<Node> {
  const text = selectWordsOf(screen.getByTestId("paragraph"), DEFINED);
  act(() => {
    quotableSelection()?.define?.();
  });
  expect(await screen.findByText("Defined.")).toBeTruthy();
  await userEvent.keyboard("{Escape}");
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(window.getSelection()?.toString()).toBe(DEFINED);
  return text;
}

function selectBetween(startEl: Element, endEl: Element): void {
  const startText = startEl.firstChild;
  const endText = endEl.firstChild;
  if (startText === null || endText === null) throw new Error("missing text node");
  const range = document.createRange();
  range.setStart(startText, 0);
  range.setEnd(endText, endText.textContent?.length ?? 0);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

function mockDefinition(): { readonly calls: DefineInput[] } {
  const calls: DefineInput[] = [];
  restores.push(
    spyOn(api, "defineWords").mockImplementation(async (input) => {
      calls.push(input);
      const words = input.words ?? [];
      return {
        agent: { state: "none" },
        artifact_id: null,
        ask_id: null,
        calls: null,
        created_at: "2026-10-08T00:00:00Z",
        definitions: [{ links: null, meaning: "Defined.", words: words[0] ?? "" }],
        id: "def-1",
        inputs: null,
        person: "alice",
        version: null,
        words: [...words],
      } satisfies Definition;
    })
  );
  return { calls };
}

test("a selection wholly inside a decision block sends ask_id", async () => {
  const user = userEvent.setup();
  const { calls } = mockDefinition();
  renderHost("Ctrl+Alt+Y");
  const block1 = screen.getByTestId("block-1");
  selectBetween(block1, block1);
  await user.click(screen.getByRole("button", { name: "Define" }));
  expect(await screen.findByText("Defined.")).toBeTruthy();
  expect(calls).toEqual([{ ask_id: "ask-1", words: ["Which shard moves first?"] }]);
});

test("a selection starting in a decision block and running past it into the document sends the document", async () => {
  const user = userEvent.setup();
  const { calls } = mockDefinition();
  renderHost("Ctrl+Alt+Y");
  selectBetween(screen.getByTestId("block-1"), screen.getByTestId("after"));
  await user.click(screen.getByRole("button", { name: "Define" }));
  expect(await screen.findByText("Defined.")).toBeTruthy();
  expect(calls).toEqual([
    {
      document: "doc-1",
      words: ["Which shard moves first?After the block in the document."],
    },
  ]);
});

test("a selection starting in the document and running into a decision block, or spanning two blocks, sends the document", async () => {
  const user = userEvent.setup();
  const { calls } = mockDefinition();
  renderHost("d");

  selectBetween(screen.getByTestId("before"), screen.getByTestId("block-1"));
  await user.click(screen.getByRole("button", { name: "Define" }));
  expect(await screen.findByText("Defined.")).toBeTruthy();

  selectBetween(screen.getByTestId("block-1"), screen.getByTestId("block-2"));
  await user.click(screen.getByRole("button", { name: "Define" }));
  expect(calls).toHaveLength(2);
  expect(calls[0]).toMatchObject({ document: "doc-1" });
  expect(calls[1]).toMatchObject({ document: "doc-1" });
});

// A saved version the page draws names itself, for the document's own words and for a decision
// block's: Dispatch reads the words where the reader reads them, the block's question as that
// version holds it, and not the latest version's.
test("a saved version names its version, for a selection of the document and of a decision block", async () => {
  const user = userEvent.setup();
  const { calls } = mockDefinition();
  renderHost("d", 3);
  const after = screen.getByTestId("after");
  selectBetween(after, after);
  await user.click(screen.getByRole("button", { name: "Define" }));
  expect(await screen.findByText("Defined.")).toBeTruthy();
  const block1 = screen.getByTestId("block-1");
  selectBetween(block1, block1);
  await user.click(screen.getByRole("button", { name: "Define" }));
  expect(calls).toEqual([
    { document: "doc-1", version: 3, words: ["After the block in the document."] },
    { ask_id: "ask-1", version: 3, words: ["Which shard moves first?"] },
  ]);
});

test("useDocumentDefine passes its retryKey to the popover on error", async () => {
  const user = userEvent.setup();
  restores.push(
    spyOn(api, "defineWords").mockRejectedValue(
      new ApiError(422, { code: "DEFINITION_INPUT", error: "Cannot define" })
    )
  );
  renderHost("Ctrl+Alt+Y");
  const after = screen.getByTestId("after");
  selectBetween(after, after);
  await user.click(screen.getByRole("button", { name: "Define" }));
  const dialog = await screen.findByRole("dialog");
  expect(
    await within(dialog).findByText(
      "Dispatch could not define these words. Press Ctrl+Alt+Y to try again."
    )
  ).toBeTruthy();
});

// Define leaves the words it defined selected, and in text only read the browser takes a press
// inside a selection as a press on the selection: a click clears it and places no caret, so a
// Shift-click after it has no anchor, and a drag drags the words. A press at either end of the
// words or between them clears the selection first, so the browser's own action of the press
// places a caret or starts a selection, as on words not selected.
test("on a document drawn without an editor, a press inside the words Define left selected clears the selection before the browser acts on it", async () => {
  mockDefinition();
  renderWithClient(<DisplayDocumentHost />);
  const paragraph = screen.getByTestId("paragraph");
  const start = PARAGRAPH.indexOf(DEFINED);
  const cleared: number[] = [];
  for (const offset of [start, start + "harbour ".length, start + DEFINED.length]) {
    const text = await defineThenEscape();
    caretAtPresses(text, offset);
    mouseDownOnly(paragraph);
    if (window.getSelection()?.rangeCount === 0) cleared.push(offset);
  }
  expect(cleared).toEqual([start, start + "harbour ".length, start + DEFINED.length]);
});

// A press the browser does not take as a plain press on the words is left to it: another
// button, a double click's second press, a modifier, a press a handler prevented, a touch, and a
// press past the words.
test("on a document drawn without an editor, a press that is no plain press inside the words Define left selected keeps them selected", async () => {
  mockDefinition();
  renderWithClient(<DisplayDocumentHost />);
  const paragraph = screen.getByTestId("paragraph");
  const text = await defineThenEscape();
  const inside = PARAGRAPH.indexOf(DEFINED) + "harbour ".length;
  caretAtPresses(text, inside);
  const kept: string[] = [];
  const press = (name: string, init: MouseEventInit) => {
    mouseDownOnly(paragraph, init);
    if (window.getSelection()?.toString() === DEFINED) kept.push(name);
  };
  press("another button", { button: 2 });
  press("a second click", { detail: 2 });
  press("Shift", { shiftKey: true });
  press("Alt", { altKey: true });
  press("Control", { ctrlKey: true });
  press("Meta", { metaKey: true });
  paragraph.addEventListener("mousedown", (event) => event.preventDefault(), { once: true });
  press("a prevented press", {});
  pointerDownOnly(paragraph, "touch");
  press("a touch", {});
  pointerDownOnly(paragraph, "mouse");
  caretAtPresses(text, PARAGRAPH.indexOf(DEFINED) + DEFINED.length + 1);
  press("past the words", {});
  expect(kept).toEqual([
    "another button",
    "a second click",
    "Shift",
    "Alt",
    "Control",
    "Meta",
    "a prevented press",
    "a touch",
    "past the words",
  ]);
  // The mouse's plain press inside them still clears them.
  caretAtPresses(text, inside);
  mouseDownOnly(paragraph);
  expect(window.getSelection()?.rangeCount).toBe(0);
});

// Once the reader selects other words, the words Define stood over are no longer what the page
// selects, and the same words selected again are the reader's own selection, not Define's.
test("on a document drawn without an editor, once other words are selected a press inside the words Define stood over leaves the selection to the browser", async () => {
  mockDefinition();
  renderWithClient(<DisplayDocumentHost />);
  const paragraph = screen.getByTestId("paragraph");
  const text = await defineThenEscape();
  caretAtPresses(text, PARAGRAPH.indexOf("crane"));
  selectWordsOf(paragraph, "tide turns");
  mouseDownOnly(paragraph);
  expect(window.getSelection()?.toString()).toBe("tide turns");
  selectWordsOf(paragraph, DEFINED);
  mouseDownOnly(paragraph);
  expect(window.getSelection()?.toString()).toBe(DEFINED);
});
