import type { Agent } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { agentCommentsQuery } from "../../api/queries";
import { Timestamp } from "../../components/list/age";
import { useSending } from "../../hooks/useSending";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault } from "../../theme/shell-classes";
import { replyParentOf } from "../conversation/composer-model";
import { listedReplies } from "../conversation/conversation-model";
import { deliveryCapabilities, deliveryModesOf, MODE_LABELS } from "../conversation/delivery";
import { quoteInto } from "../threads/quote-reply";
import { AgentMessageComposer, type AgentReply, agentSendKey } from "./AgentMessageComposer";
import { AgentMessageList } from "./AgentMessageList";
import { rowPosts } from "./exchange-delivery";
import { leaveAgentComposer } from "./keyboard";

/** What a row shows once opened: its conversation and its composer. It reads the row's send, so
 *  a row never opened watches no send, and holds every Reply while that send is out, from Send's
 *  own task on. */
export function AgentRowDetails({
  agent,
  expanded,
  hidden,
  id,
  liveAgents,
  replyTo,
  setReplyTo,
}: {
  agent: Agent;
  expanded: boolean;
  hidden: boolean;
  id: string;
  liveAgents: readonly Agent[] | undefined;
  replyTo: AgentReply | null;
  setReplyTo: (reply: AgentReply | null) => void;
}): ReactNode {
  const sendKey = useMemo(() => agentSendKey(agent.session_id), [agent.session_id]);
  const hold = useSending(sendKey);
  const modes = deliveryModesOf(deliveryCapabilities(agent));
  // The session's conversation as the row's list reads it (`AgentMessageList`), the same read,
  // whatever a fold or a Clear shows of it: a draft the composer keeps for one of its messages
  // goes back by that message's Reply, and one kept for a message the read no longer holds is
  // drawn itself (`ListedReplies`). Until the read answers, every kept reply is as it was. The
  // message a reply quotes is looked up there too, so a draft open when its author deletes or
  // edits that message quotes what became of it.
  const messages = useQuery(agentCommentsQuery(agent.session_id));
  const posts = useMemo(() => (messages.data ?? []).flatMap(rowPosts), [messages.data]);
  const listed = useMemo(
    () => (messages.data === undefined ? undefined : listedReplies(posts)),
    [messages.data, posts]
  );
  // The conversation grows above the composer inside the same absolutely positioned row.
  // Exclude this box from window anchoring so an anchor below the inserted content cannot move
  // the window when a send lands after a loss the reader did not cause.
  return (
    <div
      className={`border-t px-4 pb-4 [overflow-anchor:none] ${borderDefault}`}
      hidden={!expanded}
      id={id}
    >
      <div
        className={`mt-3 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs ${textMutedOnCanvas}`}
      >
        {modes.length === 0 ? (
          // A session that advertises no mode refuses every message: an empty list says its plugin
          // cannot reach its conversation, and a list of unknown capabilities names no mode to use.
          <span>Takes no messages</span>
        ) : (
          modes.map((mode) => <span key={mode}>{MODE_LABELS[mode]}</span>)
        )}
        {agent.last_seen === 0 ? null : (
          <span>
            Seen <Timestamp at={new Date(agent.last_seen).toISOString()} />
          </span>
        )}
      </div>
      <AgentMessageList
        agent={agent}
        liveAgents={liveAgents}
        // The composer answers the quoted message, with the quote at the end of what it holds.
        onQuoteReply={
          modes.length === 0 || hold.sending
            ? undefined
            : (next, blocks) => {
                if (hold.sendingNow()) return;
                setReplyTo(next);
                quoteInto(sendKey, blocks);
              }
        }
        onReply={(next) => {
          if (!hold.sendingNow()) setReplyTo(next);
        }}
        // Open means on screen: an expanded row a closed fold or a filter hides is as unseen as
        // a collapsed one, so it marks nothing read, and showing it again is an open that
        // freezes its unread set afresh.
        open={expanded && !hidden}
        replyDisabled={hold.sending}
      />
      <div data-agent-composer="">
        <AgentMessageComposer
          agent={agent}
          hold={hold}
          listed={listed}
          onCancelReply={() => setReplyTo(null)}
          onClose={leaveAgentComposer}
          replyParent={replyParentOf(replyTo?.target ?? null, posts)}
          replyTo={replyTo}
          sendKey={sendKey}
        />
      </div>
    </div>
  );
}
