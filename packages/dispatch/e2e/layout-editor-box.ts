import type { Page } from "@playwright/test";

/** What a load read at the moment `holdBoxInRow` (`web/src/features/issue-page/node-caret.ts`)
 *  wrote a staged editor box's inline `max-height`: the rule's own inputs, as it reads them. */
interface EditorBoxHold {
  readonly rowKey: string | null;
  readonly value: string;
  readonly windowHeight: number;
  /** `--issue-identity-height` and `--issue-composer-height` as published then. */
  readonly identity: string;
  readonly composer: string;
  readonly rowTop: number;
  readonly rowBottom: number;
  readonly boxTop: number;
  readonly boxBottom: number;
  /** One line of the box's editor, in px. */
  readonly line: number;
}

interface EditorBoxWindow extends Window {
  __editorBoxHolds?: EditorBoxHold[];
  __editorBoxProbeError?: string;
}

/** A staged editor box drawn with an inline `max-height`, and the last hold read for it. */
export interface EditorBoxReading {
  readonly rowKey: string | null;
  readonly maxHeight: string;
  readonly hold: EditorBoxHold | undefined;
}

export interface EditorBoxCapReading {
  readonly boxes: readonly EditorBoxReading[];
  readonly probeError: string | undefined;
}

/**
 * Records, in every document of the page's context, each change of a staged editor box's
 * (`[data-editor-box]`) inline `max-height` with the inputs `holdBoxInRow` read for it: the
 * window's height, the published identity band and composer heights, and where the row and the
 * box stood on the screen. The rule reads the box's own box (`getBoundingClientRect`) last before
 * it writes the height, and nothing between the two writes, so each read of a box's box is kept,
 * with every input beside it, under the height the box had then; a change of the height takes the
 * last read kept under the height it changed from. That read comes before the rule brings the row
 * on screen, so the box's top is the one the rule read. Chrome sets a style's properties through a
 * named setter that no script can wrap, which is why the read and not the write is where the
 * inputs are taken. Nothing the page reads or writes changes.
 */
export async function installEditorBoxProbe(page: Page): Promise<void> {
  await page.context().addInitScript(() => {
    const win = window as EditorBoxWindow;
    const holds: EditorBoxHold[] = [];
    win.__editorBoxHolds = holds;
    const ownBox = Element.prototype.getBoundingClientRect;
    type Inputs = Omit<EditorBoxHold, "value">;
    const reads = new WeakMap<Element, Map<string, Inputs>>();
    const scratch = document.createElement("div");
    const heights = new MutationObserver((records) => {
      for (const record of records) {
        const box = record.target as HTMLElement;
        scratch.setAttribute("style", record.oldValue ?? "");
        const before = scratch.style.maxHeight;
        const value = box.style.maxHeight;
        if (value === before) continue;
        const inputs = reads.get(box)?.get(before);
        if (inputs === undefined) {
          win.__editorBoxProbeError = `no read of the box came before its max-height changed from "${before}" to "${value}"`;
          continue;
        }
        holds.push({ ...inputs, value });
      }
    });
    Element.prototype.getBoundingClientRect = function (this: Element): DOMRect {
      const rect = ownBox.call(this);
      if (!(this instanceof HTMLElement) || !this.hasAttribute("data-editor-box")) return rect;
      const row = this.closest("[data-node-row]");
      if (row === null) return rect;
      let kept = reads.get(this);
      if (kept === undefined) {
        kept = new Map();
        reads.set(this, kept);
        heights.observe(this, { attributeFilter: ["style"], attributeOldValue: true });
      }
      const published = getComputedStyle(document.documentElement);
      const editable = this.querySelector('[contenteditable="true"]') ?? this;
      const style = getComputedStyle(editable);
      const line = Number.parseFloat(style.lineHeight);
      const rowRect = ownBox.call(row);
      kept.set(this.style.maxHeight, {
        boxBottom: rect.bottom,
        boxTop: rect.top,
        composer: published.getPropertyValue("--issue-composer-height").trim(),
        identity: published.getPropertyValue("--issue-identity-height").trim(),
        line: Number.isFinite(line) ? line : 1.2 * Number.parseFloat(style.fontSize),
        rowBottom: rowRect.bottom,
        rowKey: row.getAttribute("data-row-key"),
        rowTop: rowRect.top,
        windowHeight: window.innerHeight,
      });
      return rect;
    };
  });
}

