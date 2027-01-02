import type { IssueDetails } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { issueQuery } from "../../api/queries";
import { claimHoldingFromRead } from "../../components/list/holder";
import { queuedParts } from "../conversation/delivery";
import { AgentParts, useCachedAgentText } from "../refs/AgentName";
import { type AgentRegistry, useAgentRegistry } from "../refs/agent-registry";
import { commentQuery } from "../refs/reference-target";
import { stoppedWriteNote } from "../writes/keyed-write";
import { useWrites } from "../writes/useWrites";
import {
  barNoteClassName,
  type Offer,
  type UnconfirmedPress,
  unconfirmedPress,
  useWordsState,
} from "./offer";
import {
  type SendToAgent,
  type SendToAgentOutcome,
  sendToAgent,
  sendToAgentOutcome,
} from "./send-to-agent";

export const SEND_TO_AGENT_GROUP_ID = "search-group-send-to-agent";
export const SEND_TO_AGENT_OPTION_ID = "search-option-send-to-agent";

type OfferState =
  | { readonly kind: "sending"; readonly words: string }
  | { readonly kind: "reload-to-check"; readonly words: string }
  | { readonly kind: "copy-before-reload"; readonly words: string }
  | {
      readonly agent: string;
      readonly kind: "sent" | "queued";
      readonly words: string;
    }
  | {
      readonly agent: string;
      readonly kind: "pending";
      readonly messageId: string;
      readonly sessionId: string;
      readonly words: string;
    }
  | UnconfirmedPress;

interface SendToAgentSaidProps {
  readonly issue: string;
  readonly state: OfferState | undefined;
}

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
}): Offer<SendToAgentSaidProps> | undefined {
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
  const pending = here?.kind === "pending" ? here : undefined;
  const thread = useQuery({
    ...commentQuery(pending?.messageId),
    enabled: pending !== undefined,
  });
  const observed =
    pending !== undefined && thread.data !== undefined
      ? offerOutcome(
          sendToAgentOutcome(thread.data.comment),
          pending.agent,
          pending.sessionId,
          words
        )
      : here;
  const holder = offered ? liveHolderOf(detail.data, registry) : undefined;
  if (issue === undefined || words === "" || (holder === undefined && here === undefined)) {
    return undefined;
  }
  const approve = (session: string) => {
    setState({ kind: "sending", words });
    send(writes, { block, issue, session, words }).then(
      (outcome) => {
        setState(offerOutcome(outcome, text.sessionText(session, undefined), session, words));
      },
      (error: unknown) => {
        setState(unconfirmedPress(error, words, "the message did not reach Dispatch."));
      }
    );
  };
  const sendable =
    observed === undefined || observed.kind === "refused" || observed.kind === "stopped"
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
    said: { issue, state: observed },
  };
}

function offerOutcome(
  outcome: SendToAgentOutcome,
  agent: string,
  sessionId: string,
  words: string
): OfferState {
  switch (outcome.kind) {
    case "pending":
      return { ...outcome, agent, sessionId, words };
    case "refused":
    case "reload-to-check":
    case "copy-before-reload":
      return { ...outcome, words };
    default:
      return { ...outcome, agent, words };
  }
}

export function SendToAgentSaid({ issue, state }: SendToAgentSaidProps): ReactNode {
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
  if (state.kind === "reload-to-check") {
    return (
      <p className={barNoteClassName} role="status">
        Reload to check whether your message was sent.
      </p>
    );
  }
  if (state.kind === "copy-before-reload") {
    return (
      <p className={barNoteClassName} role="alert">
        This tab could not save your message. Copy your text before reloading.
      </p>
    );
  }
  if (state.kind === "pending") {
    return (
      <p className={barNoteClassName} data-testid="search-send-to-agent-said" role="status">
        On its way to {state.agent}, the agent on {issue}.
      </p>
    );
  }
  if (state.kind === "refused") {
    return (
      <p
        className={`${barNoteClassName} [overflow-wrap:anywhere]`}
        data-testid="search-send-to-agent-said"
        role="alert"
      >
        Could not send it to the agent on {issue}: {state.refusal}
      </p>
    );
  }
  if (state.kind === "stopped") {
    return (
      <p className={barNoteClassName} data-testid="search-send-to-agent-said" role="alert">
        {stoppedWriteNote(`your message to the agent on ${issue}`, "sent", {
          anew: "Pressing Send this to the agent again sends it as a new message.",
          stopped: state.stopped,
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
