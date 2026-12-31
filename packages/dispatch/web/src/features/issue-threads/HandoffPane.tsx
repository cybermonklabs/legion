import { type ReactNode, useId } from "react";

import type { HandoffSummary } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { usePaintMark } from "../../components/list/paint-mark";
import { textMutedOnCanvas } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { HandoffFields } from "../conversation/HandoffTurn";
import { PaneFrame } from "../inbox/PaneDocument";
import { PaneCard } from "../inbox/ThreadPane";
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { handoffTitle } from "./handoff-rows";
import { ConversationPin } from "./ThreadActions";

export function HandoffPane({ handoff }: { handoff: HandoffSummary }): ReactNode {
  const fieldsId = useId();
  const mark = usePaintMark();
  return (
    <PaneFrame head={null} label="Selected handoff">
      <PaneCard key={handoff.id}>
        <div className="p-4" data-issue-threads-handoff={handoff.id}>
          <div className="flex items-center justify-between gap-2">
            <h2
              className={`min-w-0 text-sm font-semibold ${textPrimaryOnCanvas}`}
              data-inbox-thread-subject=""
              {...{ elementtiming: mark }}
            >
              {handoffTitle(handoff)}
            </h2>
            <div className="flex shrink-0 items-center gap-2">
              <CopyRefButton
                route={{ handoffId: handoff.id, key: handoff.issue_key, kind: "handoff" }}
              />
              <ConversationPin id={handoff.id} issueKey={handoff.issue_key} kind="handoff" />
            </div>
          </div>
          <p className={`mt-1 flex items-baseline gap-2 text-sm ${textMutedOnCanvas}`}>
            <AgentName actor={handoff.author} className="font-semibold" inline />
            <Timestamp at={handoff.created_at} />
          </p>
          <HandoffFields handoffId={handoff.id} id={fieldsId} />
        </div>
      </PaneCard>
    </PaneFrame>
  );
}
