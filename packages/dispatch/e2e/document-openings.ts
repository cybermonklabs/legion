/*
 * INV-10 (part N's R4, spec version 112): the ways a document of the issue opens in place of the
 * outline, as one list of data that both readers of it import - the browser row "every way a
 * document opens but a chip's makes Documents the active control @phone"
 * (`e2e/issue-page-n-documents.e2e.ts`) and the unit cases of `escape-order.test.tsx` - so the
 * two never hold lists of their own that could drift apart. It holds no test code and imports
 * nothing from Playwright: only the page's own words, which name some of the ways.
 */

import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";

/** Where Escape on Documents' list returns after a way of opening a document: the view the way
 *  was taken under (`view`), Conversation where the document's own address was the load
 *  (`conversation`), or the document the way's link stood in (`document`); a chip's document
 *  returns to the chip's row with no list between (`chip`). */
export type OpeningBack = "chip" | "conversation" | "document" | "view";

/** One way a document of the issue opens in place of the outline (INV-10). */
export interface DocumentOpening {
  /** Where Escape returns after it. */
  readonly back: OpeningBack;
  /** Whether its link stands in Details, which the shell draws outside the page's root: a press
   *  a listener on the page's root alone never hears. */
  readonly inDetails: boolean;
  /** What the reader takes, in the page's words, which names each case that reads it. */
  readonly name: string;
  /** The code that draws its link or makes its navigation. */
  readonly source: string;
  /** Its number in INV-10's list. */
  readonly way: number;
}

/**
 * INV-10's ways, each link and navigation of the new page's code to an address of kind
 * `artifact`, by INV-10's search: every way but a chip's (14) makes Documents the active control
 * and draws no Filter beside the document, and Escape on the list it closes to returns where the
 * way was taken (`back`). The search classes an opened document's "References" region
 * (`IssueReferenceClosure.tsx`) as a link that lands on another page, as it does a node's block:
 * the region draws the `members` of `GET /api/v1/issues/{key}/references`, which its description
 * calls "the documents of links", and of `links` it says "the issue and its own content are in
 * neither", so each of its links opens a document of another issue or of a project, on that
 * page, and none is a way of this list. Each entry's type is its own, so a reader that keeps a
 * step for each way by its number (`OpeningWay`) is held by the typecheck to keep one for every
 * entry and for no other.
 */
export const DOCUMENT_OPENINGS = [
  {
    back: "view",
    inDetails: false,
    name: "a row of Documents' list",
    source: "DocumentsList.tsx",
    way: 1,
  },
  {
    back: "conversation",
    inDetails: false,
    name: "a cold load of the document's address",
    source: "the address itself",
    way: 2,
  },
  {
    back: "view",
    inDetails: true,
    name: `Details' "${NODE_REFERENCES_WORDS.what_references}"`,
    source: "node-references/NodeReferences.tsx",
    way: 3,
  },
  { back: "view", inDetails: true, name: "Details' files", source: "IssueMargin.tsx", way: 4 },
  {
    back: "view",
    inDetails: true,
    name: "the history's file link",
    source: "history-entries.tsx",
    way: 5,
  },
  {
    back: "document",
    inDetails: true,
    name: `a comment card's "View original text", beside the document it quotes`,
    source: "margin/ThreadCard.tsx",
    way: 6,
  },
  {
    back: "view",
    inDetails: true,
    name: `the Legion block's "${CONTROL_LABELS.legion.waits_on_person}"`,
    source: "legion-block.ts, drawn by LegionBlock.tsx",
    way: 8,
  },
  {
    back: "view",
    inDetails: false,
    name: "a version picked in the version control of an opened document",
    source: "view-row-tools.tsx",
    way: 9,
  },
  {
    back: "view",
    inDetails: false,
    name: "a version named in the opened document's editor",
    source: "stage-landing.tsx",
    way: 10,
  },
  {
    back: "view",
    inDetails: false,
    name: "a version named in the document a row of a view is edited in",
    source: "IssuePresetPanels.tsx",
    way: 11,
  },
  {
    back: "view",
    inDetails: true,
    name: "the history's line of a document made or renamed",
    source: "history-entries.tsx",
    way: 12,
  },
  {
    back: "view",
    inDetails: false,
    name: "the comparison of a view's version control",
    source: "view-row-tools.tsx",
    way: 13,
  },
  { back: "chip", inDetails: false, name: "a chip of a row", source: "chip-return.ts", way: 14 },
] as const satisfies readonly DocumentOpening[];

/** The number of each way of INV-10 whose document goes back through Documents' list: every way
 *  but a chip's. */
export type OpeningWay = Exclude<
  (typeof DOCUMENT_OPENINGS)[number],
  { readonly back: "chip" }
>["way"];
