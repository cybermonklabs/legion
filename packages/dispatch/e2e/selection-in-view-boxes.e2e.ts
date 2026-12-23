/** @stack real two readers share one document's live room: one types while the other, with the
 *  editor focused, holds a selection over the whole document, and the row reads which boxes each
 *  remote character makes that reader's page measure */
// What another reader's typing makes the page of a reader who holds a selection over a whole
// document measure, with the editor focused. On each remote change y-prosemirror's sync plugin
// asks its in-view test, `_isDomSelectionInView`, whether the reader's selection is in the
// viewport. Unpatched, that test measured the range from the anchor to the focus, so with Mod+A
// it laid out and measured the whole document for each character; patched
// (`patches/y-prosemirror@1.3.7.patch`), it measures the focus point alone.
//
// The row opens a 1804-block document with no fold in two readers' pages at once. This reader
// puts the caret at the end of the first paragraph and presses Mod+A; the other reader types 20
// characters at the end of the document. It holds the editor focused and the selection held
// before and after the typing, prints every box the in-view test read, and asserts that the test
// ran and that no box reached beyond the focus's own node. An init script wraps
// `Range.prototype.getClientRects`, `Range.prototype.getBoundingClientRect` and
// `Element.prototype.getBoundingClientRect`, and records each call made from inside
// `_isDomSelectionInView`, which it finds by name in the call's stack: its kind, the length of
// the text it measured, and whether it reached beyond the focus's own node (`auditInViewBoxes`
// says which node that is). It counts boxes, not time, so it runs in the full lane's parallel
// projects as any other row does.
import { createIssue, createProject } from "./api";
import { BLOCKS, bigDocument, FIRST, LAST, TYPED } from "./big-document";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

/** What Mod+A holds, every block from the first to the last, before the other reader types and
 *  after. */
const HELD = {
  after: {
    collapsed: false,
    text: expect.stringMatching(new RegExp(`${FIRST}[\\s\\S]*${LAST}${TYPED}`)),
  },
  before: {
    collapsed: false,
    text: expect.stringMatching(new RegExp(`${FIRST}[\\s\\S]*${LAST}`)),
  },
};

/** One box the in-view test read in the audit row: the call that read it, whether what it
 *  measured reaches beyond the focus's own node, and the length of the text it measured. */
type BoxRead = { beyond: boolean; kind: string; length: number };

/** The page's record of the in-view test's boxes, which `auditInViewBoxes` keeps. */
type AuditWindow = { inViewBoxes: BoxRead[] };

/** The audit's init script: it records each box y-prosemirror's in-view test reads, in
 *  `window.inViewBoxes`. Playwright runs it in the page before the page's own scripts, so it
 *  wraps the three methods before the editor is built.
 *
 *  The focus's own node is the text node the focus is in where that node holds text. Elsewhere -
 *  at an element boundary, or in an empty text node, which has no box - it is the node the
 *  patched test measures beside the focus: the first node after the focus that is not an empty
 *  text node, else the last one before it, as the patch's `skipEmptyText` finds them. A box
 *  reaches beyond that node where what it measured starts before the node or ends after it. The
 *  focus point itself, and the empty text nodes between it and that node, count as the node's:
 *  the test's first read is a collapsed range at the focus point. */
function auditInViewBoxes(): void {
  const boxes: BoxRead[] = [];
  (window as unknown as AuditWindow).inViewBoxes = boxes;
  const inView = () => (new Error().stack ?? "").includes("_isDomSelectionInView");
  // `node`, or the first of its siblings after it (`forward`) or before it that is not an empty
  // text node: the patch's `skipEmptyText`.
  const skipEmptyText = (node: Node | null, forward: boolean): Node | null => {
    let at = node;
    while (at?.nodeType === Node.TEXT_NODE && (at as Text).length === 0) {
      at = forward ? at.nextSibling : at.previousSibling;
    }
    return at;
  };
  // What the focus's own node spans, from the focus point where the node is beside it; null
  // where the page holds no selection.
  const ownRange = (): Range | null => {
    const selection = document.getSelection();
    const focus = selection?.focusNode ?? null;
    if (selection === null || focus === null) return null;
    const offset = selection.focusOffset;
    const own = document.createRange();
    const text = focus.nodeType === Node.TEXT_NODE;
    if (text && (focus as Text).length > 0) {
      own.selectNode(focus);
      return own;
    }
    const after = skipEmptyText(
      text ? focus.nextSibling : (focus.childNodes[offset] ?? null),
      true
    );
    const near =
      after ??
      skipEmptyText(text ? focus.previousSibling : (focus.childNodes[offset - 1] ?? null), false);
    if (near === null) {
      // Nothing beside the focus to measure: the focus point alone is its own.
      own.setStart(focus, offset);
      own.collapse(true);
      return own;
    }
    own.selectNode(near);
    if (after !== null) own.setStart(focus, offset);
    else own.setEnd(focus, offset);
    return own;
  };
  const reachesBeyond = (measured: Range): boolean => {
    const own = ownRange();
    return (
      own === null ||
      own.compareBoundaryPoints(Range.START_TO_START, measured) > 0 ||
      own.compareBoundaryPoints(Range.END_TO_END, measured) < 0
    );
  };
  for (const name of ["getClientRects", "getBoundingClientRect"] as const) {
    const original = Range.prototype[name];
    Object.defineProperty(Range.prototype, name, {
      configurable: true,
      value(this: Range) {
        // This reads the stack of this very call, not the page, so one instant is the answer.
        if (inView()) {
          const beyond = reachesBeyond(this);
          boxes.push({ beyond, kind: `Range.${name}`, length: this.toString().length });
        }
        return Reflect.apply(original, this, []);
      },
      writable: true,
    });
  }
  const elementBox = Element.prototype.getBoundingClientRect;
  Object.defineProperty(Element.prototype, "getBoundingClientRect", {
    configurable: true,
    value(this: Element) {
      // This reads the stack of this very call, not the page, so one instant is the answer.
      if (inView()) {
        let beyond = true;
        if (this.parentNode !== null) {
          const measured = document.createRange();
          measured.selectNode(this);
          beyond = reachesBeyond(measured);
        }
        const length = (this.textContent ?? "").length;
        boxes.push({ beyond, kind: "Element.getBoundingClientRect", length });
      }
      return Reflect.apply(elementBox, this, []);
    },
    writable: true,
  });
}

