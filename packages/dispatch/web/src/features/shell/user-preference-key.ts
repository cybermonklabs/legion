/**
 * The key a browser keeps one signed-in person's preference under. It imports nothing of the
 * API, so the landing read, which is made before anybody is known to be signed in, reads a
 * stored preference by the same key (`inbox/folded-groups.ts`) as the hook that reads one for
 * the person signed in (`userPreference.ts`'s `useUserPreference`).
 */

/** A name a browser keeps something under for one signed-in person: a choice they made, and the
 *  bar's recent items (`features/search/recents.ts`), which are theirs the same way. The Inbox's
 *  three are the ones that are the person's rather than the list's: how a thread's replies are
 *  ordered, how wide the reading pane is, and which bands they folded shut
 *  (`inbox.folded-groups`, one set per grouping). Its filters, sort, grouping and the switch
 *  between the Inbox and what they have dismissed out of it are in the address instead, so a
 *  link carries them. */
export type UserPreference =
  | "inbox.folded-groups"
  | "inbox.pane-width"
  | "inbox.thread-order"
  /** Whether this reader keeps today's issue header's Details open. */
  | "issue.details"
  /** Which of the new issue page's Details sections this reader has closed. */
  | "issue.margin-sections"
  | "issue.page"
  | "project.board-edges"
  | "project.board-lanes"
  | "project.issue-filters"
  | "project.issue-view"
  | "search.recents"
  | "shell.margin"
  | "shell.margin-width"
  | "shell.sidebar";

/** Browser-only values are private to the signed-in Dispatch identity. */
export function userPreferenceStorageKey(login: string, preference: UserPreference): string {
  return `dispatch.${preference}:${login}`;
}
