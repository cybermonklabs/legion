/** What `inbox-reading-pane.ts#seedInbox` writes, as data: the session that asks, the project,
 *  each issue, document, edit and question with its words, the address the rows open, and the ids
 *  the seed answers. Both reading-column spec files read what they assert from here, and both
 *  seeds write from it: `seedInbox` for the rows of `inbox-reading-pane.e2e.ts`, and the state
 *  of the stubbed rows (`e2e/stub/answers/states/inbox-reading-pane.ts`) for the value test. This
 *  module loads no Playwright, which the value test loads that state without (plan D1).
 *
 *  Every document here is made up: this repository is public, so nothing names a real person,
 *  host or project.
 */
import type { Body } from "../web/src/api/paths";

export const session = {
  actor: { id: "e2e-reading-pane", kind: "session" as const },
  as: "agent" as const,
};

/** The list the whole file reads: the cleared assignee filter, so the project document's own
 *  question - which nobody holds, a document having no assignee - is listed beside the rest. */
export const INBOX = "/?assignee=everyone";

/** The address the Inbox writes for a selected row: the item, then the assignee filter cleared,
 *  so a project document's question - which nobody holds - is listed beside the rest. A thread
 *  row's item carries a colon, which the Inbox's own address escapes. */
export function inboxAt(item: string): string {
  return `/?item=${encodeURIComponent(item)}&assignee=everyone`;
}

/** The project every question of the seed is asked in. */
export const PANE_PROJECT = { key: "PANE", name: "Pane rollout" };

// ---------------------------------------------------------------------------
// The first spec: one section of 36 lines above the decision block.
// ---------------------------------------------------------------------------

export const SECTION_HEADING = "Rollout order";
export const DECISION_BLOCK = "rollout-order";
export const DECISION_QUESTION = "Which service moves first?";
const sectionLines = Array.from(
  { length: 36 },
  (_, index) =>
    `Rollout note ${index + 1}: the ledger and the mirror each keep a clock of their own.`
);
const decisionSpec = [
  `# ${SECTION_HEADING}`,
  "",
  ...sectionLines.flatMap((line) => [line, ""]),
  `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
  DECISION_QUESTION,
  "",
  "- Ledger first",
  "- Mirror first",
  ":::",
  "",
].join("\n");

/** The issue whose spec holds the decision block, at priority 0: the Inbox's first row. */
export const DECISION_ISSUE = { priority: 0, spec: decisionSpec, title: "Rollout order" };

// ---------------------------------------------------------------------------
// The second spec: versions 3 and 4, 22 blocks apart, approved at 3.
// ---------------------------------------------------------------------------

export const APPROVAL_HEADING = "Ledger rollout";
export const PLACEHOLDER = "Placeholder for the rollout body.";
/** The two paragraphs both versions hold, which the removed block sat between. */
export const SCOPE_ANCHOR = "Scope anchor: the ledger keeps a clock of its own in both versions.";
export const WINDOW_ANCHOR = "Window anchor: the mirror keeps its retry budget in both versions.";
/** The block version 4 no longer holds. */
export const RETIRED_BLOCK = "Retired note: the nightly mirror job runs at 02:00 every day.";
/** The one changed paragraph that kept all but one of its words. */
export const WORDS_BEFORE = "The retry budget is three attempts per lease.";
export const WORDS_AFTER = "The retry budget is seven attempts per lease.";
export const REMOVED_WORD = "three";
export const ADDED_WORD = "seven";
/** How many blocks version 4 changed since version 3. */
export const CHANGED_BLOCKS = 22;
/** Which of them is the one that changed only some of its words. */
export const WORD_LEVEL_STEP = 10;
const changedParagraphs = Array.from({ length: CHANGED_BLOCKS }, (_, index) =>
  index === WORD_LEVEL_STEP
    ? { after: WORDS_AFTER, before: WORDS_BEFORE }
    : {
        after: `Step ${index + 1}: the mirror reads the clock before the ledger writes it.`,
        before: `Step ${index + 1}: the ledger writes the clock before the mirror reads it.`,
      }
);
/** Version 3's body, inserted under the heading in one edit. */
const baselineBody = `${[
  SCOPE_ANCHOR,
  RETIRED_BLOCK,
  WINDOW_ANCHOR,
  ...changedParagraphs.map(({ before }) => before),
].join("\n\n")}\n`;

/** The issue whose spec is approved at version 3 and asked again at 4, at priority 1. */
export const APPROVAL_ISSUE = {
  priority: 1,
  spec: `# ${APPROVAL_HEADING}\n\n${PLACEHOLDER}\n`,
  title: "Ledger rollout",
};

