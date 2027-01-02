import type { HandoffSummary } from "@legion/contracts";
import { Sign } from "@legion/design/forms";
import type { MouseEvent, ReactNode } from "react";
import { ShortRowFrame } from "../../components/list/InboxRowFrame";
import { isPlainClick } from "../../lib/plain-click";
import { badgeMed, textMutedOnCanvas } from "../../theme/classes";
import { issuePriority } from "../issue/issue-priority";
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { ReferenceHostIs } from "../refs/reference-host";
import { handoffRowId, handoffTitle } from "./handoff-rows";

export function HandoffShortRow({
  handoff,
  onSelect,
  phone,
  selected,
}: {
  handoff: HandoffSummary;
  onSelect: (id: string, event?: Event) => void;
  phone: boolean;
  selected: boolean;
}): ReactNode {
  const id = handoffRowId(handoff);
  const route = { handoffId: handoff.id, key: handoff.issue_key, kind: "handoff" } as const;
  const open = (event: MouseEvent<HTMLAnchorElement>) => {
    if (!isPlainClick(event.nativeEvent)) return;
    event.preventDefault();
    onSelect(id, event.nativeEvent);
  };
  return (
    <ShortRowFrame
      age="relative"
      at={handoff.created_at}
      context={false}
      group="threads"
      id={id}
      onRelease={undefined}
      onSelect={onSelect}
      priority={issuePriority({ priority: null })}
      section="human"
      selected={selected}
      urgency={null}
    >
      {(part) => {
        switch (part) {
          case "kind":
            return (
              <span
                aria-label="Handoff"
                className={`grid size-5 shrink-0 place-items-center rounded-md text-xs ${badgeMed.bg} ${badgeMed.text}`}
                data-inbox-kind="handoff"
                role="img"
              >
                <span aria-hidden="true">
                  <Sign sign="handoff" />
                </span>
              </span>
            );
          case "title":
            return (
              <ReferenceHostIs host="control">
                <a
                  className={`min-w-0 grow truncate text-sm ${textMutedOnCanvas}`}
                  data-inbox-owner=""
                  href={buildIssuePath(route)}
                  onClick={open}
                >
                  {handoffTitle(handoff)}
                </a>
              </ReferenceHostIs>
            );
          case "end":
            return <CopyRefButton route={route} />;
          case "text":
            return phone ? (
              <p className="truncate">
                <AgentName actor={handoff.author} className="font-semibold" kind="static" /> handed
                off
              </p>
            ) : null;
          case "actions":
          case "after":
          case "approval":
          case "check":
          case "handled":
          case "owner":
            return null;
        }
      }}
    </ShortRowFrame>
  );
}