/** Reads each staged editor box the current document draws with an inline `max-height`, with
 *  the last hold `installEditorBoxProbe` recorded for it. Runs in the page. */
export function readEditorBoxCaps(): EditorBoxCapReading {
  const win = window as EditorBoxWindow;
  const holds = win.__editorBoxHolds ?? [];
  const boxes = [...document.querySelectorAll<HTMLElement>("[data-editor-box]")]
    .filter((box) => box.style.maxHeight !== "")
    .map((box) => {
      const rowKey = box.closest("[data-node-row]")?.getAttribute("data-row-key") ?? null;
      return {
        hold: [...holds].reverse().find((hold) => hold.rowKey === rowKey),
        maxHeight: box.style.maxHeight,
        rowKey,
      };
    });
  return {
    boxes,
    probeError:
      win.__editorBoxHolds === undefined
        ? "installEditorBoxProbe is not installed in this document"
        : win.__editorBoxProbeError,
  };
}

/** A published height as `holdBoxInRow` reads it: 0 where it is not a number. */
function publishedHeight(value: string): number {
  const height = Number.parseFloat(value);
  return Number.isFinite(height) ? height : 0;
}

/**
 * The cap `holdBoxInRow` gives a box from the inputs it read: the room between the identity band
 * and the composer that the row leaves its box, or, for a row low on the screen, the room under
 * the box's top, at least half that room and at least three of the editor's lines, in whole px.
 * Written here again, from the rule's own words, so that a change to the rule's inputs fails the
 * reading rather than moving the check with it.
 */
export function editorBoxCapOf(hold: EditorBoxHold): number {
  const floor = hold.windowHeight - publishedHeight(hold.composer);
  const room = floor - publishedHeight(hold.identity);
  const below = hold.rowBottom - hold.boxBottom;
  const fits = room - (hold.boxTop - hold.rowTop) - below;
  const under = floor - hold.boxTop - below;
  return Math.floor(Math.max(3 * hold.line, Math.min(fits, Math.max(under, fits / 2))));
}

/** The staged editor box's cap a load checked, for the reference to take (`bodyReferenceStyle`). */
export interface CheckedEditorBoxCap {
  readonly rowKey: string;
  readonly cap: number;
}

/**
 * Fails each staged editor box whose inline `max-height` is not, within 1 px, the cap
 * `holdBoxInRow` gives it from the inputs this load's own hold read, naming the box, both values
 * and the inputs. Answers the failures and the one checked cap, where the load draws one box.
 */
export function judgeEditorBoxCaps(
  load: string,
  reading: EditorBoxCapReading
): { failures: string[]; checked: CheckedEditorBoxCap | undefined } {
  const failures: string[] = [];
  if (reading.probeError !== undefined) failures.push(`${load}: ${reading.probeError}`);
  for (const box of reading.boxes) {
    const name = `${load}: the staged editor box [data-editor-box] in row ${box.rowKey ?? "(no row key)"}`;
    const { hold } = box;
    if (hold === undefined) {
      failures.push(`${name} has max-height ${box.maxHeight}, and no hold of it was read`);
      continue;
    }
    if (hold.value !== box.maxHeight) {
      failures.push(
        `${name} has max-height ${box.maxHeight}, but holdBoxInRow last wrote ${hold.value}`
      );
      continue;
    }
    const expected = editorBoxCapOf(hold);
    const drawn = Number.parseFloat(box.maxHeight);
    if (!Number.isFinite(drawn) || Math.abs(drawn - expected) > 1) {
      failures.push(
        `${name} has max-height ${box.maxHeight}, but holdBoxInRow's cap from this load's inputs is ${expected}px (window height ${hold.windowHeight}, --issue-identity-height ${hold.identity || "unset"}, --issue-composer-height ${hold.composer || "unset"}, box top ${hold.boxTop}, row ${hold.rowTop} to ${hold.rowBottom}, box bottom ${hold.boxBottom}, line ${hold.line})`
      );
    }
  }
  const [only] = reading.boxes;
  const checked =
    failures.length === 0 && reading.boxes.length === 1 && only?.rowKey != null
      ? { cap: Number.parseFloat(only.maxHeight), rowKey: only.rowKey }
      : undefined;
  if (failures.length === 0 && reading.boxes.length > 1)
    failures.push(`${load}: ${reading.boxes.length} staged editor boxes are held at once`);
  return { checked, failures };
}
