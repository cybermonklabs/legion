import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { useKeymap } from "../shell/keymap";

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
      label: `Set priority P${level}`,
      run: () => priorityWrite.submit(level),
      // `PriorityEditor`'s `disabled` (`IssuePropertiesRow.tsx`), so the row is offered while
      // the priority takes input. The write goes in the issue's line of the keyed store
      // (`target: issue:<key>`, `useIssueFieldWrite.ts`), so a row run while another write of
      // the issue is in flight is sent after it rather than beside it.
      when: () => !isClosed,
    })),
  ]);
}
