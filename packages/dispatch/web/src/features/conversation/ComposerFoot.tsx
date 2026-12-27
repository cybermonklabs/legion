import type { ComponentProps, ReactNode } from "react";

import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { RefusableButton } from "../../components/RefusableButton";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { useMediaQuery } from "../shell/useDialog";
import { DraftPills } from "./draft-pills";

const SM_VIEWPORT_QUERY = "(min-width: 40rem)";

export function ComposerFoot(props: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly docked: boolean;
  readonly footId: string;
  readonly held: boolean;
  // biome-ignore lint/plugin/free-element-prop: the caller owns the announcement for its submit control.
  readonly hint: ReactNode;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly sendBusy: string | undefined;
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  const identifier = useInboxOpenElementTiming();
  if (props.docked && !props.compact) {
    return <DockedComposerFoot foot={props} identifier={identifier} />;
  }
  return renderComposerFoot(props, true, identifier);
}

function DockedComposerFoot({
  foot,
  identifier,
}: {
  foot: ComponentProps<typeof ComposerFoot>;
  identifier: string | undefined;
}): ReactNode {
  const sm = useMediaQuery(SM_VIEWPORT_QUERY);
  return renderComposerFoot(foot, !sm, identifier);
}

function renderComposerFoot(
  {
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
  }: ComponentProps<typeof ComposerFoot>,
  pillsBeforeSend: boolean,
  identifier: string | undefined
): ReactNode {
  const draftPills = compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />;
  return (
    <>
      {pillsBeforeSend ? draftPills : null}
      {children}
      <RefusableButton
        busy={sendBusy}
        held={held}
        refusal={submitReason ?? null}
        refusalShownBy={footId}
        type="submit"
        wordsMark={sendMark}
      >
        {identifier === undefined ? (
          title
        ) : (
          <InboxOpenTextBox className="block" identifier={identifier} shows={[title]}>
            {title}
          </InboxOpenTextBox>
        )}
      </RefusableButton>
      {hint}
      {pillsBeforeSend ? null : draftPills}
    </>
  );
}
