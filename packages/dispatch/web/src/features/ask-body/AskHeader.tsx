import {
  CardHeader,
  type CardHeaderStatusMessage,
  type CardHeaderWho,
  type PersonValue,
  Time,
} from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { badgeHigh, badgeLow, badgeMed } from "@legion/design/theme/classes";
import { badgeBlocking, surfaceBg } from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useState } from "react";
import { issueQuery } from "../../api/queries";
import type { Ask, AskRead, AskResolution, AskUrgency, IssueDetails } from "../../api/types";
import { issueStatusValue, priorityValue } from "../../components/form-adapters";
import type { AgentNames } from "../conversation/CachedAuthor";
import { askUrgency } from "../inbox/ask-urgency";
import { ReadingViewSlotsContext, StripMark } from "../inbox/reading-view-slots";
import { issuePriority } from "../issue/issue-priority";
import { useAgentPerson, useAgentText } from "../refs/AgentName";
import { askResolutionBadge } from "../refs/actor";
import { buildIssuePath } from "../refs/page-routes";
import { relativeTimeLabel } from "../refs/relative-time";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { useRelativeTimeTick } from "../refs/Timestamp";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskAsker, askerTitle } from "./AskAsker";
import {
  ASK_APPROVAL_WORDS,
  ASK_LINE_WORDS,
  ASK_RECORD_WORDS,
  ASK_SHARED_WORDS,
} from "./ask-body-words";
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

type HeaderContentProps = AskHeaderProps & { readonly issue?: IssueDetails };

const URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: badgeBlocking.text,
  high: badgeHigh.text,
  low: badgeLow.text,
  med: badgeMed.text,
};
const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: "text-danger",
  high: "text-attention",
  low: "text-text-muted",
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
    : `bg-surface ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`;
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
  const issueKey = props.place === "card" && !props.inBlock ? props.ask?.issue_key : undefined;
  return issueKey == null ? (
    <AskHeaderContent {...props} />
  ) : (
    <IssueAskHeader {...props} issueKey={issueKey} />
  );
}

function IssueAskHeader(props: AskHeaderProps & { readonly issueKey: string }): ReactNode {
  // Subscribe to the host page's issue query without initiating an unsolicited fetch from a card header.
  const { data: issue } = useQuery({ ...issueQuery(props.issueKey), enabled: false });
  return <AskHeaderContent {...props} issue={issue} />;
}

function AskHeaderContent(props: HeaderContentProps): ReactNode {
  const { ask, carded = false } = props;
  return ask !== undefined && !carded && (ask.author.kind === "session" || ask.author.id !== "") ? (
    <NamedAskHeader {...props} ask={ask} />
  ) : (
    <DrawnAskHeader {...props} asker={undefined} />
  );
}

