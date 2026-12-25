import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { claimHoldingFromRead } from "../../components/list/holder";
import { queuedParts } from "../conversation/delivery";
import { AgentParts, useCachedAgentText } from "../refs/AgentName";
import { type AgentRegistry, useAgentRegistry } from "../refs/agent-registry";
import { stoppedWriteNote } from "../writes/keyed-write";
import { useWrites } from "../writes/write-store";
import {
  barNoteClassName,
  type Offer,
  type UnconfirmedPress,
  unconfirmedPress,
  useWordsState,
} from "./offer";
import { type SendToAgent, type SendToAgentOutcome, sendToAgent } from "./send-to-agent";

export const SEND_TO_AGENT_GROUP_ID = "search-group-send-to-agent";
export const SEND_TO_AGENT_OPTION_ID = "search-option-send-to-agent";

type OfferState =
  | { readonly kind: "sending"; readonly words: string }
  | {
      readonly agent: string;
      readonly kind: Exclude<SendToAgentOutcome["kind"], "refused">;
      readonly words: string;
    }
  | UnconfirmedPress;

function liveHolderOf(
  issue: IssueDetails | undefined,
  registry: Pick<AgentRegistry, "lastSeen" | "state" | "titles">
): string | undefined {
  if (issue === undefined) {
    return undefined;
  }
  const claim = issue.claim;
  if (claim === null || claim.actor.kind !== "session") {
    return undefined;
  }
  return claimHoldingFromRead(claim, registry, issue) === "holds" ? claim.actor.id : undefined;
}

export function useSendToAgentOffer({
  block,
  issue,
  offered,
  send = sendToAgent,
  words,
}: {
  readonly block: string | undefined;
  readonly issue: string | undefined;
  readonly offered: boolean;
  readonly send?: SendToAgent;
  readonly words: string;
}): Offer | undefined {
  const writes = useWrites();
  const detail = useQuery({
    ...issueQuery(issue),
    enabled: offered && issue !== undefined && words !== "",
  });
  const claim = detail.data?.claim;
  const registry = useAgentRegistry(
    { sessions: offered && claim?.actor.kind === "session" ? [claim.actor.id] : [] },
    offered
  );
  const text = useCachedAgentText();
  const [here, setState] = useWordsState<OfferState>(words);
  const holder = offered ? liveHolderOf(detail.data, registry) : undefined;
  if (issue === undefined || words === "" || (holder === undefined && here === undefined)) {
    return undefined;
  }
  const approve = (session: string) => {
    setState({ kind: "sending", words });
    send(writes, { block, issue, session, words }).then(
      (outcome) => {
        setState(
          outcome.kind === "refused"
            ? { kind: "refused", refusal: outcome.refusal, words }
            : { agent: text.sessionText(session, undefined), kind: outcome.kind, words }
        );
      },
      (error: unknown) => {
        setState(unconfirmedPress(error, words, "the message did not reach Dispatch."));
      }
    );
  };
  const sendable =
    holder !== undefined &&
    (here === undefined || here.kind === "refused" || here.kind === "stopped")
      ? holder
      : undefined;
  return {
    row:
      sendable === undefined
        ? undefined
        : {
            id: SEND_TO_AGENT_OPTION_ID,
            kind: "offer",
            label: `Send this to the agent on ${issue}`,
            select: () => approve(sendable),
          },
    said: <SendToAgentSaid issue={issue} state={here} />,
  };
}

function SendToAgentSaid({
  issue,
  state,
}: {
  readonly issue: string;
  readonly state: OfferState | undefined;
}): ReactNode {
  if (state === undefined) {
    return null;
  }
  if (state.kind === "sending") {
    return (
      <p className={barNoteClassName} role="status">
        Sending to the agent on {issue}…
      </p>
    );
  }
  if (state.kind === "refused") {
    return (
      <p className={barNoteClassName} data-testid="search-send-to-agent-said" role="alert">
        Could not send it to the agent on {issue}: {state.refusal}
      </p>
    );
  }
  if (state.kind === "stopped") {
    return (
      <p className={barNoteClassName} data-testid="search-send-to-agent-said" role="alert">
        {stoppedWriteNote(`your message to the agent on ${issue}`, "sent", {
          anew: "Pressing Send this to the agent again sends it as a new message.",
        })}
      </p>
    );
  }
  if (state.kind === "queued") {
    return (
      <p className={barNoteClassName} data-testid="search-send-to-agent-said" role="status">
        <AgentParts parts={queuedParts(state.agent)} />
      </p>
    );
  }
  return (
    <p className={barNoteClassName} data-testid="search-send-to-agent-said" role="status">
      Sent to {state.agent}, the agent on {issue}.
    </p>
  );
}
