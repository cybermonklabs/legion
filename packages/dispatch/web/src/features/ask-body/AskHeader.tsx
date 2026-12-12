import { CardHeader, type CardHeaderStatusMessage, type PersonValue, Time } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { badgeHigh, badgeLow, badgeMed } from "@legion/design/theme/classes";
import { badgeBlocking, surfaceBg } from "@legion/design/theme/shell-classes";
import { type ReactNode, useContext, useState } from "react";
import type { Ask, AskRead, AskResolution, AskUrgency } from "../../api/types";
import { priorityValue } from "../../components/form-adapters";
import { pageFailedText, pagePaperBg, pageStateText } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { askUrgency } from "../inbox/ask-urgency";
import { ReadingViewSlotsContext, StripMark } from "../inbox/reading-view-slots";
import { useAgentPerson } from "../refs/AgentName";
import { askResolutionBadge } from "../refs/actor";
import { CopyRefButton } from "../refs/CopyRefButton";
import { relativeTimeLabel } from "../refs/relative-time";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { useRelativeTimeTick } from "../refs/Timestamp";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskAsker } from "./AskAsker";
import { ASK_APPROVAL_WORDS, ASK_LINE_WORDS, ASK_SHARED_WORDS } from "./ask-body-words";
import type { AskPalette, TextMarks } from "./ask-text";
import type { AskRewrite } from "./useAskRewrite";

/** The same typed header is drawn on the open card, its records and a decision block. */
export type AskHeaderPlace = "answered" | "block" | "card" | "resolved";

/** Fields available even when a saved or copied decision block has no indexed ask. */
export interface AskHeaderBlock {
  readonly malformed: boolean;
  readonly state: string;
  readonly urgency: AskUrgency;
}

export interface AskHeaderProps {
  agentNames?: AgentNames;
  ask?: Ask;
  askerPopover?: {
    readonly open: boolean;
    readonly onOpenChange: (open: boolean) => void;
    readonly thread: AskRead | undefined;
  };
  block?: AskHeaderBlock;
  carded?: boolean;
  children?: ReactNode;
  inBlock?: boolean;
  kindWords?: boolean;
  marks?: TextMarks;
  owner?: DocumentOwner;
  palette?: AskPalette;
  place: AskHeaderPlace;
  recordLine?: { readonly text: string; readonly at?: string };
  rewriteBadge?: AskRewrite["badge"];
}

const URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: badgeBlocking.text,
  high: badgeHigh.text,
  low: badgeLow.text,
  med: badgeMed.text,
};
const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageStateText.waiting,
  low: pageQuietText,
  med: "text-accent",
};

function hasUrgencyNotch(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  return !inBlock && (ask.urgency === "blocking" || ask.urgency === "high");
}

/** A reading-view strip owns its urgency mark instead of leaving room above the frame. */
export function useNotchRoom(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  return hasUrgencyNotch(ask, inBlock) && !inReadingView;
}

