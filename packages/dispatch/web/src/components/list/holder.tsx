import type { ClaimHolderLiveness, ClaimHolding } from "@legion/contracts";
import { claimHolds, claimTakeableAt, claimTakeableNow } from "@legion/contracts/claim-holds";
import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { IssueClaim } from "../../api/types";
import { AgentName, useAgentText } from "../../features/refs/AgentName";
import { type AgentRegistry, useAgentRegistry } from "../../features/refs/agent-registry";
import { pageInkText } from "../../theme/shell-classes";
import { pillClassName, usePillWrapped } from "../Pill";
import { TruncatedText } from "../TruncatedText";
import { type PageWords, usePageWords, useTooltips } from "../tooltips";
import { exactTimeLabel, Timestamp } from "./age";

type ClaimRegistry = Pick<AgentRegistry, "lastSeen" | "state" | "titles">;

function currentClaimEvidence(
  session: string,
  registry: ClaimRegistry,
  read?: ClaimHolderLiveness | null
): ClaimHolderLiveness {
  // A filtered poll cannot confirm that a missing holder has ended.
  if (read?.holder_state === "gone") return read;
  const state = registry.state(session);
  if (state === "running") return { holder_state: "live" };
  if (state === "unresponsive") {
    const polledAt = registry.lastSeen(session);
    const readAt = read?.last_seen == null ? NaN : Date.parse(read.last_seen);
    if (read?.holder_state === "live" && (polledAt === undefined || readAt > polledAt)) {
      return read;
    }
    if (read?.holder_state === "unresponsive" && (polledAt === undefined || readAt >= polledAt)) {
      return read;
    }
    return { holder_state: "unresponsive" };
  }
  return read?.holder_state == null ? { holder_state: "unknown" } : read;
}

export function claimHoldingFromRead(
  claim: IssueClaim,
  registry: ClaimRegistry,
  liveness: ClaimHolderLiveness | undefined
): ClaimHolding {
  return claimHolds(
    claim,
    registry.titles,
    currentClaimEvidence(claim.actor.id, registry, liveness)
  );
}

function holderLastSeen(
  liveness: ClaimHolderLiveness,
  lastSeen: number | undefined
): string | null {
  if (liveness.last_seen != null) {
    return liveness.last_seen;
  }
  return lastSeen === undefined ? null : new Date(lastSeen).toISOString();
}

export function claimIsTakeable(
  claim: IssueClaim,
  registry: ClaimRegistry,
  now: number = Date.now(),
  liveness?: ClaimHolderLiveness | null
): boolean {
  const heard = currentClaimEvidence(claim.actor.id, registry, liveness);
  const holding = claimHolds(claim, registry.titles, heard);
  return (
    holding === "lapsed" ||
    (holding === "unresponsive" && claimTakeableNow(heard, registry.lastSeen(claim.actor.id), now))
  );
}

