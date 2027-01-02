import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { useMediaQuery } from "../../hooks/useDialog";
import { ReplySent } from "../ask-body/held-foot";
import type { TONES } from "./composer-look";
import { DraftPills } from "./draft-pills";
import { PageSend } from "./PageSend";

const SM_VIEWPORT_QUERY = "(min-width: 40rem)";

export function ComposerFoot(props: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly docked: boolean;
  readonly footId: string;
  readonly held: boolean;
  readonly hint: ReactNode;
  readonly palette: keyof typeof TONES;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly sendBusy: string | undefined;
  readonly sendClass?: string;
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly sentTone?: string;
  readonly unsent?: ComponentProps<typeof ReplySent>["unsent"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  if (props.docked && !props.compact) return <DockedComposerFoot {...props} />;
  return renderComposerFoot(props, true);
}

function DockedComposerFoot(props: ComponentProps<typeof ComposerFoot>): ReactNode {
  const sm = useMediaQuery(SM_VIEWPORT_QUERY);
  return renderComposerFoot(props, !sm);
}

function renderComposerFoot(
  {
    children,
    compact,
    footId,
    held,
    hint,
    palette,
    pills,
    pillsHold,
    sendBusy,
    sendClass,
    sendMark,
    sentTone,
    submitReason,
    title,
    unsent,
  }: ComponentProps<typeof ComposerFoot>,
  pillsBeforeSend: boolean
): ReactNode {
  const Send = palette === "page" ? PageSend : RefusableButton;
  const draftPills = compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />;
  return (
    <>
      {pillsBeforeSend ? draftPills : null}
      {children}
      <Send
        busy={sendBusy}
        className={sendClass}
        held={held}
        refusal={submitReason ?? null}
        refusalShownBy={footId}
        type="submit"
        wordsMark={sendMark}
      >
        {title}
      </Send>
      {sentTone === undefined ? null : (
        <ReplySent
          className={`${unsent === undefined ? "ps-2" : ""} ${sentTone}`}
          unsent={unsent}
        />
      )}
      {hint}
      {pillsBeforeSend ? null : draftPills}
    </>
  );
}
