import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { TABLE_FRAME_MARKS } from "@legion/proof-editor/table-frame-marks";

import type { MarkdownEngine } from "../features/refs/markdown-engine";
import type { PaintOutlets } from "../features/refs/reconcile-markdown";
import { hostLinksReferences, type ReferenceHost } from "../features/refs/reference-host";
import { focusLost } from "./focus-place";
import { readMarkdownTable, readTableColumns } from "./markdown-table-cells";
import { copyFramedTables, type FramedTableCopy } from "./markdown-table-copy";
import { domTableFrameHost, keepFrameControls, tableNodesOf } from "./markdown-table-dom-host";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";

/** A row of the new issue page's outline, whose `RowText` owns the tab stop of each box in its
 *  words that scrolls, a table frame's among them (`useOutOfTabOrder`'s `keepScrollers`). Words
 *  the page draws outside a row - a handoff in the History - leave the stop to the frame. */
export const OUTLINE_ROW = "[data-node-row]";

/**
 * What a paint (`useRenderedMarkdown`) does with the tables it framed, part of the table's own
 * code (`markdown-table-part.ts`), which is in by the time a paint runs: their hosts, the focus a
 * repaint keeps in their controls, and the page's one copy handler for framed tables.
 */

/** The tables of a complete paint, each in its frame: the host the frame's controls are drawn
 *  into (`MarkdownTableFrames`), what a copy of what they show reads (`copyFramedTables`), and the
 *  engine of the paint, which paints the rows such a copy writes. */
export interface PaintedTables {
  readonly hosts: readonly MarkdownTableFrameHost[];
  readonly copies: readonly FramedTableCopy[];
  readonly engine: MarkdownEngine;
}

/** `focused` where it is inside one of `hosts`'s portal containers, else null: a repaint that
 *  replaces the body takes those containers off the page for the length of the paint before
 *  putting them into the new frames (`keepFrameControls`), and the browser drops focus from an
 *  element that leaves the page. */
function focusedFrameControl(
  hosts: readonly MarkdownTableFrameHost[],
  focused: Element | null
): HTMLElement | null {
  if (!(focused instanceof HTMLElement)) return null;
  for (const host of hosts) {
    if (
      host.bar.contains(focused) ||
      host.headers.some(({ controls }) => controls.contains(focused))
    ) {
      return focused;
    }
  }
  return null;
}

/** Gives `control` its focus back (with its text selection where it is a field) once a paint has
 *  put its container back in `element`, and nothing else took the focus meanwhile. */
function restoreFrameFocus(control: HTMLElement, element: HTMLElement): void {
  if (!control.isConnected || !element.contains(control) || !focusLost()) {
    return;
  }
  const text =
    control instanceof HTMLInputElement || control instanceof HTMLTextAreaElement
      ? {
          direction: control.selectionDirection ?? undefined,
          end: control.selectionEnd,
          start: control.selectionStart,
        }
      : null;
  control.focus({ preventScroll: true });
  if (text !== null && text.start !== null && text.end !== null) {
    try {
      (control as HTMLInputElement | HTMLTextAreaElement).setSelectionRange(
        text.start,
        text.end,
        text.direction
      );
    } catch {
      // Input types that do not support selection ranges throw InvalidStateError.
    }
  }
}

/** How many paints have framed tables on the page, which each host's `revision` is: a host is the
 *  paint's, and a frame reads its table again only for a host of another paint. */
let tablePaints = 0;

/**
 * The tables a complete paint framed under `element` (`MarkdownBody`'s `finishBlock`), read off
 * the element once the paint is in it - the frames a preserving paint kept as well as those it put
 * in - with the engine that painted them, under `tableKey` (`collectTables`). The portal
 * containers of the last paint's tables (`previous`) that left the page move into their new
 * frames; a preserving paint's outlets (`blockPaint`, where it is this element's) follow them; and
 * the focus that was in one of them before the paint (`focused`) comes back. None where the paint
 * framed no table, or where its host is one control itself - a link, a button -, which holds no
 * control of a frame's.
 */
export function paintedTables(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  engine: MarkdownEngine,
  tableKey: string,
  host: ReferenceHost,
  previous: PaintedTables | undefined,
  blockPaint: {
    current: { readonly element: HTMLElement; readonly outlets: PaintOutlets } | undefined;
  },
  focused: Element | null
): PaintedTables | undefined {
  const control = previous === undefined ? null : focusedFrameControl(previous.hosts, focused);
  tablePaints += 1;
  const swapped = new Map<HTMLElement, HTMLElement>();
  const tables =
    !hostLinksReferences(host) || element.querySelector(`[${TABLE_FRAME_MARKS.frame}]`) === null
      ? undefined
      : collectTables(element, parsed, tableKey, tablePaints, previous?.hosts ?? [], swapped);
  const paint = blockPaint.current;
  if (swapped.size > 0 && paint?.element === element) {
    blockPaint.current = { ...paint, outlets: movedOutlets(paint.outlets, swapped) };
  }
  if (control !== null) restoreFrameFocus(control, element);
  return tables === undefined ? undefined : { ...tables, engine };
}

