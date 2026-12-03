/**
 * The Inbox's folded bands as a browser keeps them: one list of band keys per grouping, stored
 * for each signed-in person. The page reads the reader's own through their preference
 * (`useFoldedGroups`, `preferences.ts`), and the landing read sends every person's this browser
 * holds (`landingReadOf`, `api/queries.ts`), since the landing is read before anybody is known to
 * be signed in. Both read the stored text by the one rule here.
 */

import type { InboxGroupBy } from "../refs/routes";
import { DEFAULT_FOLDED_GROUPS } from "./grouping";

/** The folded bands of every grouping, as the preference stores them: one list of band keys per
 *  Group by value, so folding `P1` under Priority says nothing about the Project bands. */
export type FoldedByGrouping = Partial<Record<InboxGroupBy, readonly string[]>>;

/** The start of the key a browser keeps one person's folds under, their login after it: the key
 *  `userPreferenceStorageKey(login, "inbox.folded-groups")` writes
 *  (`features/shell/userPreference.ts`). That module reads the sign-in query, which the landing
 *  read answers, so the landing read cannot import it; the landing's table test writes the folds
 *  through it and reads them back here, which holds the two spellings to one. */
const FOLDED_GROUPS_KEY = "dispatch.inbox.folded-groups:";

/** The folds `stored` holds, as the preference stored them. */
export function readFolded(stored: string | null): FoldedByGrouping {
  if (stored === null) return {};
  try {
    const parsed: unknown = JSON.parse(stored);
    if (parsed === null || typeof parsed !== "object") return {};
    const folded: FoldedByGrouping = {};
    for (const [grouping, keys] of Object.entries(parsed)) {
      if (Array.isArray(keys)) {
        folded[grouping as InboxGroupBy] = keys.filter((key) => typeof key === "string");
      }
    }
    return folded;
  } catch {
    // A value another build wrote, or a person edited: the reader's folds are not worth a
    // broken Inbox, so the list opens with the default fold instead.
    return {};
  }
}

/** The bands of `by` folded shut: what the reader left under that grouping, and **Later** alone
 *  until they fold or open anything under it. */
export function foldedBands(stored: FoldedByGrouping, by: InboxGroupBy): ReadonlySet<string> {
  return new Set(stored[by] ?? DEFAULT_FOLDED_GROUPS);
}

/** What a browser holds of the folds a store keeps, the store `Storage` or anything that reads
 *  its keys the same way. */
export type FoldStore = Pick<Storage, "getItem" | "key" | "length">;

/** The folds of every person `store` keeps them for, by login, in the store's own order. */
export function storedFoldsByLogin(store: FoldStore): ReadonlyMap<string, FoldedByGrouping> {
  const byLogin = new Map<string, FoldedByGrouping>();
  for (let index = 0; index < store.length; index += 1) {
    const key = store.key(index);
    if (key === null || !key.startsWith(FOLDED_GROUPS_KEY)) continue;
    byLogin.set(key.slice(FOLDED_GROUPS_KEY.length), readFolded(store.getItem(key)));
  }
  return byLogin;
}