/** The audit's boxes for its `OBS` line: for each kind of call, how many read the focus's own
 *  node, how many reached beyond it and the widest text one measured; and over every call, how
 *  many reached beyond and the widest. */
function auditReading(boxes: BoxRead[]) {
  const reads: Record<string, { beyond: number; own: number; widest: number }> = {};
  for (const box of boxes) {
    reads[box.kind] ??= { beyond: 0, own: 0, widest: 0 };
    const read = reads[box.kind];
    if (box.beyond) read.beyond += 1;
    else read.own += 1;
    read.widest = Math.max(read.widest, box.length);
  }
  return {
    beyond: boxes.filter((box) => box.beyond).length,
    reads,
    run: "audit",
    widest: Math.max(0, ...boxes.map((box) => box.length)),
  };
}

/** The page's selection, or null when it holds none: whether it is collapsed, its text, and the
 *  text of the paragraph its focus is in. */
function selectionOf(page: Page) {
  return page.evaluate(() => {
    const selection = window.getSelection();
    if (selection === null || selection.rangeCount === 0) return null;
    const focus = selection.focusNode;
    const element = focus instanceof Element ? focus : focus?.parentElement;
    return {
      collapsed: selection.isCollapsed,
      focusParagraph: element?.closest("p")?.textContent ?? null,
      text: selection.toString(),
    };
  });
}

/** Opens the document in `page`, alice's, and in a page of bob's with his caret at its end, has
 *  `page` hold Mod+A's selection with its editor focused, and runs `run` with bob's page. Then it
 *  holds that the editor kept its focus and its selection. */
async function withHeldSelection(
  browser: Browser,
  page: Page,
  run: (other: Page) => Promise<void>
): Promise<void> {
  await createProject({ key: "CORE", name: "CORE" });
  const issue = await createIssue({
    project: "CORE",
    spec: bigDocument(),
    title: "In-view cost",
  });
  const editor = documentEditor(page);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await Promise.all([openSpec(page, issue.key, LAST), openSpec(other, issue.key, LAST)]);
    await placeCaret(other, "after", LAST);

    await placeCaret(page, "after", FIRST);
    await page.keyboard.press("ControlOrMeta+a");
    await expect.poll(() => selectionOf(page)).toMatchObject(HELD.before);
    await expect(editor).toBeFocused();

    await run(other);

    await expect(editor).toBeFocused();
    await expect.poll(() => selectionOf(page)).toMatchObject(HELD.after);
  } finally {
    await bob.close();
  }
}

/** Types `TYPED` in `other` a tenth of a second apart, and waits until `page` shows all of it. */
async function typeAtTheEnd(other: Page, page: Page): Promise<void> {
  await other.keyboard.type(TYPED, { delay: 100 });
  await expect(documentEditor(page)).toContainText(`${LAST}${TYPED}`, { timeout: 60_000 });
}

// SLOW(>=2s): two readers open a 1804-block document, and one types 20 characters a tenth of a
// second apart while the other's page records each box its in-view test reads.
test(`in-view boxes of S select-all ${BLOCKS} stay within the focus's node`, async ({
  browser,
  page,
}) => {
  // Each page builds 1804 blocks, the typing takes two seconds and the audit takes a stack for
  // each box the in-view test reads; four times the default is room.
  test.setTimeout(240_000);
  await page.addInitScript(auditInViewBoxes);
  await withHeldSelection(browser, page, async (other) => {
    // The in-view test runs on each remote change, so the record starts with the typing's.
    await page.evaluate(() => {
      (window as unknown as AuditWindow).inViewBoxes.length = 0;
    });
    await typeAtTheEnd(other, page);
    const boxes = await page.evaluate(() => (window as unknown as AuditWindow).inViewBoxes);
    const reading = auditReading(boxes);
    console.log(`OBS S.select-all.${BLOCKS}.audit ${JSON.stringify(reading)}`);
    expect(boxes.length, "the boxes the in-view test read while bob typed").toBeGreaterThan(0);
    expect(
      reading.beyond,
      `the boxes the in-view test read beyond the focus's own node: ${JSON.stringify(reading)}`
    ).toBe(0);
  });
});
