import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { landingReadOf } from "../../api/queries";
import type { InboxRow, MyReplyRow } from "../../api/types";
import { userPreferenceStorageKey } from "../shell/user-preference-key";
import {
  type FoldedByGrouping,
  type FoldStore,
  foldedBands,
  storedFoldsByLogin,
} from "./folded-groups";
import { inboxBands, inboxCandidates, inboxColumnPick, inboxShown } from "./inbox-list";
import { parseInboxSearch } from "./inbox-route";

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
 *  row its reading column's own pick answers as it lands (`inboxColumnPick`, the one function
 *  `usePaneSelection` reads), so a row the two pick differently is a row the landing names in
 *  vain. */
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
 * The row the Inbox's reading column opens as the page lands on `entry`'s address with `folded`
 * shut: the column's own pick (`inboxColumnPick`), handed what `Inbox.tsx` holds as it lands -
 * every row the bands of the two reads hold, each under its band, the reader's hand over the
 * bands with each on its first page and no write out, and the address's `?item=`, which the list
 * has answered no address before.
 */
function landedSelection(
  entry: InboxOpenRowEntry,
  folded: ReadonlySet<string>
): string | undefined {
  const now = Date.parse(entry.now);
  const route = parseInboxSearch(entry.search);
  const candidates = inboxCandidates(
    route,
    { asks: entry.asks, threads: entry.threads.map((thread) => ({ kind: "thread", thread })) },
    now
  );
  const bands = inboxBands(inboxShown(candidates, route, entry.viewer), route, entry.viewer, now);
  const listed = bands.flatMap((band) => band.rows.map((row) => ({ group: band.key, row })));
  const view = {
    dismissed: route.show === "dismissed",
    folded,
    pages: FIRST_PAGES,
    snoozing: NO_WRITES,
  };
  return inboxColumnPick(listed, view, route.item, undefined).row;
}

test("the shared Inbox open-row table has entries", () => {
  expect(INBOX_OPEN_ROWS.length).toBeGreaterThan(0);
});

test.each(INBOX_OPEN_ROWS.map((entry) => [entry.name, entry] as const))("%s", (_name, entry) => {
  const store = storeOf(entry.folds);
  // The landing read the page sends from the address and the folds this browser keeps, with the
  // reading column shown beside the list, whose pick `landedSelection` answers.
  expect(landingReadOf("/", entry.search, { readingColumn: true, store })).toEqual(entry.query);
  const folded = foldedBands(
    storedFoldsByLogin(store).get(entry.viewer) ?? {},
    parseInboxSearch(entry.search).group ?? "priority"
  );
  expect(landedSelection(entry, folded) ?? null).toBe(entry.opened);
});
