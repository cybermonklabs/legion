import type { ReactNode } from "react";

import type { Actor, Ask } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { useTooltips } from "../../components/tooltips";
import {
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { askWaitingOnPerson } from "../inbox/list-row";
import type { AskHandOnWrite } from "../inbox/useAskHandOn";
import { HandOnOutcome } from "./AskHandOn";
import { AskAgent } from "./ask-agent";
import { ASK_HAND_ON_WORDS, ASK_LINE_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";

const ON_PAGE = {
  muted: pageMutedText,
  quiet: pageQuietText,
} as const;

export function AskTurnLine({
  agentNames,
  ask,
  handOn,
  marks,
  quiet = false,
  turnHolder,
  viewer,
}: {
  agentNames: AgentNames;
  ask: Ask;
  handOn: AskHandOnWrite;
  marks?: TextMarks;
  quiet?: boolean;
  turnHolder: "you" | Actor | null;
  viewer: string | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const waitingOnPerson = askWaitingOnPerson(ask) ?? "";
  const turnLabel: ReactNode =
    turnHolder === null ? null : handOn.pending ? (
      ASK_HAND_ON_WORDS.handing_on
    ) : turnHolder !== "you" ? (
      <>
        {`${ASK_LINE_WORDS.waiting_on} `}
        <AskAgent actor={turnHolder} agentNames={agentNames} inline marks={marks} />
      </>
    ) : waitingOnPerson === "" || waitingOnPerson === viewer ? null : (
      <>
        {`${ASK_LINE_WORDS.waiting_on} `}
        {authored(marks, waitingOnPerson)}
      </>
    );
  const handedOnBy = ask.state === "open" ? (ask.asked_of_by ?? "") : "";
  const handedOnAt = ask.asked_of_at ?? "";
  const handedOn = handedOnBy !== "" && handedOnAt !== "" && !handOn.pending;
  return (
    <>
      {}
      {quiet || (turnLabel === null && !handedOn) ? null : (
        <p
          // biome-ignore lint/plugin/literal-style: header without a reviewed design keeps its spacing (INFRA-8370 R3)
          className={`mt-1.5 flex min-w-0 items-center gap-x-1.5 text-xs ${tooltips ? `whitespace-nowrap ${textMutedOnSurface}` : `flex-wrap ${ON_PAGE.quiet}`}`}
        >
          {turnLabel === null ? null : (
            <span
              className={`${tooltips ? (turnHolder === "you" ? "max-w-full shrink-0 whitespace-normal [overflow-wrap:anywhere]" : "min-w-0 truncate") : "min-w-0 [overflow-wrap:anywhere]"} font-semibold ${tooltips ? textSecondaryOnSurface : ON_PAGE.muted}`}
              data-testid={`turn-${ask.id}`}
              {...marks?.pageChrome}
            >
              {turnLabel}
              {handedOn ? "," : null}
            </span>
          )}
          {handedOn ? (
            <span
              className={tooltips ? "shrink-0" : "min-w-0 max-w-full [overflow-wrap:anywhere]"}
              data-ask-handed-on=""
              {...marks?.pageChrome}
            >
              {`${ASK_HAND_ON_WORDS.handed_on_by} `}
              {authored(marks, handedOnBy)} <Timestamp at={handedOnAt} />
            </span>
          ) : null}
        </p>
      )}
      <HandOnOutcome
        // biome-ignore lint/plugin/literal-style: header without a reviewed design keeps its spacing (INFRA-8370 R3)
        className="mt-1.5"
        marks={marks}
        write={handOn}
      />
    </>
  );
}
