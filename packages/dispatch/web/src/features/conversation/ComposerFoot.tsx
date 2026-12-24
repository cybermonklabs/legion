import type { ComponentProps, ReactNode } from "react";

import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { RefusableButton } from "../../components/RefusableButton";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { DraftPills } from "./draft-pills";

export function ComposerFoot({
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
}: {
  readonly children: ReactNode;
  readonly compact: boolean;
  readonly footId: string;
  readonly held: boolean;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly hint: ReactNode;
  readonly pills: ComponentProps<typeof DraftPills>["pills"];
  readonly pillsHold: ComponentProps<typeof DraftPills>["holdOn"];
  readonly sendBusy: string | undefined;
  readonly sendMark: ComponentProps<typeof RefusableButton>["wordsMark"];
  readonly submitReason: string | undefined;
  readonly title: string;
}): ReactNode {
  const identifier = useInboxOpenElementTiming();
  return (
    <>
      {compact ? null : <DraftPills holdOn={pillsHold} pills={pills} />}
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
    </>
  );
}
