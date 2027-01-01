import { ChoiceChips, CONTROL_GAP } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL } from "../../components/control-names";
import { CONVERSATION_VIEWS, type ConversationView } from "./issue-tab-list";

const VIEWS = CONVERSATION_VIEWS.map((view) => ({
  ...view,
  marks: { "data-control": CONTROL.chip },
}));

export function ConversationViews({
  children,
  onChange,
  view,
}: {
  readonly children?: ReactNode;
  readonly onChange: (view: ConversationView) => void;
  readonly view: ConversationView;
}): ReactNode {
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center py-2 md:any-pointer-coarse:py-4 [overflow-anchor:none] ${CONTROL_GAP}`}
    >
      <ChoiceChips
        choices={VIEWS}
        label="View"
        onChange={(pressed) => {
          const next = pressed === view ? "conversation" : pressed;
          if (next !== view) onChange(next);
        }}
        smallOnPhone
        value={view}
      />
      {children}
    </div>
  );
}