type ArtifactEdit = Body<"/api/v1/artifacts/{id}/edits", "post">;
type ApprovalRequest = Body<"/api/v1/artifacts/{id}/approval-requests", "post">;

/** Version 2: the body inserted under the heading. */
export const BASELINE_EDIT: ArtifactEdit = {
  ops: [{ after: "end", markdown: baselineBody, op: "insert" }],
  summary: "The rollout body",
};
/** Version 3: the placeholder gone. The first request names it, and the reader approves it. */
export const PLACEHOLDER_EDIT: ArtifactEdit = {
  ops: [{ find: PLACEHOLDER, op: "delete" }],
  summary: "Drop the placeholder",
};
export const LEDGER_FIRST_REQUEST: ApprovalRequest = { summary: "The ledger-first rollout." };
/** Version 4: the retired block gone and the 22 paragraphs changed, which the second request
 *  names. */
export const MIRROR_FIRST_EDIT: ArtifactEdit = {
  ops: [
    { find: RETIRED_BLOCK, op: "delete" as const },
    ...changedParagraphs.map(({ after, before }) => ({
      find: before,
      op: "replace" as const,
      with: after,
    })),
  ],
  summary: "The mirror-first rollout",
};
export const MIRROR_FIRST_REQUEST: ApprovalRequest = { summary: "The mirror-first rollout." };
/** The reader's answer to the first request. */
export const APPROVE = { expected_edited_at: null, selected: ["Approve"] };

// ---------------------------------------------------------------------------
// A first request to approve another document.
// ---------------------------------------------------------------------------

/** The issue whose spec is asked for approval at its first version, at priority 2. */
export const LEASE_ISSUE = {
  priority: 2,
  spec: "# Lease handover\n\nThe lease moves with the ledger, never with the mirror.\n",
  title: "Lease handover",
};
export const LEASE_REQUEST: ApprovalRequest = { summary: "The first handover draft." };

// ---------------------------------------------------------------------------
// The project document's own decision, and the two questions that are cards.
// ---------------------------------------------------------------------------

export const DOCUMENT_BLOCK = "mirror-window";
const documentContent = [
  "# Mirror runbook",
  "",
  "The mirror replays what the ledger wrote while it was away.",
  "",
  `:::ask{#${DOCUMENT_BLOCK} urgency="med" multiple="false" state="open"}`,
  "Which window does the mirror replay?",
  "",
  "- The last hour",
  "- The last day",
  ":::",
  "",
].join("\n");

/** The project document whose decision block no issue priority orders: the Inbox's last row. */
export const RUNBOOK_DOCUMENT = { content: documentContent, name: "mirror-runbook.md" };

export const ANCHOR_QUOTE = "replays the ledger";
export const ANCHORED_QUESTION = "Does a cold start replay the whole ledger?";
export const PLAIN_QUESTION = "Should the mirror keep retrying after a refused lease?";

/** The issue whose spec the anchored question quotes, at priority 3. */
export const ANCHORED_ISSUE = {
  priority: 3,
  spec: "The mirror replays the ledger on a cold start.\n",
  title: "Cold start",
};
/** The question anchored on a quote of that spec. */
export const ANCHORED_ASK = {
  anchor: { artifact: "spec", quote: ANCHOR_QUOTE },
  question: ANCHORED_QUESTION,
};
/** The issue of the question in no document, at priority 3 too, and made after the one above. */
export const PLAIN_ISSUE = { priority: 3, title: "Retry budget" };
export const PLAIN_ASK = {
  options: [{ label: "Yes" }, { label: "No" }],
  question: PLAIN_QUESTION,
};

/** The ids `seedInbox` answers, which the rows of both spec files read. */
export interface Seed {
  anchoredAskId: string;
  approvalArtifactId: string;
  approvalAskId: string;
  decisionAskId: string;
  decisionIssueKey: string;
  documentAskId: string;
  firstApprovalArtifactId: string;
  firstApprovalAskId: string;
  plainAskId: string;
}
