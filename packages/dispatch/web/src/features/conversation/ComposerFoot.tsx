import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
  children,
  compact,
  footId,
  held,
  hint,
  pills,
  pillsHold,
  sendBusy,
  sendMark,
  submitReason,
  title,
}: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly footId: string;
  /** Holds Send while the draft is held: its send is out, or an Inbox reply's read after it. */
  readonly held: boolean;
  /** The line under Send, whose id is `footId`: why Send refuses, else empty. */
  readonly hint: ReactNode;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  /** Filled by `DraftPills` while it is drawn: holds the pills through a press (`holdOn`). */
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly sendBusy: string | undefined;
  /** The marks Send carries for a timed press (`RefusableButton.wordsMark`), else none. */
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  /** Send's words: the composer's title, inside an Inbox result in a box of its own. */
  readonly title: ReactNode;
}): ReactNode {
  return (
    <>
      {compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />}
      {children}
      <RefusableButton
        busy={sendBusy}
        held={held}
        refusal={submitReason ?? null}
        refusalShownBy={footId}
        type="submit"
        wordsMark={sendMark}
      >
        {title}
      </RefusableButton>
      {hint}
    </>
  );
}
