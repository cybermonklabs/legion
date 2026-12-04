import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
  children,
  compact,
  footId,
  mutedLineTone,
  pills,
  sendBusy,
  submitReason,
  title,
}: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly footId: string;
  readonly mutedLineTone: string;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly sendBusy: string | undefined;
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  return (
    <>
      {compact ? null : (
        <>
          <p className={`text-xs ${mutedLineTone}`}>
            Paste or drop a picture to show it inline, or any other file to attach it.
          </p>
          <DraftPills pills={pills} />
        </>
      )}
      {children}
      <RefusableButton
        busy={sendBusy}
        refusal={submitReason ?? null}
        refusalShownBy={footId}
        type="submit"
      >
        {title}
      </RefusableButton>
      {/* Say why Send refuses without requiring a hover, or show how to send if it can go. */}
      <p className={`text-xs ${mutedLineTone}`} id={footId}>
        {submitReason ?? "Ctrl/Cmd+Enter to send · Enter for a new line"}
      </p>
    </>
  );
}
