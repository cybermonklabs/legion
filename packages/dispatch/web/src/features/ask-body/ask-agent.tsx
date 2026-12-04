import type { ReactNode } from "react";

import type { Actor, AskResolution } from "../../api/types";
import { usePageWords } from "../../components/tooltips";
import { pageAvatar, surfaceMutedStrongBg } from "../../theme/classes";
import { textSecondaryOnSurface } from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { AgentName, AskResolutionLine, askResolutionParts, useAgentText } from "../refs/AgentName";
import { type AskPalette, authored, type TextMarks } from "./ask-text";

/** The avatar's tile by the ground it stands on, as the body's own elements take the page's
 *  colours inside `NoTooltips` (`AskBody`'s `ON_PAGE`). Each pair is one `theme/classes.ts`
 *  registers. */
const AVATAR_TONES = {
  main: `${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  page: pageAvatar,
};

/**
 * The avatar of a byline: the asker's over the question and a replier's over the reply (the
 * design's Part 2, 9.2 rows 4 and 8; CR-4 of
 * dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be). The initials of the name
 * as the Conversation's turns draw them (`useAgentText().initials`), in a 20 px tile - square
 * for a session, round for a person - at the content edge of the line. A screen reader skips
 * it: the name stands beside it, and reads the author once.
 */
export function AskAvatar({
  actor,
  tone = "main",
}: {
  actor: Actor;
  /** The palette the tile draws in (`AVATAR_TONES`). */
  tone?: AskPalette;
}): ReactNode {
  const text = useAgentText();
  // Inside `NoTooltips` the initials are the author's name in short, so they carry the page's
  // mark of a value, as the name beside them does (`page-structure.ts`'s `authorText`, R21).
  const page = usePageWords();
  return (
    <span
      aria-hidden="true"
      className={`grid size-5 shrink-0 place-items-center text-xs font-semibold ${
        actor.kind === "session" ? "rounded-md" : "rounded-full"
      } ${AVATAR_TONES[tone]}`}
      // The tile is a mark of the author, not their words: a 20 px square of one or two
      // letters, which no row wraps (`shared-controls.tooltips.test.tsx`'s `NOT_A_VALUE`).
      data-ask-avatar=""
      {...page?.authorText}
    >
      {text.initials(actor)}
    </span>
  );
}

/** An agent, as the ask body names it (`AgentNames`): `live` draws `AgentName`, `cache` names it
 *  from the registry the cache already holds. A host that hands `marks` gets the cached name
 *  inside the mark of a value (`authored`); `AgentName` marks its own inside `NoTooltips`. The
 *  ask card hands `unnamedAs`, its word for a session with no title (`AgentName`), and a byline
 *  that draws the avatar beside the name hands `markAfterName` (`AskAvatar`). */
export function AskAgent({
  actor,
  agentNames,
  inline,
  markAfterName,
  marks,
  unnamedAs,
}: {
  actor: Actor;
  agentNames: AgentNames;
  inline?: boolean;
  /** Whether a session's state mark follows its name instead of leading it (`AgentName`): a
   *  byline whose avatar already stands at the content edge hands it, so an agent's name and a
   *  person's start on the same column (step 9's review, visual issue a #7). */
  markAfterName?: boolean;
  marks?: TextMarks;
  unnamedAs?: string;
}): ReactNode {
  return agentNames === "live" ? (
    <AgentName actor={actor} inline={inline} markAfterName={markAfterName} unnamedAs={unnamedAs} />
  ) : (
    <CachedAgent actor={actor} marks={marks} unnamedAs={unnamedAs} />
  );
}

function CachedAgent({
  actor,
  marks,
  unnamedAs,
}: {
  actor: Actor;
  marks: TextMarks | undefined;
  unnamedAs: string | undefined;
}): ReactNode {
  // A session nothing names is drawn by the card's word wherever its name comes from - the live
  // registry or the registry the cache already holds - and never by its short address, which
  // names nobody (the design's Part 2, 9.2 row 4, root R22; step 9's review, fix 25).
  return authored(marks, useAgentText().label(actor, unnamedAs));
}

/** The actor sentence of a resolution (`AskResolutionLine`), as the ask body names its agent. */
export function AskResolutionActor({
  agentNames,
  resolution,
}: {
  agentNames: AgentNames;
  resolution: AskResolution;
}): ReactNode {
  return agentNames === "live" ? (
    <AskResolutionLine resolution={resolution} />
  ) : (
    <CachedResolution resolution={resolution} />
  );
}

function CachedResolution({ resolution }: { resolution: AskResolution }): ReactNode {
  const agentText = useAgentText();
  // The sentence alone: the record draws the reason after it itself, as it does after
  // `AskResolutionLine`.
  return askResolutionParts({ ...resolution, reason: "" })
    .map((part) => agentText.part(part))
    .join("");
}
