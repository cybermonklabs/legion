import type { CommentWithTrees } from "@legion/contracts";
import { type ReactNode, useMemo, useState } from "react";
import { AgentRecipientList } from "../agents/AgentRecipientList";
import { useCachedAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { mentionOptions } from "../refs/party-options";
import { MessageBox, type ThreadParty } from "./MessageBox";
import { MESSAGE_WORDS } from "./message-words";

export function NewMessageThread({
  issueKey,
  onSent,
}: {
  readonly issueKey: string;
  readonly onSent: (comment: CommentWithTrees) => void;
}): ReactNode {
  const text = useCachedAgentText();
  const live = useAgentRows();
  const [party, setParty] = useState<ThreadParty>();
  const options = useMemo(() => mentionOptions(live.agents, text), [live.agents, text]);

  return (
    <div className="flex min-w-0 flex-col gap-3" data-new-thread="">
      <AgentRecipientList
        choice={{
          chosen: party?.target,
          filterLabel: MESSAGE_WORDS.agent_filter,
          issueKey,
          label: MESSAGE_WORDS.agent,
          onChoose: ({ delivery, option }) => setParty({ delivery, target: option.target }),
        }}
      />
      <div data-thread-box="new">
        <MessageBox
          options={live.current ? options : []}
          party={party}
          autoFocus
          issueKey={issueKey}
          label={MESSAGE_WORDS.box}
          onSent={onSent}
          sendKey={["threads-new-thread", issueKey]}
        />
      </div>
    </div>
  );
}