function NamedAskHeader(props: HeaderContentProps & { ask: Ask }): ReactNode {
  const live = props.agentNames !== "cache";
  // On the card the asker's name opens its popover (`AskAsker`), and a session's live
  // conversation is the separate link after its attribution.
  const disclosure = props.place === "card" && props.askerPopover !== undefined;
  const person = useAgentPerson(props.ask.author, { disclosure, live, link: live });
  const agentText = useAgentText();
  const asker: PersonValue = {
    ...person,
    // A page mark the drawn name already carries stays alone: a session nothing names is the
    // page's word, and what is said of a person's agent is the page's, never an author's text.
    dataAttributes: {
      ...(person.dataAttributes ?? props.marks?.authorText),
      "data-ask-asker-name": "",
    },
    attribution:
      person.attribution === undefined
        ? undefined
        : {
            ...person.attribution,
            dataAttributes: person.attribution.dataAttributes ?? props.marks?.authorText,
          },
    // On the card and on a block the asker's whole label, a session's with its full id, is the
    // tooltip of its name.
    tooltip:
      props.place === "card" || props.place === "block"
        ? askerTitle(props.ask.author, agentText)
        : person.tooltip,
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
    return {
      word: "Rewriting…",
      role: "status",
      dataAttributes: { "data-ask-rewrite": "rewriting" },
    };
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

/** Who asked, in the header's `who` place: the asker, led by "Asked by" on a decision block's own
 *  header, where the byline draws no avatar before its words, and followed by "· Asked" on a
 *  record, whose time says when; where no author is recorded, the word that stands for one,
 *  "asked" on the card and "Asked" on a block and a record. */
function askWho(
  place: AskHeaderPlace,
  asker: PersonValue | undefined,
  marks: TextMarks | undefined
): CardHeaderWho {
  if (asker === undefined)
    return {
      words: place === "card" ? ASK_LINE_WORDS.asked : ASK_RECORD_WORDS.asked,
      dataAttributes: marks?.pageChrome,
    };
  if (place === "block")
    return { author: asker, beforeAuthor: `${ASK_LINE_WORDS.asked_by} `, avatar: false };
  if (place === "card") return { author: asker };
  return { author: asker, afterAuthor: `\u00a0·\u00a0${ASK_RECORD_WORDS.asked}` };
}

/** Groups, in order: the foundation's seven header places, with Copy in `actions`. On the card the
 * asker's name in `who` is the trigger of the asker's popover (`AskAsker`), whose root holds the
 * header. Records put their anchor and content before that header; open asks put their question
 * after it. The fixed status subplaces reserve rewrite room before a rewrite starts. */
function DrawnAskHeader({
  ask,
  asker,
  askerPopover,
  block,
  carded = false,
  children,
  inBlock = false,
  issue,
  kindWords = false,
  marks,
  owner,
  palette = "main",
  place,
  recordLine,
  rewriteBadge,
}: HeaderContentProps & { asker: PersonValue | undefined }): ReactNode {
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
  const priority = issue === undefined ? undefined : issuePriority(issue);
  const showUrgency =
    !block?.malformed && (issue !== undefined || block !== undefined || (kindWords && urgent));
  const header = (
    <div data-quote-skip="">
      <CardHeader
        issue={
          issue !== undefined
            ? {
                kind: "issue",
                issueKey: issue.key,
                title: issue.title,
                status: issueStatusValue(issue.status),
                href: buildIssuePath({ kind: "issue", key: issue.key }),
              }
            : place === "block"
              ? { kind: "item", title: "Decision", dataAttributes: marks?.pageChrome }
              : kindWords && ask?.kind === "approval"
                ? {
                    kind: "item",
                    title: ASK_APPROVAL_WORDS.requested,
                    dataAttributes: marks?.pageChrome,
                  }
                : undefined
        }
        urgency={
          showUrgency
            ? {
                ...priorityValue(priority?.level, priority?.from ?? undefined, urgency),
                urgencyDataAttributes:
                  place === "block" && urgency !== undefined
                    ? { "data-dispatch-ask-pill": urgency, ...marks?.pageChrome }
                    : marks?.pageChrome,
              }
            : undefined
        }
        kind={
          place === "card" && !inBlock
            ? {
                kind: ask?.kind === "approval" ? "approval" : "question",
                word:
                  issue !== undefined && kindWords && ask?.kind === "approval"
                    ? `${ASK_APPROVAL_WORDS.requested} ${ASK_LINE_WORDS.kind}`
                    : ASK_LINE_WORDS.kind,
                dataAttributes: marks?.pageChrome,
              }
            : undefined
        }
        who={provenance ? askWho(place, asker, marks) : undefined}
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
        actions={
          route === undefined
            ? undefined
            : [
                {
                  kind: "copy",
                  id: "copy-reference",
                  value: buildDispatchReference(route),
                  what: "reference",
                  copiedMark: true,
                  failureIn,
                  dataAttributes: { "data-copy-ref": "" },
                },
              ]
        }
      />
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
      {asker?.disclosure === undefined || ask === undefined || askerPopover === undefined ? (
        header
      ) : (
        <AskAsker ask={ask} {...askerPopover}>
          {header}
        </AskAsker>
      )}
      {record ? null : children}
    </div>
  );
}
