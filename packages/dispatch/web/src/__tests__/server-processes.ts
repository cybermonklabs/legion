import type { ListOfRunningProcess } from "@legion/contracts/dispatch-api-internal";

export const SERVER_PROCESSES_READ = "/api/internal/server-processes?limit=200";

export function serverProcesses(...entries: readonly string[]): ListOfRunningProcess {
  return {
    items: entries.map((dashboard_entry, index) => ({
      commit: "",
      dashboard_entry,
      id: `019a1e11-0000-7000-8000-${String(index).padStart(12, "0")}`,
    })),
    next: null,
    total: entries.length,
  };
}
