import { useKeymap } from "../../hooks/keymap";
import type { IssuePriorityWrite } from "../issue/useIssuePriority";

export function useIssuePalette({
  isClosed,
  priorityWrite,
  requestStatus,
  saving,
}: {
  isClosed: boolean;
  priorityWrite: IssuePriorityWrite;
  requestStatus: (status: string) => void;
  saving: boolean;
}): void {
  useKeymap("issue", [
    {
      action: "issue.close",
      effect: "moves nothing",
      run: () => requestStatus("done"),
      when: () => !isClosed && !saving,
    },
    {
      action: "issue.reopen",
      effect: "moves nothing",
      run: () => requestStatus("backlog"),
      when: () => isClosed && !saving,
    },
    ...(
      [
        { action: "issue.set-p0", level: 0 },
        { action: "issue.set-p1", level: 1 },
        { action: "issue.set-p2", level: 2 },
        { action: "issue.set-p3", level: 3 },
      ] as const
    ).map(({ action, level }) => ({
      action,
      effect: "moves nothing" as const,
      run: () => priorityWrite.submit(level),
      when: () => !isClosed,
    })),
  ]);
}
