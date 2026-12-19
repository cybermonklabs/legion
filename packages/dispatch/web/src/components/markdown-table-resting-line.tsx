import type { ReactNode, Ref } from "react";
import { ColumnsMenu } from "./ColumnsMenu";
import { type ColumnsMenuEntry, ColumnWidthRows } from "./column-width-rows";
import { CONTROL } from "./control-names";
import { BAR_BUTTON, BAR_COUNT, rowsText } from "./markdown-table-bar";
import { panelTriggerLook } from "./PanelTrigger";

/**
 * The line above a Markdown table at rest, and the copy of it a place draws before the table's
 * frame mounts (`drawRestingLine`): an editor draws the copy into each table's bar as it builds
 * the table's view, so a page of many tables draws each table with its line and none of its
 * frames until a person reaches one (`MarkdownTableFrame.tsx`). The copy is the same markup as
 * the line `RestingLine` draws with no sort (`markdown-table-frame.test.tsx` holds the two to
 * it), so the frame's own line takes its place with nothing on the screen moving.
 */

/** The mark on a copy of the line at rest, which the frame takes away as it draws its own. */
export const RESTING_LINE = "data-markdown-table-resting";

/** The line above a table at rest: the count of its rows, the Columns menu, **Search and filter**
 *  and, while a sort is on, its chip. */
export function RestingLine({
  chip,
  entries,
  onOpen,
  rowCount,
  triggerRef,
}: {
  readonly chip: ReactNode;
  readonly entries: readonly ColumnsMenuEntry[];
  readonly onOpen: () => void;
  readonly rowCount: number;
  readonly triggerRef: Ref<HTMLButtonElement>;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span className={BAR_COUNT}>{rowsText(rowCount)}</span>
      <ColumnsMenu rows={() => <ColumnWidthRows entries={entries} />} size="compact" />
      <button className={BAR_BUTTON} onClick={onOpen} ref={triggerRef} type="button">
        Search and filter
      </button>
      {chip}
    </div>
  );
}

/** Each document's copy of the line at rest with no count, which `drawRestingLine` copies again. */
const templates = new WeakMap<Document, HTMLElement>();

/** An element of `document` with its class, its attributes and its words. */
function element(
  document: Document,
  tag: "button" | "div" | "span",
  className: string,
  attributes: Readonly<Record<string, string>>,
  words = ""
): HTMLElement {
  const made = document.createElement(tag);
  made.className = className;
  for (const [name, value] of Object.entries(attributes)) made.setAttribute(name, value);
  if (words !== "") made.textContent = words;
  return made;
}

/** `RestingLine`'s markup with no sort, and `ColumnsMenu`'s closed trigger in it, as React draws
 *  them; the count is left for `drawRestingLine` to write. */
function templateOf(document: Document): HTMLElement {
  const known = templates.get(document);
  if (known !== undefined) return known;
  const line = element(document, "div", "flex flex-wrap items-center gap-2", {
    [RESTING_LINE]: "",
  });
  line.append(
    element(document, "span", BAR_COUNT, {}),
    element(
      document,
      "button",
      panelTriggerLook("compact"),
      {
        "aria-expanded": "false",
        "aria-haspopup": "dialog",
        "data-control": CONTROL.columnsMenu,
        type: "button",
      },
      "Columns"
    ),
    element(document, "button", BAR_BUTTON, { type: "button" }, "Search and filter")
  );
  templates.set(document, line);
  return line;
}

/** The copy of the line at rest `bar` holds, or null. */
export function restingLineIn(bar: HTMLElement): HTMLElement | null {
  const first = bar.firstElementChild;
  return first instanceof HTMLElement && first.hasAttribute(RESTING_LINE) ? first : null;
}

/** The buttons of the line the frame drew into `bar` itself, in the order they stand. */
export function frameLineButtons(bar: HTMLElement): HTMLButtonElement[] {
  return [...bar.querySelectorAll("button")].filter(
    (button) => button.closest(`[${RESTING_LINE}]`) === null
  );
}

/** Draws the copy of the line at rest into `bar`, counting `rowCount` rows: into an empty bar, or
 *  over a copy it drew before, and never over the frame's own line. */
export function drawRestingLine(bar: HTMLElement, rowCount: number): void {
  if (bar.firstElementChild !== null && restingLineIn(bar) === null) return;
  // A copy of an element is an element of the same kind.
  const line = templateOf(bar.ownerDocument).cloneNode(true) as HTMLElement;
  const count = line.firstElementChild;
  if (count !== null) count.textContent = rowsText(rowCount);
  bar.replaceChildren(line);
}
