import type { ReactNode } from "react";

import type { Actor } from "../../api/types";
import { AgentName } from "../refs/AgentName";
import { type AgentNames, CachedAuthor } from "./CachedAuthor";
import type { ReplyTarget } from "./composer-model";
import { GONE_REPLY_WORDS, KEPT_MESSAGE_WORDS, KEPT_REPLY_WORDS } from "./composer-words";
import { addressWords } from "./send-request";
import type { AwayDraft } from "./unsent-drafts";

export interface AroundAuthor {
  readonly after: string;
  readonly before: string;
}

export type KeptReplyWords = Readonly<Record<ReplyTarget["parentKind"], AroundAuthor>>;

export interface GoneReplyWords {
  readonly after: Readonly<
    Record<"deleted" | "gone", { readonly now: string; readonly waits: string }>
  >;
  readonly before: Readonly<Record<ReplyTarget["parentKind"], string>>;
}

export function KeptReply({
  actor,
  parentKind = "comment",
  press,
  words,
}: {
  readonly actor: Actor;
  readonly parentKind?: ReplyTarget["parentKind"];
  readonly press?: string;
  readonly words?: KeptReplyWords;
}): ReactNode {
  if (words !== undefined) {
    return (
      <>
        {words[parentKind].before}
        <AgentName actor={actor} inline />
        {words[parentKind].after}
      </>
    );
  }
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
  listing,
  parentKind,
  waits = false,
  words,
}: {
  readonly actor: Actor;
  readonly agentNames?: AgentNames;
  readonly deleted?: boolean;
  readonly listing?: "deleted" | "gone" | "unknown";
  readonly parentKind: ReplyTarget["parentKind"];
  readonly waits?: boolean;
  readonly words?: GoneReplyWords;
}): ReactNode {
  if (words !== undefined) {
    const after = words.after[deleted ? "deleted" : "gone"];
    return (
      <>
        {words.before[parentKind]}
        <AgentName actor={actor} inline />
        {waits ? after.waits : after.now}
      </>
    );
  }
  if (agentNames === "cache") {
    return (
      <>
        {GONE_REPLY_WORDS.before[parentKind]}
        <CachedAuthor actor={actor} />
        {GONE_REPLY_WORDS.answered}
        {GONE_REPLY_WORDS.became[listing ?? (deleted ? "deleted" : "gone")]}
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
      {GONE_REPLY_WORDS.became[listing ?? (deleted ? "deleted" : "gone")]}
      {GONE_REPLY_WORDS.kept}
      {waits ? GONE_REPLY_WORDS.waits : ""}
      {GONE_REPLY_WORDS.end}
    </>
  );
}

export function keptAwayLine({ owner, replyTo }: AwayDraft, words?: KeptReplyWords): ReactNode {
  if (replyTo === null) {
    return `${KEPT_MESSAGE_WORDS.before}${addressWords({ owner, replyTo }, "for")}${KEPT_MESSAGE_WORDS.after}`;
  }
  return <KeptReply actor={replyTo.actor} parentKind={replyTo.parentKind} words={words} />;
}
