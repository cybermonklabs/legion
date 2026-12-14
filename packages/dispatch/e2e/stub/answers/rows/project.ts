/** Row entry lists for `e2e/project.stub.e2e.ts`, one project state for each seed of the file.
 *
 *  No row sends a write: the project page and an issue's Artifacts tab send no read mark, and a
 *  project document's page none either. The rows tagged `@phone @pr` run in the desktop and the
 *  phone project, so their lists hold the desktop sidebar's reads as well. The shell's reads, the
 *  one project, its empty Inbox and its architecture sources are the smoke, layout and theme
 *  families'; the references row's empty asks and subscribers of `CORE-1` are the strikethrough
 *  and theme families'. */
import type { RowSpec } from "../types";

const FILE = "project.stub.e2e.ts";

/** The shell's reads every page makes, at every width, and the project page's own. */
const PROJECT_PAGE = [
  "smoke-whoami",
  "smoke-credential-requests",
  "keyboard-board-project-inbox",
  "smoke-inbox",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-asks-waiting-count",
  "smoke-me-state",
  "layout-projects",
  "theme-architecture-sources",
];

/** The same beside the desktop sidebar's reads. */
const DESKTOP_PAGE = [...PROJECT_PAGE, "smoke-pinned-issues", "smoke-priorities-summary"];

export const projectRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "the project page fits a phone screen with touch-sized tabs, filters and document controls @phone @phone-only @pr",
    state: "project-phone",
    entries: [
      ...PROJECT_PAGE,
      "project-phone-issues",
      "project-phone-documents",
      "project-phone-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title: "a 1,000-character table search stays inside the page @phone @pr",
    state: "project-filter",
    entries: [
      ...DESKTOP_PAGE,
      "project-filter-issues",
      "project-filter-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title: "clearing the table search keeps the next keystroke in the search box @pr",
    state: "project-filter",
    entries: [
      ...DESKTOP_PAGE,
      "project-filter-issues",
      "project-filter-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title:
      "an issue's Artifacts tab lists its reference closure and a document page lists its referrers @pr",
    state: "project-references",
    entries: [
      ...DESKTOP_PAGE,
      "strikethrough-issue-asks",
      "theme-issue-subscribers",
      "project-references-issue",
      "project-references-issue-artifacts",
      "project-references-issue-references",
      "project-references-issue-comments",
      "project-references-related-summary",
      "project-references-notes",
      "project-references-notes-by-slug",
      "project-references-notes-summary",
      "project-references-notes-blocks",
      "project-references-notes-text",
      "project-references-notes-asks",
      "project-references-notes-comments",
      "project-references-notes-subscribers",
      "project-references-notes-referrers",
    ],
  },
  {
    file: FILE,
    title: "status groups stay expandable and the project key sits beside its name @pr",
    state: "project-bands",
    entries: [
      ...DESKTOP_PAGE,
      "project-bands-issues",
      "project-bands-open-issues",
      "project-bands-project-asks-waiting-count",
    ],
  },
  {
    file: FILE,
    title:
      "a table keeps its key whole and uses its title cell without overflowing the phone @phone @pr",
    state: "project-long-title",
    entries: [
      ...DESKTOP_PAGE,
      "project-long-title-issues",
      "project-long-title-project-asks-waiting-count",
    ],
  },
];
