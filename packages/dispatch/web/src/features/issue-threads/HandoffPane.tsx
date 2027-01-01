import { type ReactNode, useId } from "react";

import type { HandoffSummary } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { usePaintMark } from "../../components/list/paint-mark";
import { textMutedOnCanvas } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { HandoffFields } from "../conversation/HandoffTurn";
import { PaneFrame } from "../inbox/PaneDocument";
import { PaneHead } from "../inbox/reading-view-slots";
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { handoffTitle } from "./handoff-rows";
import { ConversationPin } from "./ThreadActions";

export function HandoffPane({ handoff }: { handoff: HandoffSummary }): ReactNode {
  const fieldsId = useId();
  const mark = usePaintMark();
  return (
    <PaneFrame
      head={
        <PaneHead key={handoff.id}>
          <CopyRefButton
            route={{ handoffId: handoff.id, key: handoff.issue_key, kind: "handoff" }}
          />
          <ConversationPin id={handoff.id} issueKey={handoff.issue_key} kind="handoff" />
        </PaneHead>
      }
      label="Selected handoff"
    >
      <div data-issue-threads-handoff={handoff.id}>
        <h2
          className={`text-sm font-semibold ${textPrimaryOnCanvas}`}
          data-inbox-thread-subject=""
          {...{ elementtiming: mark }}
        >
          {handoffTitle(handoff)}
        </h2>
        <p className={`mt-1 flex items-baseline gap-2 text-sm ${textMutedOnCanvas}`}>
          <AgentName actor={handoff.author} className="font-semibold" inline />
          <Timestamp at={handoff.created_at} />
        </p>
        <HandoffFields handoffId={handoff.id} id={fieldsId} />
      </div>
    </PaneFrame>
  );
}
