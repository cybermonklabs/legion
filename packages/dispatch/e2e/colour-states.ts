/*
 * INV-3 (part N's R13, c-page-colours): the states whose every colour the browser row "every
 * colour of the page and of Details is a page colour" (`e2e/issue-page-n.e2e.ts`) reads, and the
 * parts it reads them in, as data alone that both readers of it import - that row, through
 * `e2e/issue-page-n.ts`, and the bun case `e2e/__tests__/colour-state-parts.test.ts`, which holds
 * that the parts read every state once - so the case reads the very parts the row runs. It holds
 * no test code and imports nothing from Playwright or the harness.
 */

/** The states of R7's seed whose every colour the parts of the row "every colour of the page and
 *  of Details is a page colour" read, each state in one part (`COLOUR_STATE_PARTS`), at 1440 px
 *  and at 390 px, in light and in dark, with the header's pull request link drawn in each:
 *  Conversation, with Details open at its history, its people's two lists, the facts of a focused
 *  row with what references it, and its Referenced by list; Dashboard, which the issue's bare
 *  address draws; Documents' list; a view's loading line, Verification's while its reads are
 *  held; a document opened from Documents' list; the spec opened at an address whose `?mark=` is
 *  a short id two comments share, which lists both over it (`document-matches`); that spec with
 *  its question card's Decline to answer dialog open (`decline-dialog`); that spec with a question
 *  its asker reworded, a person answered and a session replied under, with the open question's
 *  Reaches list opened (`settled-question`); Conversation with Details at the facts of that
 *  question's row, which draw its earlier wording (`reworded-facts`); the issue's address of a
 *  comment written short that two comments share, which lists both in the outline's place
 *  (`item-matches`); and each of the four views and Threads, drawn whole.
 */
export const COLOUR_STATES = [
  "conversation",
  "dashboard",
  "documents",
  "loading",
  "document",
  "document-matches",
  "decline-dialog",
  "settled-question",
  "reworded-facts",
  "item-matches",
  "spec",
  "verification",
  "plan",
  "decisions",
  "threads",
] as const;

/** A state of `COLOUR_STATES`. */
export type ColourState = (typeof COLOUR_STATES)[number];

/** A part of the row "every colour of the page and of Details is a page colour": a row of its
 *  own, titled by its name, that reads its states. */
export interface ColourStatePart {
  readonly name: string;
  readonly states: readonly ColourState[];
}

/** The four parts of the row "every colour of the page and of Details is a page colour", each a
 *  row of its own on a seed of its own, so that each stays well inside its bound beside a shard's
 *  other workers, each with its states in `COLOUR_STATES`' order: Conversation with Details open,
 *  at Details' lists and at the settled question's facts (`conversation`, `reworded-facts`);
 *  Dashboard, Documents' list, a view's loading line and the matches an item's address lists
 *  (`dashboard`, `documents`, `loading`, `item-matches`); a document opened from Documents' list
 *  and the spec at a short mark two comments share, with its Decline to answer dialog and with
 *  its settled question (`document`, `document-matches`, `decline-dialog`, `settled-question`);
 *  and the four views and Threads (`spec`, `verification`, `plan`, `decisions`, `threads`).
 *  Together the parts hold each state of `COLOUR_STATES` once, which the bun case
 *  `e2e/__tests__/colour-state-parts.test.ts` holds. */
export const COLOUR_STATE_PARTS = [
  { name: "Conversation with Details open", states: ["conversation", "reworded-facts"] },
  {
    name: "Dashboard, Documents' list, a view's loading line and an item address's matches",
    states: ["dashboard", "documents", "loading", "item-matches"],
  },
  {
    name: "an opened document, its short marks and its questions",
    states: ["document", "document-matches", "decline-dialog", "settled-question"],
  },
  {
    name: "the four views and Threads",
    states: ["spec", "verification", "plan", "decisions", "threads"],
  },
] as const satisfies readonly ColourStatePart[];
