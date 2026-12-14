/** Row entry lists for `e2e/spec-primary.stub.e2e.ts`.
 *
 *  Each row lands on the issue's spec once and sends one write, the spec's read mark, and reads
 *  nothing the mark changes afterwards, so its list takes its other entries from `spec-primary`
 *  and from the smoke family's reads, which name no id of any state. The phone draws no sidebar,
 *  so its row reads neither the pinned issues nor the priorities. Neither row reads what the
 *  page's hidden live editor draws, so neither is served a document entry. */
import type { RowSpec } from "../types";

const FILE = "spec-primary.stub.e2e.ts";

/** What both widths read of the issue, its spec and its asks. */
const READS = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "spec-primary-asks-waiting-count",
  "smoke-agents",
  "spec-primary-agent-states",
  "smoke-me-state",
  "spec-primary-projects",
  "spec-primary-architecture-sources",
  "spec-primary-inbox",
  "spec-primary-issue",
  "spec-primary-issue-asks",
  "spec-primary-plain-ask",
  "spec-primary-anchored-ask",
  "spec-primary-issue-comments",
  "spec-primary-issue-coverage",
  "spec-primary-issue-decisions",
  "spec-primary-issue-subscribers",
  "spec-primary-artifact",
  "spec-primary-artifact-blocks",
  "spec-primary-artifact-text",
  "spec-primary-document-read",
  "spec-primary-document-read-mark",
];

export const specPrimaryRows: readonly RowSpec[] = [
  {
    file: FILE,
    title: "issue landing keeps Spec primary and puts open asks in Needs you @pr",
    state: "spec-primary",
    entries: [...READS, "smoke-pinned-issues", "smoke-priorities-summary"],
  },
  {
    file: FILE,
    title:
      "on a phone the issue's open asks come up behind the review panel toggle @phone @phone-only @pr",
    state: "spec-primary",
    entries: READS,
  },
];
