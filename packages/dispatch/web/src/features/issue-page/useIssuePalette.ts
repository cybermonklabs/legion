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
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => requestStatus("done"),
      when: () => !isClosed && !saving,
    },
    {
      effect: "moves nothing",
      id: "reopen",
      keys: [],
      label: "Reopen issue",
      run: () => requestStatus("backlog"),
      when: () => isClosed && !saving,
    },
    ...([0, 1, 2, 3] as const).map((level) => ({
      effect: "moves nothing" as const,
      id: `set-p${level}`,
      keys: [],
      label: `Set priority level P${level}`,
      run: () => priorityWrite.submit(level),
      when: () => !isClosed,
    })),
  ]);
}
