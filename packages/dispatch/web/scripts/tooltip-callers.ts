import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { TooltipCallerEntry } from "@legion/design/checks/design-app";
import { AGENTS_TOOLTIP_CALLERS } from "./tooltip-callers-agents";
import { DELIVERY_TOOLTIP_CALLERS } from "./tooltip-callers-delivery";
import { INBOX_REFS_TOOLTIP_CALLERS } from "./tooltip-callers-inbox-refs";
import { ISSUE_TOOLTIP_CALLERS } from "./tooltip-callers-issue";

const source = fileURLToPath(new URL("../src/", import.meta.url));

function caller(
  component: string,
  file: string,
  cases: TooltipCallerEntry["cases"]
): TooltipCallerEntry {
  return { component, file: join(source, file), cases };
}

export const TOOLTIP_CALLERS: readonly TooltipCallerEntry[] = [
  ...AGENTS_TOOLTIP_CALLERS,
  ...DELIVERY_TOOLTIP_CALLERS,
  ...INBOX_REFS_TOOLTIP_CALLERS,
  ...ISSUE_TOOLTIP_CALLERS,
  caller("InPlaceField", "features/priorities/InPlaceField.tsx", [
    { id: "priority-owner-input", route: "priority", context: "page" },
  ]),
  caller("TitleCell", "features/priorities/priorities-columns.tsx", [
    { id: "priorities-description-excerpt", route: "priorities", context: "page" },
  ]),
  caller("IssueCard", "features/project/IssueBoard.tsx", [
    { id: "project-board-open-asks", route: "project", context: "page" },
  ]),
  caller("ProjectPage", "features/project/ProjectPage.tsx", [
    { id: "project-name-heading", route: "project", context: "page" },
  ]),
  caller("UnreadDot", "features/project/UnreadDot.tsx", [
    { id: "project-list-unread", route: "project", context: "page" },
    { id: "project-board-unread", route: "project", context: "page" },
    { id: "priority-work-unread", route: "priority", context: "page" },
    { id: "priorities-none-unread", route: "priorities", context: "page" },
    { id: "priorities-backlog-unread", route: "priorities", context: "page" },
  ]),
  caller("QueuePlace", "features/project/issues-table-columns.tsx", [
    { id: "project-list-queue", route: "project", context: "page" },
    { id: "priority-work-queue", route: "priority", context: "page" },
  ]),
  caller("renderings", "features/project/issues-table-columns.tsx", [
    { id: "priority-work-title", route: "priority", context: "page" },
    { id: "priorities-none-title", route: "priorities", context: "page" },
    { id: "priorities-backlog-title", route: "priorities", context: "page" },
  ]),
  caller("IssueTableStatus", "features/project/issues-table-page.tsx", [
    { id: "project-list-status", route: "project", context: "page" },
    { id: "priority-work-status", route: "priority", context: "page" },
    { id: "priorities-none-status", route: "priorities", context: "page" },
    { id: "priorities-backlog-status", route: "priorities", context: "page" },
  ]),
  caller("ArchitectureSourcesSection", "features/settings/ArchitectureSourcesSection.tsx", [
    { id: "settings-source-repository", route: "settings", context: "page" },
    { id: "settings-source-branch", route: "settings", context: "page" },
  ]),
  caller("LegionDaemonsSection", "features/settings/LegionDaemonsSection.tsx", [
    { id: "settings-legion-state-url", route: "settings", context: "page" },
  ]),
  caller("ProjectsSection", "features/settings/ProjectsSection.tsx", [
    { id: "settings-project-key", route: "settings", context: "page" },
    { id: "settings-project-name", route: "settings", context: "page" },
  ]),
  caller("DefaultRepositoryCell", "features/settings/ProjectsSection.tsx", [
    { id: "settings-default-repository", route: "settings", context: "page" },
  ]),
];
