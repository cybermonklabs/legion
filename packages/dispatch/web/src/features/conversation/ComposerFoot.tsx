import type { ComponentProps, MouseEvent, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { DraftPills } from "./draft-pills";

/**
 * The foot of a composer outside the issue page's line, in the document's order: the line on
 * pasting a file, Send, the line under Send (`hint`), and then one group of the parts that redraw
 * without the reader's own act - the draft's pills, which read the draft once the typing rests,
 * and what the host hands as `children`, its kept offers, delivery notices and send state, which
 * change as a read, a send or an upload answers. The group is drawn where `redrawOrder` puts it
 * (`composerRedrawOrder`): on the side of Send away from the edge the composer's box is held at,
 * so a press of Send stays on Send while the group redraws. A reader of the document hears Send
 * with the line that names it (`footId`) and then the group. A compact composer draws neither the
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
  keepFocusOnPress,
  pills,
  redrawOrder,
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
  /** Send's press leaves the focus where it is, so a reference list the field shows while it
   *  holds the focus stays open under the press, and `send` closes it. */
  readonly keepFocusOnPress: (event: MouseEvent<HTMLElement>) => void;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  /** The order class that draws the group on the side of Send its box grows on
   *  (`composerRedrawOrder`). */
  readonly redrawOrder: string;
  readonly sendBusy: string | undefined;
  /** The marks Send carries for a timed press (`RefusableButton.wordsMark`), else none. */
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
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
          onMouseDown={keepFocusOnPress}
          refusal={submitReason ?? null}
          refusalShownBy={footId}
          type="submit"
          wordsMark={sendMark}
        >
          {title}
        </RefusableButton>
        {hint}
        {/* With nothing to show the group is no flex item, so it adds no gap. */}
        <div className={`flex flex-col ${gap} empty:hidden ${redrawOrder}`}>
          {compact ? null : <DraftPills pills={pills} />}
          {children}
        </div>
      </div>
    </>
  );
}
