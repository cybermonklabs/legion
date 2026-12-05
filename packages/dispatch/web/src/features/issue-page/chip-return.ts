import {
  createContext,
  createElement,
  type PropsWithChildren,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { parsePath, useLocation } from "react-router-dom";

import { parseIssuePath } from "../refs/page-routes";
import { isPlainClick } from "../refs/picture-lightbox";
import { DOCUMENT_OPEN_ATTRIBUTE } from "./DocumentsList";

/** A row of the outline or of a view. */
const ROW = "[data-node-row]";

/**
 * The marks that tell apart the links a row draws to one address: the chip in the row's words
 * (`RowText.tsx`) and the node's own chip (`NodeRow.tsx`). The two are drawn by different reads,
 * so either may be drawn first, and a row drawn again may draw one before the other.
 */
export const CHIP_MARKS = ["data-row-chip", "data-chip-name"] as const;

/** Which of a row's links to one address a link is (`CHIP_MARKS`). */
export type ChipMark = (typeof CHIP_MARKS)[number];

/** The mark `link` carries (`CHIP_MARKS`), or undefined where it carries none. */
function chipMarkOf(link: Element): ChipMark | undefined {
  return CHIP_MARKS.find((mark) => link.hasAttribute(mark));
}

/** The links `row` draws to `href` that carry `mark`, or no mark where it is undefined, in the
 *  order the row draws them. */
export function markedLinks(
  row: Element,
  href: string,
  mark: ChipMark | undefined
): HTMLAnchorElement[] {
  return [...row.querySelectorAll<HTMLAnchorElement>(`a[href="${CSS.escape(href)}"]`)].filter(
    (link) => chipMarkOf(link) === mark
  );
}

/**
 * A chip's follow to a document of the issue (part N's R1, R2): what the document it opened goes
 * back to by Escape, the view and the row that hold the chip, with the focus on the chip. It names
 * the row and the link, not their elements: the stage draws the document alone, so the row that
 * held the chip leaves the page with the follow, and the row drawn again on the way back is
 * another element. A row may draw more than one link to the document, so the link is named by its
 * `href`, its mark and its place among the row's links of that `href` and that mark
 * (`markedLinks`), which hold whichever of them the row draws first.
 */
export interface ChipRecord {
  /** The address the chip was pressed at, the view and the row that hold it: its path, its
   *  search and its fragment. */
  readonly address: string;
  /** The chip's `href`, as the row draws it, by which the row drawn again names it. */
  readonly href: string;
  /** The chip's place among the row's links of its `href` and its `mark`, from 0. */
  readonly index: number;
  /** The chip's mark (`CHIP_MARKS`), undefined for a link that carries none. */
  readonly mark: ChipMark | undefined;
  /** The row that held the chip: its key (`data-row-key`, `tree-keys.ts`' `rowKeyOf`), or its
   *  node's id where a view's row carries no key. */
  readonly row: string;
}

/**
 * A follow of a link outside every row to a document of the issue - in Details, in the header,
 * in an opened document - which hands the location no state of its own (part N's R2): what the
 * document it opened goes back to through Documents' list, the address the link was pressed at.
 * It names no row, which tells it from a chip's record.
 */
export interface LinkRecord {
  /** The address the link was pressed at: its path, its search and its fragment. */
  readonly address: string;
  readonly row?: undefined;
}

/** The record of the follow that drew a document's location: a chip's or a link's. */
export type FollowRecord = ChipRecord | LinkRecord;

/** How many locations of the page's life keep their records: the newest. A document whose record
 *  was dropped goes back through Documents' list as a cold load does. */
export const KEPT_RECORDS = 100;

/** The page's records of follows, as a slot reads them (`useFollowRecord`). */
export interface FollowRecords {
  /**
   * Puts the record of the location the router holds under the location the next navigation
   * writes, where that location's path is `to`'s: a version picked in a document a chip opened,
   * and a rewrite of such a document's address, are the chip's document still, and go back to its
   * row. Called before the navigation; a location with no record carries none.
   */
  readonly carry: (to: string) => void;
  /** The record of the follow that drew the location the router holds, if one did. */
  readonly record: FollowRecord | undefined;
}

/** No record and nothing to carry, outside the page's provider. */
const NO_RECORDS: FollowRecords = { carry: () => {}, record: undefined };

const FollowRecordsContext = createContext<FollowRecords>(NO_RECORDS);

/** The path of the document of the issue `issueKey` that `link` opens on this page - its own
 *  address, `/issues/<key>/artifacts/<slug>` - or undefined where it opens anything else: an
 *  address of another issue, of another origin, no document, or an href the URL parser refuses. */
function documentPath(link: HTMLAnchorElement, issueKey: string): string | undefined {
  let url: URL;
  try {
    url = new URL(link.href, window.location.href);
  } catch {
    return undefined;
  }
  if (url.origin !== window.location.origin) return undefined;
  const route = parseIssuePath(url.pathname, url.search);
  return route?.kind === "artifact" && route.key === issueKey ? url.pathname : undefined;
}

/** `held` with `record` under the location `key`, the newest, and the oldest dropped past
 *  `KEPT_RECORDS`. */
function keepNewest(
  held: ReadonlyMap<string, FollowRecord>,
  key: string,
  record: FollowRecord
): ReadonlyMap<string, FollowRecord> {
  const kept = new Map(held);
  kept.delete(key);
  kept.set(key, record);
  for (const oldest of kept.keys()) {
    if (kept.size <= KEPT_RECORDS) break;
    kept.delete(oldest);
  }
  return kept;
}

/**
 * The page's records of the follows that opened a document of the issue, by the location each
 * drew. A chip that names a document is drawn by part G's `RowText.tsx`, whose follow navigates
 * in place and hands the location no state, and whose follow this part leaves as it is (root R39
 * loads `RowText.tsx` in Dashboard's chunk); so is every link outside a row, in Details - which
 * the shell draws outside the page's root - in the header and in an opened document, whose parts
 * draw them. So the page hears each follow itself: one listener on the document, in the capture
 * phase - before the link's own follow moves the router - records each plain activation of a link
 * to a document of this issue, with the address it was pressed at: for a link inside a row, the
 * chip, its row and its place there (`ChipRecord`); for a link outside every row, the address
 * alone (`LinkRecord`). A press with a key held, a link that downloads or names a window of its
 * own, which the browser follows elsewhere, records nothing; nor does a row of Documents' list,
 * which hands its document its way back itself (`DocumentsList.tsx`).
 *
 * A record is the location's that the follow then draws, kept by that location's key, so it is
 * read again on Back to the document and on no other location; a version picked in a document a
 * chip opened, a rewrite of its address and the filter by words beside it take it with them
 * (`carry`). The records are kept in a map of the newest `KEPT_RECORDS` locations, so Back to a
 * document a chip opened, after a link followed out of it, reads the chip's record still. The map
 * is state, set in a layout effect as the router draws the location; until then the record
 * waiting for that location is read from where the press or the carry left it, so the commit
 * that draws the location draws it with its record already - the view row, which turns Documents
 * on for every document but a chip's, never drops the words box from under a reader typing
 * beside a chip's document - and the stage's Escape reads the same. The page holds one
 * (`FollowRecordProvider`).
 */
function useChipRecord(issueKey: string): FollowRecords {
  const location = useLocation();
  const here = useRef(location);
  // The record for the next location the router draws whose path is `path`, recorded as a link
  // is pressed or as a navigation carries one (`carry`) at the location `from`, until the router
  // draws the next location.
  const pending = useRef<
    { readonly from: string; readonly path: string; readonly record: FollowRecord } | undefined
  >(undefined);
  const [records, setRecords] = useState<ReadonlyMap<string, FollowRecord>>(() => new Map());
  useLayoutEffect(() => {
    here.current = location;
    const waiting = pending.current;
    // A record asked for in the commit of the location it was asked at waits for the next one.
    if (waiting === undefined || waiting.from === location.key) return;
    pending.current = undefined;
    if (waiting.path !== location.pathname) return;
    setRecords((held) => keepNewest(held, location.key, waiting.record));
  }, [location]);
  useEffect(() => {
    const press = (event: MouseEvent) => {
      if (!isPlainClick(event)) return;
      const link = event.target instanceof Element ? event.target.closest("a[href]") : null;
      if (!(link instanceof HTMLAnchorElement)) return;
      if (link.hasAttribute("download") || link.target !== "") return;
      if (link.hasAttribute(DOCUMENT_OPEN_ATTRIBUTE)) return;
      const href = link.getAttribute("href");
      const path = documentPath(link, issueKey);
      if (href === null || path === undefined) return;
      const { hash, key: from, pathname, search } = here.current;
      const address = `${pathname}${search}${hash}`;
      const row = link.closest<HTMLElement>(ROW);
      if (row === null) {
        pending.current = { from, path, record: { address } };
        return;
      }
      const key = row.dataset.rowKey ?? row.dataset.nodeId;
      if (key === undefined) return;
      const mark = chipMarkOf(link);
      const index = markedLinks(row, href, mark).indexOf(link);
      pending.current = { from, path, record: { address, href, index, mark, row: key } };
    };
    document.addEventListener("click", press, true);
    return () => document.removeEventListener("click", press, true);
  }, [issueKey]);
  const key = location.key;
  const waiting = pending.current;
  const record =
    records.get(key) ??
    (waiting !== undefined && waiting.from !== key && waiting.path === location.pathname
      ? waiting.record
      : undefined);
  const carry = useCallback(
    (to: string) => {
      if (record !== undefined) {
        pending.current = { from: key, path: parsePath(to).pathname ?? "", record };
      }
    },
    [key, record]
  );
  return useMemo(() => ({ carry, record }), [carry, record]);
}

/**
 * Holds the page's records of the follows that opened a document of the issue `issueKey`
 * (`useChipRecord`), above every slot that reads one: the view row (`view-row-tools.tsx`), the
 * stage's Escape (`escape-order.ts`) and every in-page navigation that opens a document
 * (`document-address.ts`' `useOpenDocument`) read the one record of one listener.
 */
export function FollowRecordProvider({
  children,
  issueKey,
}: PropsWithChildren<{ readonly issueKey: string }>): ReactNode {
  return createElement(FollowRecordsContext.Provider, { value: useChipRecord(issueKey) }, children);
}

/** The record of the follow that drew the location the router holds, and its carry, from the
 *  nearest `FollowRecordProvider`: no record, and a carry that does nothing, outside one. */
export function useFollowRecord(): FollowRecords {
  return useContext(FollowRecordsContext);
}
