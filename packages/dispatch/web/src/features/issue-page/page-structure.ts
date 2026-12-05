/**
 * The issue page's structural vocabulary: what it calls each section of its panel, the sentences
 * it draws where a tooltip used to hold the meaning, and the two marks it divides its own words
 * from an author's with (dispatch://INFRA-1196 R11, R21). What it calls each property of an issue
 * is `property-labels.ts`', because the command bar on today's pages says those names too.
 *
 * It sits beside `page-words.ts`, which names the things the page draws - a node's type, its
 * state, a preset, a control - and derives `DECLARED_WORDS` from both modules, so a label added
 * here joins the page's declared vocabulary by itself. Nothing here imports that module, which
 * is why the derivation can run one way.
 *
 * This module is data. It holds no React, touches no DOM and imports nothing.
 */

/**
 * Freezes `value` and everything it holds. Each declaration in this module and in `page-words.ts`
 * is `as const`, which is the compiler's half of the promise; this is the runtime half, so no
 * caller can write a word into the page's vocabulary after the module loads.
 */
export function freeze<T>(value: T): T {
  for (const held of Object.values(value as Record<string, unknown>)) {
    if (typeof held === "object" && held !== null) {
      freeze(held);
    }
  }
  return Object.freeze(value);
}

/** The attribute every element carries whose visible text is the page's own vocabulary. */
export const PAGE_CHROME_ATTRIBUTE = "data-page-chrome";

/**
 * The attribute every element carries whose visible text is not the page's own vocabulary: what
 * a person or an agent wrote - a title, a name, a node's own text, a value - and what another
 * surface the page hosts draws in its own words, such as a document's rendered body on its
 * stage (`document-stage.tsx`) or the margin's own cards inside the panel (`IssueMargin.tsx`).
 * The page declares the words it says itself, and marks the rest as text it did not author.
 */
export const AUTHOR_TEXT_ATTRIBUTE = "data-author-text";

/** The mark an element wears whose text is the page's own vocabulary: `<span {...pageChrome}>`,
 *  so the attribute is spelled once. */
export const pageChrome: Readonly<Record<string, string>> = freeze({
  [PAGE_CHROME_ATTRIBUTE]: "",
});

/** The same, for text the page did not author (`AUTHOR_TEXT_ATTRIBUTE`). */
export const authorText: Readonly<Record<string, string>> = freeze({
  [AUTHOR_TEXT_ATTRIBUTE]: "",
});

/** The panel's three property sections (R12), in the order it draws them. */
export const MARGIN_SECTION_ORDER = freeze(["development", "people", "references"] as const);

/** One section of the panel's properties, by its own token, which is its `data-margin-section`. */
export type MarginSection = (typeof MARGIN_SECTION_ORDER)[number];

/** The name of each panel section: what the properties inside it are about. */
export const MARGIN_SECTION_NAMES = freeze({
  development: "Development",
  people: "People",
  references: "References",
} as const satisfies Record<MarginSection, string>);

/**
 * What the page says of a box once the reader opens its editor, and never on load: what the
 * box takes, as its description and as the refusal of a draft Dispatch would not take. One
 * sentence each. None explains what a control does or what Dispatch cannot do: the control's
 * own label says the one, and the other is no line the page draws (R11, R22). It is one of the
 * page's answers to the reader's own act (`ANSWER_SOURCES`, `page-words.ts`).
 */
export const HELP_LINES = freeze({
  /** What the blocked-by editor takes, as the box's description (`BlockedByControl.tsx`):
   *  issues with a space or a comma between them, which is what `issueKeysIn` splits on. */
  blocked_by:
    "Type the issues this one waits on, with a space or a comma between them, or save an empty box to remove them all.",
  /** What the route box takes, beside it (`IssueFieldForms.tsx`): drawn as a refusal while the
   *  box holds a route Dispatch would not take, and read as the box's description otherwise.
   *  It says in words what `useIssueDrafts.ts`'s `routePattern` accepts - `role:` and a name of
   *  lowercase letters, digits and hyphens, or `session:` and a session's id - and never draws
   *  the pattern itself (R21). */
  route_shape:
    "Type role: and a role name of lowercase letters, digits and hyphens, such as role:reviewer, or session: and an agent's session id, or leave the box empty to remove the route.",
} as const);

/**
 * What the page says in its own `role="status"` when a key has nowhere to go (R9, R21). A key
 * that reports is a key that did nothing: the line says where the key could not go, so a
 * reader on the keyboard is never left wondering whether the page took the press at all. It is
 * an answer to the reader's own act, a press or an address followed (`ANSWER_SOURCES`).
 */
export const KEY_REPORTS = freeze({
  /** The next-question key, with no open question after the node the reader is on (R6). */
  no_next_question: "No further open question.",
  /** The decision key, on a node no decision of this issue names. */
  no_decision: "No decision is recorded behind this row.",
  /** The edit key, on a node whose text no document of this issue holds. */
  no_text: "This row has no text to put the caret in.",
  first_row: "This is the first row.",
  last_row: "This is the last row.",
  nothing_under: "Nothing is under this row.",
  parent_zoomed: "The tree is already zoomed to this row's parent.",
  already_zoomed: "The tree is already zoomed to this row.",
  editor_closed: "This row's editor could not open.",
  /** The zoom-out key, and Left on a row whose parent is the issue, the whole issue drawn. */
  whole_tree: "The tree is already showing the whole issue.",
  /** The row an address lands on, for a turn of a thread only agents wrote in. */
  agents_thread: "This thread is in the history, in Details.",
} as const);
