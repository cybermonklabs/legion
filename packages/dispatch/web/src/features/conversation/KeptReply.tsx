import type { Actor } from "@legion/contracts";
import type { ReactNode } from "react";
import { AgentName } from "../refs/AgentName";
import { type AgentNames, CachedAuthor } from "./CachedAuthor";
import type { ReplyTarget } from "./composer-model";
import { GONE_REPLY_WORDS, KEPT_MESSAGE_WORDS, KEPT_REPLY_WORDS } from "./composer-words";
import { addressWords } from "./send-request";
import type { AwayDraft } from "./unsent-drafts";

export function KeptReply({
  actor,
  parentKind = "comment",
  press,
}: {
  readonly actor: Actor;
  readonly parentKind?: ReplyTarget["parentKind"];
  readonly press?: string;
}): ReactNode {
  const parent = parentKind === "message" ? "message" : "comment";
  return (
    <>
      {KEPT_REPLY_WORDS.before[parent]}
      <AgentName actor={actor} inline />
      {KEPT_REPLY_WORDS.after}
      {press ?? KEPT_REPLY_WORDS.control[parent]}
      {KEPT_REPLY_WORDS.end}
    </>
  );
}

export function GoneReply({
  actor,
  agentNames = "live",
  deleted = false,
  parentKind,
  waits = false,
}: {
  readonly actor: Actor;
  readonly agentNames?: AgentNames;
  readonly deleted?: boolean;
  readonly parentKind: ReplyTarget["parentKind"];
  readonly waits?: boolean;
}): ReactNode {
  if (agentNames === "cache") {
    return (
      <>
        {GONE_REPLY_WORDS.before[parentKind]}
        <CachedAuthor actor={actor} />
        {GONE_REPLY_WORDS.answered}
        {deleted ? GONE_REPLY_WORDS.became.deleted : GONE_REPLY_WORDS.became.gone}
        {GONE_REPLY_WORDS.kept}
        {waits ? GONE_REPLY_WORDS.waits : ""}
        {GONE_REPLY_WORDS.end}
      </>
    );
  }
  return (
    <>
      {GONE_REPLY_WORDS.before[parentKind]}
      <AgentName actor={actor} inline />
      {GONE_REPLY_WORDS.answered}
      {deleted ? GONE_REPLY_WORDS.became.deleted : GONE_REPLY_WORDS.became.gone}
      {GONE_REPLY_WORDS.kept}
      {waits ? GONE_REPLY_WORDS.waits : ""}
      {GONE_REPLY_WORDS.end}
    </>
  );
}

export function keptAwayLine({ owner, replyTo }: AwayDraft): ReactNode {
  if (replyTo === null) {
    return `${KEPT_MESSAGE_WORDS.before}${addressWords({ owner, replyTo }, "for")}${KEPT_MESSAGE_WORDS.after}`;
  }
  return <KeptReply actor={replyTo.actor} parentKind={replyTo.parentKind} />;
}
