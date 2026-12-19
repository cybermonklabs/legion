import { type ComponentProps, type ReactNode, useEffect, useRef } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { hearPresses } from "../issue-page/focus-keeper";
import { DraftPills } from "./draft-pills";

/**
 * The foot of a composer outside the issue page's line, in the document's order: the line on
 * pasting a file, Send, the line under Send (`hint`), and then one group of the parts that redraw
 * without the reader's own act - the draft's pills, which read the draft once the typing rests,
 * and what the host hands as `children`, its kept offers, delivery notices and send state, which
 * change as a read, a send or an upload answers. The group is drawn where `redrawOrder` puts it
 * (`composerRedrawOrder`): on the side of Send away from the edge the composer's box is held at,
 * so growth does not move Send. During a page press, a non-empty group keeps at least its starting
 * height until one task after the press ends. Its contents still redraw, but shrinking cannot
 * clamp the document's scroll range during the press. A reader of the document hears Send with
 * the line that names it (`footId`) and then the group. A compact composer draws neither the
 * paste line nor the pills.
 */
export function ComposerFoot({
  children,
  compact,
  footId,
  footTone,
  gap,
  held,
  hint,
  pills,
  redrawOrder,
  pillsHold,
  sendBusy,
  sendMark,
  submitReason,
  title,
}: {
  /** The host's parts of the group after Send: its kept offers, delivery notices and send state. */
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly footId: string;
  readonly footTone: string;
  /** The space between the foot's parts (`composerFootGap`). */
  readonly gap: string;
  /** Holds Send while the draft is held: its send is out, or an Inbox reply's read after it. */
  readonly held: boolean;
  /** The line under Send, whose id is `footId`: why it refuses, else how to send. */
  readonly hint: ReactNode;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  /** The order class that draws the group on the side of Send its box grows on
   *  (`composerRedrawOrder`). */
  readonly redrawOrder: string;
  /** Filled by `DraftPills` while it is drawn: holds the pills through a press (`holdOn`). */
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly sendBusy: string | undefined;
  /** The marks Send carries for a timed press (`RefusableButton.wordsMark`), else none. */
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  const redrawGroup = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const group = redrawGroup.current;
    if (group === null) return;
    let holding = false;
    let releaseTimer: number | undefined;
    const release = () => {
      releaseTimer = undefined;
      holding = false;
      group.style.removeProperty("min-height");
      group.style.removeProperty("display");
    };
    const unhear = hearPresses(
      group.ownerDocument,
      () => {
        window.clearTimeout(releaseTimer);
        releaseTimer = undefined;
        const height = group.getBoundingClientRect().height;
        if (height === 0) return;
        holding = true;
        group.style.minHeight = `${height}px`;
        // Even an emptied group keeps its flex item and gap despite `empty:hidden`.
        group.style.display = "flex";
      },
      () => {
        if (!holding) return;
        // As in IssueTitleRow, wait until the native click task ends before allowing shrinkage.
        releaseTimer = window.setTimeout(release, 0);
      }
    );
    return () => {
      unhear();
      window.clearTimeout(releaseTimer);
      release();
    };
  }, []);

  return (
    <>
      {compact ? null : (
        <p className={`text-xs ${footTone}`}>
          Paste or drop a picture to show it inline, or any other file to attach it.
        </p>
      )}
      <div className={`flex flex-col ${gap}`}>
        <RefusableButton
          busy={sendBusy}
          className="self-start"
          held={held}
          refusal={submitReason ?? null}
          refusalShownBy={footId}
          type="submit"
          wordsMark={sendMark}
        >
          {title}
        </RefusableButton>
        {hint}
        {/* Outside a press hold, an empty group is no flex item and adds no gap. */}
        <div className={`flex flex-col ${gap} empty:hidden ${redrawOrder}`} ref={redrawGroup}>
          {compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />}
          {children}
        </div>
      </div>
    </>
  );
}
