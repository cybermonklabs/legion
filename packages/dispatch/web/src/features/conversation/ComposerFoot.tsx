import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
  children,
  compact,
  footId,
  footTone,
  hint,
  onRefusedPress,
  pills,
  sendBusy,
  submitReason,
  title,
}: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly footId: string;
  readonly footTone: string;
  /** The line under Send, whose id is `footId`: why it refuses, else how to send. */
  readonly hint: ReactNode;
  /** Hears a press of Send while it refuses (`RefusableButton`). */
  readonly onRefusedPress?: () => void;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly sendBusy: string | undefined;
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
      <RefusableButton
        busy={sendBusy}
        onRefusedPress={onRefusedPress}
        refusal={submitReason ?? null}
        refusalShownBy={footId}
        type="submit"
      >
        {title}
      </RefusableButton>
      {hint}
    </>
  );
}
