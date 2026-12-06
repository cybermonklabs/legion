/** Row entry lists for `e2e/block-references.stub.e2e.ts`, one state for each row.
 *
 *  The first and the third row open a plan document of `CORE-1`, which sends no read mark (the
 *  Spec tab's alone does, and the issue's is drawn only with no document open), so they send no
 *  write. The second row lands on the target's spec and sends one write, its read mark, and reads
 *  nothing the mark changes afterwards, so its list takes its other entries from its own state
 *  and from entries that name no id of any state. The shell's reads, the project list and the
 *  empty lists of `CORE-1` are the smoke, layout, theme, polish and strikethrough families'. No
 *  row reads what the page's hidden live editor draws, so none is served a document entry, as
 *  the recordings they replaced held no socket. */
import type { RowSpec } from "../types";

const FILE = "block-references.stub.e2e.ts";

/** The shell's reads and the project list, which name no id of a state. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "smoke-inbox",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-priorities-summary",
  "smoke-me-state",
  "layout-projects",
  "theme-architecture-sources",
];

export const blockReferencesRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "a block of another document citing a block shows as that document's row, linked to the citing block @pr",
    state: "block-references",
    entries: [
      ...SHELL,
      "strikethrough-issue-asks",
      "polish-issue-comments",
      "theme-issue-subscribers",
      "block-references-issue",
      "block-references-plan",
      "block-references-plan-blocks",
      "block-references-plan-text",
      "block-references-plan-references",
      "block-references-cited-references",
    ],
  },
  {
    file: FILE,
    title:
      "two paragraphs of one document version citing an issue are two rows under that document, each linked to its block @pr",
    state: "block-references-cited-twice",
    entries: [
      ...SHELL,
      "strikethrough-issue-asks",
      "polish-issue-comments",
      "strikethrough-issue-decisions",
      "theme-issue-subscribers",
      "block-references-twice-issue",
      "block-references-twice-issue-coverage",
      "block-references-twice-issue-summary",
      "block-references-twice-spec",
      "block-references-twice-spec-blocks",
      "block-references-twice-spec-text",
      "block-references-twice-document-read",
      "block-references-twice-document-read-mark",
      "block-references-twice-issue-references",
    ],
  },
  {
    file: FILE,
    title:
      "a comment citing two blocks of the shown document is two rows, each linked to the block it cites @pr",
    state: "block-references-comment",
    entries: [
      ...SHELL,
      "strikethrough-issue-asks",
      "theme-issue-subscribers",
      "block-references-comment-issue",
      "block-references-comment-plan",
      "block-references-comment-plan-blocks",
      "block-references-comment-plan-text",
      "block-references-comment-issue-comments",
      "block-references-comment-plan-references",
      "block-references-comment-ship-references",
      "block-references-comment-hold-references",
    ],
  },
];
