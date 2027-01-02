import { type RefObject, useMemo } from "react";

import { useSettled } from "../../hooks/useSettled";
import { type AgentText, useCachedAgentText } from "../refs/AgentName";
import { type AgentRow, addressNames, useAgentRows, useAgentStates } from "../refs/agent-registry";
import {
  type DraftPartyReader,
  NO_DRAFT_PARTIES,
  readDraftParties,
} from "../refs/draft-party-reader";
import { type MentionOption, mentionOptions } from "../refs/party-options";
import type { PartyReference } from "../refs/party-references";
import { SEARCH_DEBOUNCE_MS } from "../refs/useRefPicker";
import {
  effectiveTargetsOf,
  type PlainModes,
  resolveOutbound,
  resolveOutboundDelivery,
  resolvePlainDelivery,
} from "./composer-delivery";
import type { SeededMention } from "./composer-draft";
import { composerReadsAgents } from "./composer-look";
import type { ComposerOwner, ReplyTarget } from "./composer-model";
import { type ComposedRequest, pickedDeliveryOf } from "./composer-request";
import { type HostDraft, prepareHostedComment } from "./hosted-draft";
import type { SentRequest } from "./send-request";

export interface AgentsToReach {
  readonly labels: AgentText["cached"];
  readonly options: readonly MentionOption[];
  readonly read: boolean;
  readonly statesKnownFor: string | undefined;
}

export function useDraftDelivery({
  body,
  candidates,
  compose,
  held,
  hostDraft,
  hostSeeds,
  owner,
  pickerOpen,
  reader,
  replyTo,
  suppliedAgents,
}: {
  readonly body: string;
  readonly candidates: readonly PartyReference[];
  readonly compose: (body: string, modes: PlainModes) => ComposedRequest;
  readonly held: SentRequest | undefined;
  readonly hostDraft: HostDraft | undefined;
  readonly hostSeeds: RefObject<readonly SeededMention[]>;
  readonly owner: ComposerOwner;
  readonly pickerOpen: boolean;
  readonly reader: DraftPartyReader | undefined;
  readonly replyTo: ReplyTarget | null;
  readonly suppliedAgents: readonly AgentRow[] | undefined;
}) {
  const labels = useCachedAgentText();
  const prepared = prepareHostedComment(hostDraft, body, reader, hostSeeds.current);
  const parties = useMemo(
    () => prepared?.parties ?? readDraftParties(body, reader, candidates) ?? NO_DRAFT_PARTIES,
    [body, reader, candidates, prepared?.parties]
  );
  const preparedBody = prepared?.body ?? body;
  const readsAgents = composerReadsAgents(suppliedAgents, owner);
  useAgentRows(readsAgents && pickerOpen);
  const targets = effectiveTargetsOf(owner, replyTo, parties).join("\n");
  const namedTargets = useSettled(targets, targets === "" ? 0 : SEARCH_DEBOUNCE_MS);
  const states = useAgentStates(addressNames(namedTargets.split("\n")), readsAgents, {
    keep: false,
  });
  const agents = suppliedAgents ?? states.agents;
  const options = useMemo(() => mentionOptions(agents, labels), [agents, labels]);
  const modes = resolvePlainDelivery(owner, replyTo, parties, options);
  const { plainMode, targetOptions, threadMode } = modes;
  const delivery = {
    heldPicked: pickedDeliveryOf(held, () => compose(preparedBody, modes)),
    owner,
    parties,
    plainMode,
    threadMode,
  };
  const outbound = resolveOutbound(preparedBody, delivery);
  const reach: AgentsToReach = {
    labels,
    options,
    read: readsAgents,
    statesKnownFor: states.current ? namedTargets : undefined,
  };
  return {
    notices: {
      ...resolveOutboundDelivery(outbound, { ...delivery, body, replyTo, targetOptions }),
      plainMode: threadMode ?? plainMode,
    },
    outbound,
    parties,
    prepared,
    reach,
  };
}
