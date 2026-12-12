import { RefusableButton } from "@legion/design/components/RefusableButton";
import type { ComponentProps, ReactNode } from "react";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
  children,
  compact,
  footId,
  footTone,
  held,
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
          <p className={`type-meta ${footTone}`}>
            Paste or drop a picture to show it inline, or any other file to attach it.
          </p>
          <DraftPills pills={pills} />
        </>
      )}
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
      <p className={`type-meta ${footTone}`} id={footId}>
        {submitReason ?? "Ctrl/Cmd+Enter to send · Enter for a new line"}
      </p>
    </>
  );
}
