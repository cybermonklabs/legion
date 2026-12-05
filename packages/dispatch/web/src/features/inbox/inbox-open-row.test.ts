import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { landingReadOf } from "../../api/queries";
import type { InboxRow, MyReplyRow } from "../../api/types";
import { userPreferenceStorageKey } from "../shell/user-preference-key";
import {
  type FoldedByGrouping,
  type FoldStore,
  foldedBands,
  storedFoldsByLogin,
} from "./folded-groups";
import { LATER_GROUP_KEY } from "./grouping";
import { drawnRows, inboxBands, inboxCandidates, inboxShown } from "./inbox-list";
import { parseInboxSearch, useInboxRoute } from "./inbox-route";
import { type PlacedRow, usePaneSelection } from "./pane-selection";
import { sectionOf } from "./sections";

/** One Inbox address, the folds a browser keeps and the rows its two reads answer; the landing
 *  query the page sends for them, and the row the Inbox opens there, null for none. */
interface InboxOpenRowEntry {
  readonly name: string;
  readonly viewer: string;
  readonly now: string;
  readonly search: string;
  readonly folds: Readonly<Record<string, FoldedByGrouping>>;
  readonly asks: readonly InboxRow[];
  readonly threads: readonly MyReplyRow[];
  readonly query: Readonly<Record<string, string | readonly string[]>>;
  readonly opened: string | null;
}

/** The one table of those rows, read from where the server's tests read it
 *  (`TestInboxOpenRowMatchesTheSharedTable` in `api/inbox_pick_test.go`): the landing names the
 *  row the Inbox opens by the server's pick from the query the page sends, and the page opens the
 *  row its reading column selects as it lands (`usePaneSelection`), so a row the two pick
 *  differently is a row the landing names in vain. */
const INBOX_OPEN_ROWS: readonly InboxOpenRowEntry[] = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../../../envoy/internal/dispatch/api/testdata/inbox-open-row.json",
        import.meta.url
      )
    ),
    "utf8"
  )
);

/** What a landing draws of every band: its first page, and no write out. */
const FIRST_PAGES: ReadonlyMap<string, number> = new Map();
const NO_WRITES: ReadonlySet<string> = new Set();

/** A browser's store holding `folds` as each login's preference writes them. */
function storeOf(folds: Readonly<Record<string, FoldedByGrouping>>): FoldStore {
  const entries = Object.entries(folds).map(
    ([login, stored]) =>
      [userPreferenceStorageKey(login, "inbox.folded-groups"), JSON.stringify(stored)] as const
  );
  return {
    getItem: (key) => entries.find(([stored]) => stored === key)?.[1] ?? null,
    key: (index) => entries[index]?.[0] ?? null,
    length: entries.length,
  };
}

/**
 * The row the Inbox's reading column selects as the page lands on `entry`'s address with
 * `folded` shut, beside the list: the column's own selection (`usePaneSelection`), handed what
 * `Inbox.tsx` hands it - the address it is on, which the selection writes its pick into, the
 * rows it draws of each band from the two reads (`drawnRows`: a landing's first page of each and
 * no write out) and every row the bands hold, and the band it opens for a row the address names
 * in the folded Later (`openFoldedBand`) - and read once its effects have settled.
 */
function landedSelection(
  entry: InboxOpenRowEntry,
  folded: ReadonlySet<string>
): string | undefined {
  const now = Date.parse(entry.now);
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(MemoryRouter, { initialEntries: [`/${entry.search}`] }, children);
  const { result, unmount } = renderHook(
    () => {
      const [route] = useInboxRoute();
      const [shut, setShut] = useState(folded);
      const presented = useRef<readonly PlacedRow[]>([]);
      const listRef = useRef<HTMLElement>(null);
      const region = useRef<HTMLElement>(null);
      const candidates = inboxCandidates(
        route,
        { asks: entry.asks, threads: entry.threads.map((thread) => ({ kind: "thread", thread })) },
        now
      );
      const shown = inboxShown(candidates, route, entry.viewer);
      const bands = inboxBands(shown, route, entry.viewer, now);
      const selection = usePaneSelection({
        bulkSnoozing: NO_WRITES,
        candidates,
        columns: true,
        filter: route,
        leftByReader: () => false,
        listRef,
        onOpenRowLeft: () => {},
        openFoldedBand: () =>
          setShut((current) => new Set([...current].filter((key) => key !== LATER_GROUP_KEY))),
        pane: true,
        presented,
        region,
        rowsReady: true,
        snoozeRefused: () => false,
        snoozing: NO_WRITES,
      });
      // Every row the bands hold, each under its band and in its turn band, and of them the rows
      // the list draws, which are the rows the reader can see.
      const listed: PlacedRow[] = bands.flatMap((band) =>
        band.rows.map((row) => ({ group: band.key, row, section: sectionOf(row, now) ?? "human" }))
      );
      const drawn = new Set(
        bands.flatMap((band) =>
          drawnRows(band.key, band.rows, {
            dismissed: route.show === "dismissed",
            folded: shut,
            pages: FIRST_PAGES,
            snoozing: NO_WRITES,
          })
        )
      );
      presented.current = listed.filter((placed) => drawn.has(placed.row));
      selection.showing(listed);
      return selection.id;
    },
    { wrapper }
  );
  const opened = result.current;
  unmount();
  return opened;
}

test("the shared Inbox open-row table has entries", () => {
  expect(INBOX_OPEN_ROWS.length).toBeGreaterThan(0);
});

test.each(INBOX_OPEN_ROWS.map((entry) => [entry.name, entry] as const))("%s", (_name, entry) => {
  const store = storeOf(entry.folds);
  // The landing read the page sends from the address and the folds this browser keeps, with the
  // reading column shown (`columns: true` in `landedSelection`).
  expect(landingReadOf("/", entry.search, { readingColumn: true, store })).toEqual(entry.query);
  const folded = foldedBands(
    storedFoldsByLogin(store).get(entry.viewer) ?? {},
    parseInboxSearch(entry.search).group ?? "priority"
  );
  expect(landedSelection(entry, folded) ?? null).toBe(entry.opened);
});
