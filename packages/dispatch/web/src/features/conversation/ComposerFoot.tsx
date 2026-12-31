import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { ReplySent } from "../ask-body/held-foot";
import { useMediaQuery } from "../shell/useDialog";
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
    sendMark,
    sentTone,
    submitReason,
    title,
    unsent,
  }: ComponentProps<typeof ComposerFoot>,
  pillsBeforeSend: boolean
): ReactNode {
  const draftPills = compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />;
  return (
    <>
      {pillsBeforeSend ? draftPills : null}
      {children}
      {palette === "page" ? (
        <PageSend
          busy={sendBusy}
          held={held}
          mark={sendMark}
          reason={submitReason}
          reasonShownBy={footId}
        >
          {title}
        </PageSend>
      ) : (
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
      )}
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
