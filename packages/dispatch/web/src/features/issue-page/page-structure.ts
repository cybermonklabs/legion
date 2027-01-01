import { TREE_WORDS } from "../conversation-tree/tree-words";

export function freeze<T>(value: T): T {
  for (const held of Object.values(value as Record<string, unknown>)) {
    if (typeof held === "object" && held !== null) {
      freeze(held);
    }
  }
  return Object.freeze(value);
}

export const PAGE_CHROME_ATTRIBUTE = "data-page-chrome";

export const AUTHOR_TEXT_ATTRIBUTE = "data-author-text";

export const pageChrome: Readonly<Record<string, string>> = freeze({
  [PAGE_CHROME_ATTRIBUTE]: "",
});

export const authorText: Readonly<Record<string, string>> = freeze({
  [AUTHOR_TEXT_ATTRIBUTE]: "",
});

export const pressLine =
  "xl:any-pointer-coarse:flex xl:any-pointer-coarse:min-h-11 xl:any-pointer-coarse:items-center";

export const MARGIN_SECTION_ORDER = freeze(["development", "people", "references"] as const);

export type MarginSection = (typeof MARGIN_SECTION_ORDER)[number];

export const MARGIN_SECTION_NAMES = freeze({
  development: "Development",
  people: "People",
  references: "References",
} as const satisfies Record<MarginSection, string>);

export const HELP_LINES = freeze({
  blocked_by:
    "Type the issues this one waits on, with a space or a comma between them, or save an empty box to remove them all.",
  route_shape:
    "Type role: and a role name of lowercase letters, digits and hyphens, such as role:reviewer, or session: and an agent's session id, or leave the box empty to remove the route.",
} as const);

export const KEY_REPORTS = freeze({
  no_next_question: TREE_WORDS.reports.noQuestion,
  no_decision: TREE_WORDS.reports.noDecision,
  no_text: "This row has no text to put the caret in.",
  first_row: TREE_WORDS.reports.firstRow,
  last_row: TREE_WORDS.reports.lastRow,
  nothing_under: TREE_WORDS.reports.nothingUnder,
  parent_zoomed: "The tree is already zoomed to this row's parent.",
  already_zoomed: TREE_WORDS.reports.alreadyZoomed,
  editor_closed: "This row's editor could not open.",
  whole_tree: TREE_WORDS.reports.wholeTree,
  agents_thread: "This thread is in the history, in Details.",
} as const);
