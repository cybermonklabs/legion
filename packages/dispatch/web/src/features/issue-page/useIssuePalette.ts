import type { RefObject } from "react";

import type { IssuePriorityWrite } from "../issue/useIssuePriority";
import { useKeymap } from "../shell/keymap";
import { openFromControl } from "../shell/useDialog";
import { CONTROL_LABELS } from "./page-words";
import { firstUsable } from "./usable-control";

/** The header's control the palette's rows for closing and reopening hand the focus to before
 *  they ask: the one that opens the Issue actions group, where both moves stand. Never the
 *  action's own button, which takes a press only while that group is open: the question takes
 *  the focus as it opens, which closes the group behind it (`focusout`,
 *  `IssueActionsMenu.tsx`) and hides that button, so every way out would give the focus back to
 *  a control the reader cannot see - and the backdrop, a press the header's keeper leaves alone
 *  (`pressedOntoPage`, `focus-keeper.ts`), would drop it onto the page's body. The group's own
 *  control is drawn in every state and no write disables it. It is read through `firstUsable`
 *  (`usable-control.ts`), so a control that takes no press is answered as none at all. */
function moveControl(header: HTMLElement | null): HTMLElement | undefined {
  return firstUsable(
    header?.querySelector<HTMLElement>(`button[aria-label="${CONTROL_LABELS.issue_actions}"]`)
  );
}

/**
 * The issue actions that are reachable from the command palette alone (`$mod+k`): closing and
 * reopening an issue are too consequential for a single key, and the priority has both the
 * palette and `0`-`3`. Each row runs the same handler and carries the same guard as the control
 * the identity block draws, so a row is offered exactly while that control would take a click.
 *
 * Closing and reopening ask the rule's question, and each hands the focus to the control that
 * opens the Issue actions group, where both moves stand, before it asks (`openFromControl`,
 * `moveControl`). The palette gives the focus back to whatever held it as it opened and goes,
 * and runs the row after that, so a row the reader reached from the page itself runs with the
 * focus on no control: the question would record no opener and give the focus back to the
 * page's body at every way out. The header's keeper does not cover that: it leaves a focus the
 * reader's own press put on the page (`pressedOntoPage`, `focus-keeper.ts`), and a press on the
 * question's backdrop is one.
 *
 * It registers into the `issue` scope the view row pushes (`useIssueKeymap.ts`); it never
 * pushes one of its own.
 */
export function useIssuePalette({
  header,
  isClosed,
  priorityWrite,
  requestStatus,
  saving,
}: {
  /** The header the rows' control stands in, which `moveControl` reads it from. */
  header: RefObject<HTMLElement | null>;
  isClosed: boolean;
  priorityWrite: IssuePriorityWrite;
  /** The header's Close and Reopen (`IssueHeaderWrites.requestStatus`), which ask the rule's
   *  question where Dispatch would refuse the status. */
  requestStatus: (status: string) => void;
  /** Whether a write of the issue's own fields (`updateIssue`) is in flight: Close issue and
   *  Reopen issue, offered while one is, would submit a second, so their menu items refuse it. */
  saving: boolean;
}): void {
  useKeymap("issue", [
    {
      // Each row writes the issue and moves no one's focus or place.
      effect: "moves nothing",
      id: "close",
      keys: [],
      label: "Close issue",
      run: () => openFromControl(moveControl(header.current), () => requestStatus("done")),
      when: () => !isClosed && !saving,
    },
    {
      effect: "moves nothing",
      id: "reopen",
      keys: [],
      label: "Reopen issue",
      run: () => openFromControl(moveControl(header.current), () => requestStatus("backlog")),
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
