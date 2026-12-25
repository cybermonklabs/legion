import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
  children,
  compact,
  footId,
  held,
  hint,
  onRefusedPress,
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
  readonly held: boolean;
  readonly hint: ReactNode;
  readonly onRefusedPress?: (() => void) | undefined;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly sendBusy: string | undefined;
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  return (
    <>
      {compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />}
      {children}
      <RefusableButton
        busy={sendBusy}
        held={held}
        {...(onRefusedPress === undefined ? {} : { onRefusedPress })}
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
