/** Row entry lists for `e2e/hover-preview.stub.e2e.ts`, all of the hover-preview state.
 *
 *  The three rows on the source's Conversation read the comment and the target's preview card.
 *  The two that settle the dwell's read mark before reading the card are served it, answered as
 *  the server answers it, and read nothing that mark changes afterwards: the page puts the mark's
 *  answer in place of the issue state it holds and reads only the events after the new mark. The
 *  first row claims nothing of that mark, so it leaves it unanswered: the fixture aborts it and
 *  fails nothing (`unanswered`). The board row reads the project's board and the target's card,
 *  and ends on the target's page, whose Spec tab may read its spec's parts once the reader's read
 *  of it answers. The shell's reads, the one project and the target's empty asks and comments are
 *  the smoke, layout, theme, polish and strikethrough families', which name no id of a state. */
import type { RowSpec } from "../types";

const FILE = "hover-preview.stub.e2e.ts";

/** The shell's reads, the project list and the state of the comment's writer, which a page that
 *  names it may read. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-pinned-issues",
  "keyboard-board-project-inbox",
  "smoke-inbox",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-asks-waiting-count",
  "smoke-priorities-summary",
  "smoke-me-state",
  "layout-projects",
  "theme-architecture-sources",
  "hover-preview-agent-states",
];

/** The target as its preview card reads it. */
const CARD = ["hover-preview-target", "hover-preview-target-spec-text"];

/** The source's Conversation, with the card of the target its comment names. */
const CONVERSATION = [
  ...SHELL,
  "smoke-agents",
  ...CARD,
  "hover-preview-target-summary",
  "hover-preview-source",
  "hover-preview-source-asks",
  "hover-preview-source-ask-threads",
  "hover-preview-source-comments-page",
  "hover-preview-source-comments",
  "hover-preview-source-events-first",
  "hover-preview-source-events-head",
  "hover-preview-source-handoffs",
  "hover-preview-source-messages",
  "hover-preview-source-subscribers",
];

/** The Conversation once its dwell's read mark has moved to the source's head. */
const SETTLED_CONVERSATION = [
  ...CONVERSATION,
  "hover-preview-source-read-mark",
  "hover-preview-source-events-after-head",
];

export const hoverPreviewRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "hovering a dispatch:// reference in a comment previews the target issue; Escape closes it @pr",
    state: "hover-preview",
    entries: CONVERSATION,
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title: "hovering a board card previews the issue and moving onto the card keeps it open @pr",
    state: "hover-preview",
    entries: [
      ...SHELL,
      "hover-preview-project-asks-waiting-count",
      "hover-preview-project-issues",
      "hover-preview-project-open-issues",
      "hover-preview-issues",
      ...CARD,
      "hover-preview-target-artifact",
      "hover-preview-target-artifact-blocks",
      "hover-preview-target-spec-parts",
      "hover-preview-target-document-read",
      "hover-preview-target-coverage",
      "theme-issue-subscribers",
      "strikethrough-issue-decisions",
      "strikethrough-issue-asks",
      "polish-issue-comments",
    ],
  },
  {
    file: FILE,
    title: "a card survives a held-button drag that leaves its reference and comes back @pr",
    state: "hover-preview",
    entries: SETTLED_CONVERSATION,
  },
  {
    file: FILE,
    title: "a card survives a held-button move from the card back onto its reference @pr",
    state: "hover-preview",
    entries: SETTLED_CONVERSATION,
  },
];
