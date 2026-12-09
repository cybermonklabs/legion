import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
  children,
  compact,
  footId,
  footTone,
  held,
  hint,
  pills,
  sendBusy,
  sendMark,
  submitReason,
  title,
}: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly footId: string;
  readonly footTone: string;
  /** Holds Send while the draft is held: its send is out, or an Inbox reply's read after it. */
  readonly held: boolean;
  /** The line under Send, whose id is `footId`: why it refuses, else how to send. */
  readonly hint: ReactNode;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly sendBusy: string | undefined;
  /** The marks Send carries for a timed press (`RefusableButton.wordsMark`), else none. */
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  return (
    <>
      {compact ? null : (
        <>
          <p className={`text-xs ${footTone}`}>
            Paste or drop a picture to show it inline, or any other file to attach it.
          </p>
          <DraftPills pills={pills} />
        </>
      )}
      {children}
      {/* The card's filled send (`look="card"`), the design language's one control height -
          28 px on a desktop, 36 px below 768 px, with the 44 px press square `styles.css`
          gives a design control under a finger - where this send stood 36 px tall on a desktop
          (the design's Part 5, 21.2 rule 3; the triage's item 29; INFRA-6758's architect,
          2026-12-04, on the touch floor). */}
      <RefusableButton
        busy={sendBusy}
        held={held}
        look="card"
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
