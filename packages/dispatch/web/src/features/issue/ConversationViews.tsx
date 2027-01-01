import type { ReactNode } from "react";

import { Chip } from "../../components/Chip";
import { CONVERSATION_VIEWS, type ConversationView } from "./issue-tab-list";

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
    <div className="flex min-w-0 flex-wrap items-center gap-2 py-2 [overflow-anchor:none]">
      <fieldset
        aria-label="View"
        className="flex min-w-0 flex-wrap items-center gap-2 md:any-pointer-coarse:gap-4"
      >
        {CONVERSATION_VIEWS.map(({ label, value }) => (
          <Chip
            key={value}
            onClick={() => {
              if (value !== view) onChange(value);
              else if (value !== "conversation") onChange("conversation");
            }}
            selected={value === view}
            size="compact"
          >
            {label}
          </Chip>
        ))}
      </fieldset>
      {children}
    </div>
  );
}
