import type { CommentWithTrees } from "@legion/contracts";
import { type ReactNode, useMemo, useState } from "react";
import { AgentRecipientList, useAgentChoices } from "../agents/AgentRecipientList";
import { useCachedAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { mentionOptions } from "../refs/party-options";
import { MessageBox } from "./MessageBox";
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
  const choices = useAgentChoices(issueKey);
  const [chosen, setChosen] = useState<string>();
  const options = useMemo(() => mentionOptions(live.agents, text), [live.agents, text]);
  const party = chosen === undefined ? undefined : choices?.parties.get(chosen);

  return (
    <div className="flex min-w-0 flex-col gap-3" data-new-thread="">
      <AgentRecipientList
        choice={{
          choices,
          chosen,
          filterLabel: MESSAGE_WORDS.agent_filter,
          label: MESSAGE_WORDS.agent,
          onChoose: setChosen,
        }}
      />
      <div data-thread-box="new">
        <MessageBox
          options={live.current ? options : []}
          party={
            party === undefined
              ? undefined
              : { delivery: party.delivery, target: party.option.target }
          }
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