/**
 * The tables `paintedTables` reads off `element`, each paired with
 * the table node of the parsed document its frame names (`TABLE_FRAME_MARKS.node`, which the paint
 * wrote from the node itself), with its frame host (`domTableFrameHost`): its view kept in the
 * page's store under `${tableKey}:${n}` for the n-th table node, its columns and the table read
 * from its node, and the box that scrolls it the frame's own tab stop except inside a row of the
 * new issue page. A frame that names no node of the document is reported and gets no host. None
 * where no frame names a node. Each host is the paint's (`revision`),
 * and its id is its view's key. Where `previous` holds a host for the same view key whose portal
 * containers left the page with the replaced paint, those containers move into the new frame
 * (`keepFrameControls`), so no portal changes its container and nothing in the frame mounts again.
 */
function collectTables(
  element: HTMLElement,
  parsed: ProseMirrorNode,
  tableKey: string,
  revision: number,
  previous: readonly MarkdownTableFrameHost[],
  swapped: Map<HTMLElement, HTMLElement>
): Omit<PaintedTables, "engine"> | undefined {
  const frames = element.querySelectorAll<HTMLElement>(`[${TABLE_FRAME_MARKS.frame}]`);
  const priorByKey =
    previous.length === 0
      ? undefined
      : new Map(previous.map((prior) => [prior.stateKey, prior] as const));
  const nodes = tableNodesOf(parsed);
  const ownsScrollStop = element.closest(OUTLINE_ROW) === null;
  const hosts: MarkdownTableFrameHost[] = [];
  const copies: FramedTableCopy[] = [];
  for (const frame of frames) {
    const mark = frame.getAttribute(TABLE_FRAME_MARKS.node);
    const ordinal = mark === null || !/^\d+$/.test(mark) ? -1 : Number(mark);
    const node = nodes[ordinal];
    if (node === undefined) {
      console.error(
        "Drawing a table's controls, its frame names no table node of the document",
        frame
      );
      continue;
    }
    const stateKey = `${tableKey}:${ordinal}`;
    const prior = priorByKey?.get(stateKey);
    if (prior !== undefined) keepFrameControls(frame, prior, swapped);
    hosts.push(
      domTableFrameHost(frame, {
        columns: readTableColumns(node),
        id: stateKey,
        ownsScrollStop,
        readTable: () => readMarkdownTable(node),
        revision,
        stateKey,
      })
    );
    // A post moves its own rows into the order that shows and hides the others
    // (`domTableFrameHost`), so the rows of the frame are what the copy reads.
    copies.push({ frame, order: null, readNode: () => node });
  }
  return hosts.length === 0 ? undefined : { copies, hosts };
}

/** `outlets` with each outlet of a fresh frame's portal container that `collectTables` swapped
 *  for the kept container (`swapped`, fresh to kept) under the kept one: a preserving paint's
 *  outlets then name the containers the page holds. */
function movedOutlets<Outlet>(
  outlets: ReadonlyMap<HTMLElement, Outlet>,
  swapped: ReadonlyMap<HTMLElement, HTMLElement>
): Map<HTMLElement, Outlet> {
  const moved = new Map(outlets);
  for (const [fresh, kept] of swapped) {
    const outlet = moved.get(fresh);
    if (outlet !== undefined) {
      moved.delete(fresh);
      moved.set(kept, outlet);
    }
  }
  return moved;
}

/** What each place that frames tables on the page hands the page's one copy handler for them
 *  (`copyShownTables`), by the place: each frame it holds now that a copy writes what shows of,
 *  read at the copy. */
const framedTables = new Map<object, () => readonly FramedTableCopy[]>();

/** How the copy handler reads the Markdown engine, which paints the rows it writes: handed in by
 *  each place that registers (`registerFramedTables`), as this part loads apart from the engine's
 *  module and imports none of it. */
let readEngine: () => MarkdownEngine | undefined = () => undefined;

/**
 * The copy of a selection that covers a framed table anywhere on the page - a post's or a frozen
 * one of a document editor's - whole or in part, wherever it starts: the rows that show, in the
 * order they show, in place of the rows the page holds (`copyFramedTables`), and the rest of what
 * the selection covers as it is, so a selection over tables of both kinds is written once. It is
 * one handler on the document, in the capture phase, so it writes the copy before the editor's
 * own copy and the page's copy of references (`copy-references.ts`) read the selection, which
 * both leave a copy written already alone; a selection that covers no such table it leaves to
 * them and the browser. A cut of such a selection writes the same copy and deletes nothing: the
 * editor's own cut would write every row in the order of the document, then delete the selection,
 * which a frozen table refuses whole, the words around the table with it.
 */
function copyShownTables(event: ClipboardEvent): void {
  const engine = readEngine();
  if (event.defaultPrevented || engine === undefined) {
    return;
  }
  const tables = [...framedTables.values()].flatMap((read) => read());
  if (tables.length > 0) {
    copyFramedTables(event, tables, engine);
  }
}

/** Hands the page's copy handler for framed tables (`copyShownTables`) the tables `read` answers,
 *  for `owner` - a painted element, an editor's frames - and answers the call that takes them off
 *  again; the handler reads the engine with `engine`. The handler is on the document while at
 *  least one owner is registered. */
export function registerFramedTables(
  owner: object,
  read: () => readonly FramedTableCopy[],
  engine: () => MarkdownEngine | undefined
): () => void {
  readEngine = engine;
  if (framedTables.size === 0) {
    document.addEventListener("copy", copyShownTables, true);
    document.addEventListener("cut", copyShownTables, true);
  }
  framedTables.set(owner, read);
  return () => {
    if (framedTables.get(owner) === read) {
      framedTables.delete(owner);
    }
    if (framedTables.size === 0) {
      document.removeEventListener("copy", copyShownTables, true);
      document.removeEventListener("cut", copyShownTables, true);
    }
  };
}
