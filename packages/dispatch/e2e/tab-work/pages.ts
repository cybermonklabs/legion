/**
 * The five pages the tab-work measure opens at once, in one browser context of the reader at
 * `READING_PANE_WIDTH` (1,280 px, which the Inbox's reading pane needs): for each its address, the
 * steps that bring its view up after the load, and the mark that proves the right view drew.
 *
 * - `issue`: `/issues/<A>/conversation` while the old tabs page is the default (it is at the base:
 *   `useIssuePageChoice` reads any stored word but `outline` as `tabs`), else `/issues/<A>`. Its
 *   Details are opened, since A's pull request link, whose checks the page reads from GitHub, is
 *   drawn only there (`IssueHeader.tsx`). Mark: the list "Conversation turns" with A's last comment
 *   drawn.
 * - `inbox`: `/?assignee=everyone&item=<ask>`, the reading pane open on one of A's asks. Bare `/`
 *   lists only the asks that wait on the reader, and every ask of A waits on `bob`, so the pane
 *   would hold none of A's. Mark: the pane shows an ask of A. At `production` the Inbox lists 150
 *   rows and opens its newest row where `item` names one it has not loaded (measured on
 *   2026-12-04: the pane drew a newer ask of A), so the mark asks for an ask of A, not that one.
 * - `board`: `/projects/<P>`, then its "Board" button: the project opens on its list. Mark: the
 *   region "Project board" with its columns.
 * - `agents`: `/agents`, then the agent view of a listed session opened from the rail, which lists
 *   pinned sessions only, so the measure pins it before the load (`putAgentState`). Mark: the front
 *   live view's conversation, with a message of its replay drawn.
 * - `spec`: `/issues/<A>/spec`, opened to read. Mark: the spec panel with the spec's last line
 *   drawn. No mark needs the document editor, its connection dot or a text box: the spec opened to
 *   read may draw none of them once the editor's display mode (INFRA-7133) merges.
 */

import type { Locator, Page } from "@playwright/test";

import { READING_PANE_WIDTH } from "../reading-pane";

/** Every page the measure opens, in the order its lines print. */
export const TAB_WORK_PAGE_NAMES = ["issue", "inbox", "board", "agents", "spec"] as const;

export type TabWorkPage = (typeof TAB_WORK_PAGE_NAMES)[number];

/** Whether `name` names a page of the measure. */
export function isTabWorkPage(name: string): name is TabWorkPage {
  return (TAB_WORK_PAGE_NAMES as readonly string[]).includes(name);
}

/** The width of every measured tab: the Inbox draws its reading pane from it. */
export const TAB_WORK_WIDTH = READING_PANE_WIDTH;

/** What the pages' addresses and marks are made of: the shape's subjects, and what the measure
 *  read of them before it opened the pages. */
export interface PageSubjects {
  readonly subjectIssue: string;
  readonly projectKey: string;
  readonly subjectAskId: string;
  readonly rosterSession: string;
  /** The id of A's last comment, which the conversation draws last. */
  readonly lastCommentId: string;
  /** The last line of A's spec's text that holds prose, which the spec panel draws last. */
  readonly specLastLine: string;
  /** Whether the old tabs page is the issue page a reader with no stored choice gets. */
  readonly oldTabsPage: boolean;
}

/** One part of a page's mark, found inside the part before it: by its role and accessible name,
 *  by its test id, by a CSS selector, or by text it holds. */
export type PageMark =
  | { readonly locate: "role"; readonly role: "list" | "region"; readonly accessibleName: string }
  | { readonly locate: "testId"; readonly testId: string }
  | { readonly locate: "css"; readonly selector: string }
  | { readonly locate: "text"; readonly holds: string };

/** What a page does after its load and before its mark: open the issue's Details, switch the
 *  project to its board, open an agent's view from the rail (`e2e/issue-details.ts`,
 *  `e2e/refetch-budget.e2e.ts`, `e2e/rail.ts`). */
export type PageStep = "open-issue-details" | "open-board-view" | "open-agent-from-rail";

/** One page of the measure. */
export interface TabWorkPageEntry {
  readonly address: (subjects: PageSubjects) => string;
  readonly steps: readonly PageStep[];
  readonly mark: (subjects: PageSubjects) => readonly PageMark[];
}

export const TAB_WORK_PAGES: { readonly [P in TabWorkPage]: TabWorkPageEntry } = {
  agents: {
    address: () => "/agents",
    mark: () => [
      { locate: "css", selector: '[data-testid="agent-live-view"][data-front="true"]' },
      { locate: "testId", testId: "agent-conversation" },
      { locate: "css", selector: "[data-message-id]" },
    ],
    steps: ["open-agent-from-rail"],
  },
  board: {
    address: (subjects) => `/projects/${encodeURIComponent(subjects.projectKey)}`,
    mark: () => [
      { accessibleName: "Project board", locate: "role", role: "region" },
      { locate: "testId", testId: "board-column-header" },
    ],
    steps: ["open-board-view"],
  },
  inbox: {
    address: (subjects) => `/?assignee=everyone&item=${encodeURIComponent(subjects.subjectAskId)}`,
    mark: (subjects) => [
      { locate: "testId", testId: "inbox-pane" },
      { locate: "css", selector: `a[href^="/issues/${subjects.subjectIssue}/asks/"]` },
    ],
    steps: [],
  },
  issue: {
    address: (subjects) =>
      `/issues/${encodeURIComponent(subjects.subjectIssue)}${subjects.oldTabsPage ? "/conversation" : ""}`,
    mark: (subjects) => [
      { accessibleName: "Conversation turns", locate: "role", role: "list" },
      { locate: "css", selector: `[data-turn="comment:${subjects.lastCommentId}"]` },
    ],
    steps: ["open-issue-details"],
  },
  spec: {
    address: (subjects) => `/issues/${encodeURIComponent(subjects.subjectIssue)}/spec`,
    mark: (subjects) => [
      { locate: "css", selector: "#issue-spec-panel" },
      { holds: subjects.specLastLine, locate: "text" },
    ],
    steps: [],
  },
};

/** The last line of a document's markdown that holds prose: no heading, no block fence, no list
 *  item and no blank line, which is what the spec panel's mark waits for. */
export function lastProseLine(markdown: string): string {
  const prose = markdown
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && !/^(#|:::|- |\* |\d+\. |```|>)/u.test(line));
  const last = prose.at(-1);
  if (last === undefined) throw new Error("the document holds no line of prose");
  return last;
}

/** The locator of a page's mark, each part found inside the one before it; the mark holds when it
 *  is visible. */
export function markLocator(page: Page, mark: readonly PageMark[]): Locator {
  let scope: Page | Locator = page;
  let found: Locator | undefined;
  for (const part of mark) {
    const next: Locator =
      part.locate === "role"
        ? scope.getByRole(part.role, { exact: true, name: part.accessibleName })
        : part.locate === "testId"
          ? scope.getByTestId(part.testId)
          : part.locate === "css"
            ? scope.locator(part.selector)
            : scope.getByText(part.holds, { exact: false });
    const first = next.first();
    found = first;
    scope = first;
  }
  if (found === undefined) throw new Error("a page's mark names no part");
  return found;
}