export function ClaimChip({
  author = false,
  claim,
  inRow = false,
  liveness,
  wraps = false,
}: {
  author?: boolean;
  claim: IssueClaim | null;
  inRow?: boolean;
  liveness?: ClaimHolderLiveness;
  wraps?: boolean;
}): ReactNode {
  const registry = useAgentRegistry({
    sessions: claim?.actor.kind === "session" ? [claim.actor.id] : [],
  });
  const tooltips = useTooltips();
  const page = usePageWords();
  const text = useAgentText(claim?.actor, inRow, author);
  const wrapping = page !== null || inRow || wraps;
  const holderGroup = wrapping
    ? undefined
    : "inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap";
  const sinceGroup = wrapping
    ? undefined
    : "inline-flex min-w-0 max-w-full flex-wrap items-center gap-1";
  const pill = usePillWrapped(claim !== null && !inRow);
  if (claim === null) {
    return null;
  }
  const heard = currentClaimEvidence(claim.actor.id, registry, liveness);
  const holding = claimHolds(claim, registry.titles, heard);
  const holderState =
    holding === "holds" ? "running" : holding === "lapsed" ? "not-running" : holding;
  const lapsed = holding === "lapsed";
  const unresponsive = holding === "unresponsive";
  const lastSeen = registry.lastSeen(claim.actor.id);
  const heardAt = !unresponsive ? null : holderLastSeen(heard, lastSeen);
  const takeableAt = !unresponsive ? null : claimTakeableAt(heard, lastSeen);
  const takeable = lapsed || (unresponsive && claimTakeableNow(heard, lastSeen));
  const unchecked =
    holding === "unknown" && (registry.known || registry.isError || liveness?.holder_state != null);
  const claimTitle = () => {
    const since = `Claimed by ${text.label(claim.actor)} · since ${new Date(claim.at).toLocaleString()}.`;
    const explains =
      "A claim marks who is implementing this issue, so two agents never take the same work.";
    const lapsedNote = lapsed ? " That session is no longer running, so anyone may claim it." : "";
    const unresponsiveNote = !unresponsive
      ? ""
      : ` That session has missed its heartbeats without ending${
          heardAt === null ? "" : `, last seen ${new Date(heardAt).toLocaleString()}`
        }. ${
          takeableAt === null
            ? "It keeps this issue; another agent may take it once the listener gives it up."
            : takeable
              ? `It kept this issue until ${new Date(takeableAt).toLocaleString()}, so another agent may take it now. It has not ended, and may yet answer.`
              : `It keeps this issue until ${new Date(takeableAt).toLocaleString()}, when another agent may take it.`
        }`;
    let uncheckedNote = "";
    if (unchecked) {
      uncheckedNote = registry.isError
        ? ` Couldn't check whether that session is still running: ${
            registry.refilling ? AGENT_LIST_REFILLING : "Envoy listener unreachable."
          }`
        : " Running state unknown.";
    }
    return `${since} ${explains}${lapsedNote}${unresponsiveNote}${uncheckedNote}`;
  };
  const space = inRow ? "\u00a0" : null;
  return (
    <span
      className={
        inRow
          ? // A block of text, not a flex box, so a part that does not fit breaks across lines as
            `block min-w-0 max-w-full text-sm leading-7 [overflow-wrap:anywhere] xl:leading-5${page === null ? "" : ` ${pageInkText}`}`
          : // Every pill is in the shape that wraps (`pillClassName`'s `wraps`), so Since can move
            `${pillClassName(takeable ? "label" : "selected-label", page !== null, true, pill.wrapped)} min-w-0 max-w-full gap-1`
      }
      data-list-part="holder"
      data-list-form="chip"
      data-testid="issue-claim"
      ref={pill.ref}
      title={tooltips ? claimTitle() : undefined}
    >
      <ChipGroup box={holderGroup}>
        {inRow ? null : (
          <span className="shrink-0" {...page?.pageChrome}>
            {page?.PROPERTY_LABELS.claim ?? "Claimed by"}
          </span>
        )}
        {wrapping ? (
          <AgentName actor={claim.actor} author={author} inline state={holderState} />
        ) : (
          <TruncatedText>
            <AgentName
              actor={claim.actor}
              author={author}
              className="min-w-0 truncate"
              inline
              state={holderState}
            />
          </TruncatedText>
        )}
      </ChipGroup>
      <ChipGroup box={sinceGroup}>
        <SincePart chrome={page?.pageChrome} space={space}>
          <Timestamp at={claim.at} className={PART} exact />
        </SincePart>
        {lapsed ? (
          <SincePart chrome={page?.pageChrome} space={space}>
            <span className={PART} data-testid="issue-claim-lapsed" {...page?.pageChrome}>
              {page?.CONTROL_LABELS.not_running ?? "not running"}
            </span>
          </SincePart>
        ) : null}
        {unresponsive ? (
          <SincePart chrome={page?.pageChrome} space={space}>
            <span className={PART} data-testid="issue-claim-unresponsive" {...page?.pageChrome}>
              {page?.CONTROL_LABELS.unresponsive ?? "unresponsive"}
              {heardAt === null ? null : (
                <span data-testid="issue-claim-unresponsive-since">
                  {` ${page?.CONTROL_LABELS.unresponsive_since ?? "since"} `}
                  <Timestamp at={heardAt} exact />
                </span>
              )}
              {takeableAt === null ? null : (
                <span data-testid="issue-claim-takeable">
                  {takeable ? (
                    `, ${page?.CONTROL_LABELS.takeable_now ?? "takeable now"}`
                  ) : page === null ? (
                    <>
                      , takeable <Timestamp at={takeableAt} />
                    </>
                  ) : (
                    <>
                      {`, ${page.CONTROL_LABELS.takeable} `}
                      {}
                      <time className={PART} dateTime={takeableAt} {...page.authorText}>
                        {exactTimeLabel(new Date(takeableAt))}
                      </time>
                    </>
                  )}
                </span>
              )}
            </span>
          </SincePart>
        ) : null}
        {}
        {unchecked && page !== null ? (
          <SincePart chrome={page.pageChrome} space={space}>
            <span className={PART} data-testid="issue-claim-unchecked" {...page.pageChrome}>
              {page.CONTROL_LABELS.unchecked}
            </span>
          </SincePart>
        ) : null}
      </ChipGroup>
    </span>
  );
}

const PART = "min-w-0 [overflow-wrap:anywhere]";

function ChipGroup({ box, children }: { box: string | undefined; children: ReactNode }): ReactNode {
  return box === undefined ? children : <span className={box}>{children}</span>;
}

export function HolderLine({
  claim,
  words,
}: {
  claim: IssueClaim;
  words: Pick<PageWords, "PROPERTY_LABELS" | "authorText" | "pageChrome">;
}): ReactNode {
  return (
    <span data-list-part="holder" data-list-form="line">
      <span {...words.pageChrome}> · </span>
      <span {...words.pageChrome}>{words.PROPERTY_LABELS.claim}</span>{" "}
      <span data-child-holder="" {...words.authorText}>
        <AgentName actor={claim.actor} author kind="static" />
      </span>
    </span>
  );
}

export function HolderName({
  claim,
  className,
}: {
  claim: Pick<IssueClaim, "actor">;
  className?: string;
}): ReactNode {
  return (
    <span className={className} data-list-part="holder" data-list-form="name">
      <AgentName actor={claim.actor} kind="static" />
    </span>
  );
}

/** A part of Since with the "·" that divides it from what stands before it. In a row whose host
 *  draws the label (`inRow`) the two are words of one sentence, each held to its neighbours by a
 *  space that does not break (`space`), so no line ends with "·" and none starts with "· not
 *  running" (step 9's review, fix 11). The pill draws no space, as on `main`. */
function SincePart({
  children,
  chrome,
  space,
}: {
  children: ReactNode;
  /** The page's mark for words of its own, where a page draws the chip (`pageChrome`). */
  chrome: Readonly<Record<string, string>> | undefined;
  /** The space that does not break, in a row; none in the pill. */
  space: string | null;
}): ReactNode {
  return (
    <>
      {space}
      <span aria-hidden="true" className={PART} {...chrome}>
        ·
      </span>
      {space}
      {children}
    </>
  );
}
