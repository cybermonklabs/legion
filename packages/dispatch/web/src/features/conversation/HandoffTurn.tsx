import { type ReactNode, useEffect, useId, useState } from "react";
import { Timestamp } from "../../components/list/age";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { textPrimaryOnSurface } from "../../theme/classes";
import { linkText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";
import type { DwellRef } from "../shell/useDwell";
import { AvatarTurn, TurnPin, UnreadMark } from "./ConversationCards";
import type { Conversation } from "./conversation-model";
import { HandoffFields } from "./HandoffFields";

export function HandoffTurn({
  current,
  item,
  onPin,
  pinned,
  register,
}: {
  current: boolean;
  item: Extract<Conversation, { kind: "handoff" }>;
  onPin: () => void;
  pinned: boolean;
  register?: DwellRef;
}): ReactNode {
  const [expanded, setExpanded] = useState(false);
  useEffect(() => {
    if (current) setExpanded(true);
  }, [current]);
  const fieldsId = useId();
  const { author, phase, version } = item.handoff;
  const firstScreen = useTurnFirstScreen();
  return (
    <AvatarTurn
      actions={<TurnPin onPin={onPin} pinned={pinned} />}
      author={author}
      current={current}
      id={item.id}
      register={register}
    >
      <p className={`flex items-baseline gap-2 text-sm ${textSecondaryOnSurface}`}>
        <AgentName actor={author} className="font-semibold" inline />
        {}
        <span {...firstScreen}>
          <Timestamp at={item.handoff.created_at} />
        </span>
        <UnreadMark at={item.at} />
      </p>
      <p className={`font-medium ${textPrimaryOnSurface}`}>
        {phase} handoff, version {version}
      </p>
      <button
        aria-controls={expanded ? fieldsId : undefined}
        aria-expanded={expanded}
        className={`min-h-8 text-sm font-medium ${linkText}`}
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        {expanded ? "Hide fields" : "Show fields"}
      </button>
      {expanded ? <HandoffFields handoffId={item.handoff.id} id={fieldsId} /> : null}
    </AvatarTurn>
  );
}
