import type { ComponentProps, ReactNode } from "react";

import { RefusableButton } from "../../components/RefusableButton";
import { useMediaQuery } from "../shell/useDialog";
import { DraftPills } from "./draft-pills";

/** Match composerFormClass's `sm:` top-sticky edge exactly, including fractional viewport widths
 *  and a reader's default font size. */
const SM_VIEWPORT_QUERY = "(min-width: 40rem)";

/** Only the noncompact docked Conversation footer changes reference order with its anchored edge.
 *  Other hosts keep references before Send. DOM order matches visual and Tab order through one
 *  set of links, without CSS reordering. */
export function ComposerFoot(props: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly docked: boolean;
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
  if (props.docked && !props.compact) return <DockedComposerFoot {...props} />;
  return renderComposerFoot(props, true);
}

/** Owns the width listener only while a noncompact docked footer is mounted. */
function DockedComposerFoot(props: ComponentProps<typeof ComposerFoot>): ReactNode {
  const sm = useMediaQuery(SM_VIEWPORT_QUERY);
  return renderComposerFoot(props, !sm);
}

function renderComposerFoot(
  {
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
  }: ComponentProps<typeof ComposerFoot>,
  pillsBeforeSend: boolean
): ReactNode {
  const draftPills = compact ? null : <DraftPills pills={pills} />;
  return (
    <>
      {compact ? null : (
        <p className={`text-xs ${footTone}`}>
          Paste or drop a picture to show it inline, or any other file to attach it.
        </p>
      )}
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
        {title}
      </RefusableButton>
      {hint}
      {pillsBeforeSend ? null : draftPills}
    </>
  );
}
