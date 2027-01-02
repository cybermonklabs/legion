import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { useMediaQuery } from "../../hooks/useDialog";
import { ReplySent } from "../ask-body/held-foot";
import { TONES } from "./composer-look";
import { DraftPills } from "./draft-pills";
import { PageSend } from "./PageSend";

const SM_VIEWPORT_QUERY = "(min-width: 40rem)";

export function ComposerFoot(props: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly docked: boolean;
  readonly footId: string;
  readonly held: boolean;
  readonly palette: keyof typeof TONES;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly replySent: boolean;
  readonly sendBusy: string | undefined;
  readonly sendClass?: string;
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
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
    palette,
    pills,
    pillsHold,
    replySent,
    sendBusy,
    sendClass,
    sendMark,
    submitReason,
    title,
    unsent,
  }: ComponentProps<typeof ComposerFoot>,
  pillsBeforeSend: boolean
): ReactNode {
  const Send = palette === "page" ? PageSend : RefusableButton;
  const quietTone = TONES[palette].foot;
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
      {replySent ? (
        <ReplySent
          className={`${unsent === undefined ? "ps-2" : ""} ${quietTone}`}
          unsent={unsent}
        />
      ) : null}
      <p className={`min-h-[1lh] text-xs ${quietTone}`} id={footId}>
        {submitReason}
      </p>
      {pillsBeforeSend ? null : draftPills}
    </>
  );
}
