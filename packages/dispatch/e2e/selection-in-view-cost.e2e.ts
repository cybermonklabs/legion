/** @stack real two readers share one document's live room: one types while the other, with the
 *  editor focused, holds a selection, and each row reads what a remote character costs that
 *  reader */
import { createIssue, createProject } from "./api";
import { BLOCKS, bigDocument, FIRST, LAST, TYPED } from "./big-document";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

const HELD = {
  "select-all": {
    after: {
      collapsed: false,
      text: expect.stringMatching(new RegExp(`${FIRST}[\\s\\S]*${LAST}${TYPED}`)),
    },
    before: {
      collapsed: false,
      text: expect.stringMatching(new RegExp(`${FIRST}[\\s\\S]*${LAST}`)),
    },
  },
};

type BoxRead = { beyond: boolean; kind: string; length: number };

type AuditWindow = { inViewBoxes: BoxRead[] };

function auditInViewBoxes(): void {
  const boxes: BoxRead[] = [];
  (window as unknown as AuditWindow).inViewBoxes = boxes;
  const inView = () => (new Error().stack ?? "").includes("_isDomSelectionInView");
  const skipEmptyText = (node: Node | null, forward: boolean): Node | null => {
    let at = node;
    while (at?.nodeType === Node.TEXT_NODE && (at as Text).length === 0) {
      at = forward ? at.nextSibling : at.previousSibling;
    }
    return at;
  };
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
    await expect.poll(() => selectionOf(page)).toMatchObject(HELD["select-all"].before);
    await expect(editor).toBeFocused();

    await run(other);

    await expect(editor).toBeFocused();
    await expect.poll(() => selectionOf(page)).toMatchObject(HELD["select-all"].after);
  } finally {
    await bob.close();
  }
}

async function typeAtTheEnd(other: Page, page: Page): Promise<void> {
  await other.keyboard.type(TYPED);
  await expect(documentEditor(page)).toContainText(`${LAST}${TYPED}`, { timeout: 60_000 });
}

// SLOW(>=2s): two readers open a 1804-block document, and one types 20 characters a tenth of a
test(`in-view boxes of S select-all ${BLOCKS} stay within the focus's node`, async ({
  browser,
  page,
}) => {
  test.setTimeout(240_000);
  await page.addInitScript(auditInViewBoxes);
  await withHeldSelection(browser, page, async (other) => {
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
