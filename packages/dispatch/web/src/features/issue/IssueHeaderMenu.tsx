import { type ReactNode, type RefObject, useId, useRef, useState } from "react";

import { dsGhostControl, MoreIcon } from "../../components/design-controls";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { surfaceMutedHoverBg, textPrimaryOnSurface } from "../../theme/classes";
import { card, textMutedOnSurface } from "../../theme/shell-classes";
import { CopyRefButton } from "../refs/CopyRefButton";

/**
 * The header's "⋯" menu, at the right of the tree beside Pin and Close issue
 * (the design's Part 2, 11.1 row 9 and 11.3): the acts a reader needs
 * rarely, one press away. Agents following opens the list of the agents subscribed to the issue,
 * with Unsubscribe, under the header's first line; it shows once the page's read of them has
 * answered, the read today's page makes. Set the parent opens the Parent row's editor in the
 * sidebar, and Copy reference copies the issue's reference.
 */
export function IssueHeaderMenu({
  agentsFollowing,
  issueKey,
  onAgentsFollowing,
  onSetParent,
  setParentDisabled,
  triggerRef,
}: {
  /** How many agents follow the issue; undefined while the page's read of them has not
   *  answered, or failed. */
  agentsFollowing: number | undefined;
  issueKey: string;
  onAgentsFollowing: () => void;
  onSetParent: () => void;
  triggerRef: RefObject<HTMLButtonElement | null>;
  setParentDisabled: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const panel = useRef<HTMLDivElement>(null);
  usePanelDismiss({ onOpenChange: setOpen, open, panelRef: panel, triggerRef });
  const item = `rounded-md px-2 py-1 text-left ${surfaceMutedHoverBg} disabled:cursor-not-allowed disabled:opacity-50`;
  const choose = (act: () => void) => () => {
    setOpen(false);
    act();
  };
  return (
    <span className="relative inline-flex">
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-label="More"
        // Below 768 px it is the 36 px box its neighbours are, so the 44 px press squares of
        // the three acts stand 8 px apart and overlap by nothing (Part 5, 22.3's hit targets):
        // the ghost control's own box is 32 px wide around its one mark, and a square centred
        // on it reached 6 px into Close issue's (step 9's review, fix 7).
        className={`${dsGhostControl} max-md:w-9 max-md:justify-center`}
        onClick={() => setOpen((was) => !was)}
        ref={triggerRef}
        title="More"
        type="button"
      >
        <MoreIcon />
      </button>
      <div
        className={`absolute top-full right-0 z-30 mt-1 flex w-56 flex-col gap-1 rounded-lg border p-1 text-sm shadow-lg ${card} ${textPrimaryOnSurface}`}
        data-issue-more-menu=""
        hidden={!open}
        id={panelId}
        ref={panel}
      >
        {agentsFollowing === undefined ? null : (
          // The count in the one style the design gives every count: the label, then the number
          // in the quiet colour, with no brackets (the design's Part 5, 22.4 fault 19).
          <button
            className={item}
            onClick={choose(() => {
              onAgentsFollowing();
              triggerRef.current?.focus({ preventScroll: true });
            })}
            type="button"
          >
            Agents following <span className={textMutedOnSurface}>{agentsFollowing}</span>
          </button>
        )}
        <button
          className={item}
          disabled={setParentDisabled}
          onClick={choose(onSetParent)}
          type="button"
        >
          Set the parent
        </button>
        <span className="flex items-center justify-between gap-2 px-2">
          Copy reference
          <CopyRefButton route={{ key: issueKey, kind: "issue" }} />
        </span>
      </div>
    </span>
  );
}