export function AskUrgencyNotch({
  ask,
  inBlock,
}: {
  ask: Pick<Ask, "urgency">;
  inBlock: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const dense = useContext(ReadingViewSlotsContext) !== null;
  if (!hasUrgencyNotch(ask, inBlock)) return null;
  const urgency = askUrgency(ask.urgency);
  const tone = tooltips
    ? `${surfaceBg} ${URGENCY_NOTCH_TEXT[urgency]}`
    : `${pagePaperBg} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`;
  const notch = (
    <span
      aria-hidden="true"
      className={`${dense ? "" : "absolute -top-2 left-3 "}rounded-control px-2 type-meta font-semibold tracking-wide uppercase ${tone}`}
      data-ask-urgency-notch=""
    >
      {ASK_SHARED_WORDS.urgency[urgency].toUpperCase()}
    </span>
  );
  return dense ? <StripMark>{notch}</StripMark> : notch;
}

/** A block without an asker needs no query provider or agent-registry subscription. */
export function AskHeader(props: AskHeaderProps): ReactNode {
  const { ask, carded = false } = props;
  return ask !== undefined && !carded && (ask.author.kind === "session" || ask.author.id !== "") ? (
    <NamedAskHeader {...props} ask={ask} />
  ) : (
    <DrawnAskHeader {...props} asker={undefined} />
  );
}

function NamedAskHeader(props: AskHeaderProps & { ask: Ask }): ReactNode {
  const live = props.agentNames !== "cache";
  const person = useAgentPerson(props.ask.author, { live, link: live });
  const asker: PersonValue = {
    ...person,
    dataAttributes: {
      ...person.dataAttributes,
      "data-ask-asker-name": "",
      ...props.marks?.authorText,
    },
    attribution:
      person.attribution === undefined
        ? undefined
        : {
            ...person.attribution,
            dataAttributes: { ...person.attribution.dataAttributes, ...props.marks?.authorText },
          },
  };
  return <DrawnAskHeader {...props} asker={asker} />;
}

/** State words stay independent of which surface holds the ask. */
export function askStateLabel(state: string, resolution: AskResolution | undefined): string {
  switch (state) {
    case "open":
      return ASK_LINE_WORDS.state.open;
    case "answered":
      return ASK_LINE_WORDS.state.answered;
    case "resolved":
      return resolution === undefined
        ? ASK_LINE_WORDS.state.resolved
        : askResolutionBadge(resolution);
    default:
      return ASK_LINE_WORDS.state.closed;
  }
}

/** Actionable wording states occupy the foundation's fixed wording subplace. */
function rewriteMessage(
  badge: AskHeaderProps["rewriteBadge"]
): CardHeaderStatusMessage | undefined {
  if (badge === undefined) return undefined;
  if (badge.running || badge.rewrite?.state === "rewriting") {
    return { word: "Rewriting…", dataAttributes: { "data-ask-rewrite": "rewriting" } };
  }
  if (badge.rewrite?.state === "failed") {
    const reason = badge.rewrite.reason ?? "Dispatch did not apply the rewrite.";
    return {
      word: "",
      action: {
        kind: "button",
        id: "rewrite-failed",
        label: "Rewrite failed",
        tooltip: badge.onRetry === undefined ? reason : `${reason} Try again (r)`,
        dataAttributes: { "data-ask-rewrite": "failed" },
        onPress: () => badge.onRetry?.(),
      },
    };
  }
  if (badge.rewrite?.state !== "rewritten") return undefined;
  const hint = badge.toggleKey === undefined ? "" : ` (${badge.toggleKey})`;
  return {
    word: "",
    action: {
      kind: "button",
      id: "rewrite-wording",
      label: badge.showingOriginal ? "Original" : "Rewritten",
      pressed: badge.showingOriginal,
      tooltip: badge.showingOriginal
        ? `Show the rewrite${hint}`
        : `Show the original wording${hint}`,
      dataAttributes: { "data-ask-rewrite": badge.showingOriginal ? "original" : "rewritten" },
      onPress: badge.onToggle,
    },
  };
}

/** Groups, in order: the foundation's seven header places, then copy and asker controls.
 * Records put their anchor and content before that header; open asks put their question after it.
 * The fixed status subplaces reserve rewrite room before a rewrite starts. */
function DrawnAskHeader({
  ask,
  asker,
  askerPopover,
  block,
  carded = false,
  children,
  inBlock = false,
  kindWords = false,
  marks,
  owner,
  palette = "main",
  place,
  recordLine,
  rewriteBadge,
}: AskHeaderProps & { asker: PersonValue | undefined }): ReactNode {
  useRelativeTimeTick(ask !== undefined && !carded);
  const [failureIn, setFailureIn] = useState<HTMLDivElement | null>(null);
  const provenance = ask !== undefined && !carded;
  const route = provenance ? itemRoute("ask", ask, owner) : undefined;
  const urgency = block?.urgency ?? ask?.urgency;
  const state = block?.state ?? ask?.state;
  const resolution = block === undefined ? ask?.resolution : undefined;
  const stateShown = state !== undefined && !carded && !block?.malformed;
  const at = ask === undefined ? undefined : new Date(ask.created_at);
  const wording = rewriteMessage(rewriteBadge);
  const record = place === "answered" || place === "resolved";
  const urgent = urgency === "blocking" || urgency === "high";
  const showUrgency = !block?.malformed && (block !== undefined || (kindWords && urgent));
  const header = (
    <div data-quote-skip="">
      <CardHeader
        issue={
          place === "block"
            ? { kind: "item", title: "Decision" }
            : kindWords && ask?.kind === "approval"
              ? { kind: "item", title: ASK_APPROVAL_WORDS.requested }
              : undefined
        }
        urgency={
          showUrgency
            ? {
                ...priorityValue(null, undefined, urgency),
                urgencyDataAttributes:
                  place === "block" && urgency !== undefined
                    ? { "data-dispatch-ask-pill": urgency }
                    : undefined,
              }
            : undefined
        }
        kind={
          place === "card" && !inBlock ? { kind: "question", word: ASK_LINE_WORDS.kind } : undefined
        }
        who={asker === undefined ? undefined : { author: asker }}
        time={
          provenance && ask !== undefined && at !== undefined
            ? {
                relative: relativeTimeLabel(at, Date.now()) ?? ask.created_at,
                compact: place === "card" ? relativeTimeLabel(at, Date.now(), "short") : undefined,
                full: at.toLocaleString(),
                dateTime: ask.created_at,
              }
            : undefined
        }
        status={{
          record: block?.malformed
            ? { word: ASK_LINE_WORDS.malformed, tone: "danger" }
            : stateShown
              ? {
                  word: askStateLabel(state, resolution),
                  testId:
                    state === "resolved" && resolution !== undefined
                      ? "ask-resolution-badge"
                      : undefined,
                  dataAttributes: { "data-ask-state-label": "", ...marks?.pageChrome },
                }
              : undefined,
          wording,
        }}
      />
      {wording?.word === "Rewriting…" ? (
        <span className="sr-only" role="status">
          Rewriting…
        </span>
      ) : null}
      <div className="flex flex-wrap items-center gap-2" data-quote-skip="">
        {ask === undefined || askerPopover === undefined ? null : (
          <AskAsker ask={ask} {...askerPopover}>
            <span className="sr-only">{`Details for ${asker?.name ?? ASK_LINE_WORDS.asked}`}</span>
          </AskAsker>
        )}
        {route === undefined ? null : (
          <CopyRefButton copiedMark failureIn={failureIn} route={route} />
        )}
      </div>
      {route === undefined ? null : (
        <div
          className="type-meta whitespace-normal break-words empty:hidden"
          data-ask-copy-failure=""
          ref={setFailureIn}
        />
      )}
      {recordLine === undefined ? null : (
        <p className="type-meta text-text-muted" data-dispatch-ask-answered="">
          <span>{recordLine.text}</span>
          {recordLine.at === undefined ? null : (
            <>
              {" · "}
              <Time
                value={{
                  relative: relativeTimeLabel(new Date(recordLine.at), Date.now()) ?? recordLine.at,
                  full: new Date(recordLine.at).toLocaleString(),
                  dateTime: recordLine.at,
                }}
              />
            </>
          )}
        </p>
      )}
    </div>
  );
  return (
    <div
      className="min-w-0"
      data-ask-header=""
      data-ask-urgency={urgency}
      data-ask-state={state}
      data-ask-asker={
        asker === undefined ? undefined : `${asker.name ?? ""}${asker.attribution?.text ?? ""}`
      }
      data-ask-at={provenance ? ask.created_at : undefined}
      data-ask-copy={route === undefined ? undefined : buildDispatchReference(route)}
    >
      {record && ask !== undefined ? (
        <>
          <AskUrgencyNotch ask={ask} inBlock={inBlock} />
          <AskAnchorHeader
            ask={ask}
            inBlock={inBlock}
            palette={palette}
            tone={place === "answered" ? "success" : "surface"}
          />
        </>
      ) : null}
      {record ? children : null}
      {header}
      {record ? null : children}
    </div>
  );
}
