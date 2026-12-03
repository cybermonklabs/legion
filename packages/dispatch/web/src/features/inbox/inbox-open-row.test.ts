import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { landingReadOf } from "../../api/queries";
import type { InboxRow, MyReplyRow } from "../../api/types";
import { parseInboxSearch } from "../refs/routes";
import { userPreferenceStorageKey } from "../shell/userPreference";
import {
  type FoldedByGrouping,
  type FoldStore,
  foldedBands,
  storedFoldsByLogin,
} from "./folded-groups";
import { inboxBands, inboxCandidates, inboxOpenRow, inboxShown } from "./inbox-list";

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
 *  row its own pick answers, so a row the two pick differently is a row the landing names in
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

test("the shared Inbox open-row table has entries", () => {
  expect(INBOX_OPEN_ROWS.length).toBeGreaterThan(0);
});

test.each(INBOX_OPEN_ROWS.map((entry) => [entry.name, entry] as const))("%s", (_name, entry) => {
  const store = storeOf(entry.folds);
  // The landing read the page sends from the address and the folds this browser keeps.
  expect(landingReadOf("/", entry.search, store)).toEqual(entry.query);
  // And the row the page's own pick opens on the bands it draws from the two reads.
  const route = parseInboxSearch(entry.search);
  const now = Date.parse(entry.now);
  const candidates = inboxCandidates(
    route,
    { asks: entry.asks, threads: entry.threads.map((thread) => ({ kind: "thread", thread })) },
    now
  );
  const shown = inboxShown(candidates, route, entry.viewer, () => false);
  const bands = inboxBands(shown, route, entry.viewer, now);
  const folded = foldedBands(
    storedFoldsByLogin(store).get(entry.viewer) ?? {},
    route.group ?? "priority"
  );
  const opened = inboxOpenRow(bands, {
    dismissed: route.show === "dismissed",
    folded,
    item: route.item,
  });
  expect(opened ?? null).toBe(entry.opened);
});
