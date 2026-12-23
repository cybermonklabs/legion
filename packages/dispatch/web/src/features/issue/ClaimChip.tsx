import type { ClaimHolderLiveness, ClaimHolding } from "@legion/contracts";
import { claimHolds, claimTakeableAt, claimTakeableNow } from "@legion/contracts/claim-holds";
import type { ReactNode } from "react";

import { AGENT_LIST_REFILLING } from "../../api/client";
import type { IssueClaim } from "../../api/types";
import { pillClassName, usePillWrapped } from "../../components/Pill";
import { TruncatedText } from "../../components/TruncatedText";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { pageInkText } from "../../theme/shell-classes";
import { AgentName, useAgentText } from "../refs/AgentName";
import { type AgentRegistry, useAgentRegistry } from "../refs/agent-registry";
import { exactTimeLabel, Timestamp } from "../refs/Timestamp";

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

/**
 * The heartbeat an unresponsive holder was last seen at, as an RFC3339 stamp, or null when
 * nothing dates it: the issue read's own `last_seen` where it gave one, else the registry row's,
 * the order `claimTakeableAt` resolves the moment the claim comes free in.
 */
function holderLastSeen(
  liveness: ClaimHolderLiveness,
  lastSeen: number | undefined
): string | null {
  if (liveness.last_seen != null) {
    return liveness.last_seen;
  }
  return lastSeen === undefined ? null : new Date(lastSeen).toISOString();
}

// The authorized issue listing can confirm a holder is gone. Without it, only a
// visible unresponsive holder whose grace period has passed is takeable.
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

/**
 * "Claimed by <holder> · <age>" wherever an issue is shown: the issue header's state row, a
 * List row, a Board card. The holder is drawn by `AgentName`, as every agent is: its current
 * registry title, else the title stamped on the claim, else `session:<8>…`, with its running
 * state and a link to its live conversation. The age keeps itself current through the shared
 * `Timestamp` tick, and the whole label with the absolute time is in the `title`, which also
 * says what a claim is: the chip sits among status, priority and assignee, and nothing else on
 * the page defines it. An unclaimed issue renders nothing at all, so a board of unclaimed work
 * stays quiet.
 *
 * The issue read can confirm a holder is gone. The registry alone cannot: a filtered list can
 * omit a running holder. An unresponsive holder keeps the claim until its grace period ends.
 * The chip shows the time from the issue read or derives it from the listed holder's heartbeat.
 *
 * Its groups, in this order: Holder ("Claimed by" and the holder) and Since (the age, then what
 * the liveness adds: not running, unresponsive). A session title can be any length, and no name
 * may widen the page: the chip caps itself at the row's width, and where Holder and Since do not
 * fit on one line, Since moves to the next line whole - a board card, a table's cell - and the
 * chip's corners follow (`usePillWrapped`). Holder stays on one line, where only the holder's
 * name ellipsizes, inside `TruncatedText`; the chip's own `title`, which opens with "Claimed by"
 * and the whole name, shows over it too. "Claimed by", the age and "not running" are never cut,
 * because a chip reading "Claimed…" would say nothing; a part of Since wider than the chip alone
 * wraps inside itself. The name is an inline link, so it keeps the chip's line box at a phone
 * width.
 *
 * Inside `NoTooltips` (`components/tooltips.tsx`, the new issue page) the chip carries no
 * `title`, so everything a reader there acts on is drawn instead, in that page's words with
 * their marks: both instants after their ages (`Timestamp`'s `exact`), the moment the issue
 * comes free as "free for another agent from" and the date and time, and "· running state
 * unknown" if neither read can establish the holder's state. The holder's name wraps rather
 * than ellipsizes. There `author` names the holder as the page names an author (`AgentName`'s
 * `author`), and `inRow` draws the claim as the value of a row of Details, which draws the
 * label: one sentence in the ink, its parts divided by spaces, that wraps between words and cuts
 * no word, not a pill. Outside it, neither changes anything.
 *
 * `wraps` draws the pill in that page's shape and in this page's colours: no part is cut, the
 * holder's name wraps rather than ellipsizes, and the chip takes as many lines as its column's
 * width needs. A table that wraps its titles draws its claims so (`IssuesTable`'s
 * `wrapTitles`): the priorities page's fault lists and a priority's work table, where a
 * session's name runs as long as its writer made it and no column could hold every one on a
 * line. Every chip that is a pill, on one line, has the full radius, and on more than one 8 px
 * corners, read off the drawn chip (`usePillWrapped`), so its fill holds its words.
 */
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
  const inDetails = page !== null && inRow;
  // Inside `NoTooltips`, and where the host asks it to (`wraps`), nothing of the claim stops its
  // line from wrapping, in a row of Details and in the pill alike, and the holder's name wraps:
  // each part may shrink, and a long part breaks inside itself only where no break between words
  // is left, since the holder's name and the instants are values, which wrap there. Elsewhere
  // Holder holds its line and the holder's name ellipsizes, and the parts of Since move to the
  // next line whole, as Since does.
  const wrapping = page !== null || wraps;
  const part = "min-w-0 [overflow-wrap:anywhere]";
  // The groups' own boxes where Holder holds its line; elsewhere each part is the pill's own
  // item, or a word of the sentence in a row of Details, with no box between.
  const holderGroup = wrapping
    ? undefined
    : "inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap";
  const sinceGroup = wrapping
    ? undefined
    : "inline-flex min-w-0 max-w-full flex-wrap items-center gap-1";
  // Whether the pill takes more than one line, which its corners follow.
  const pill = usePillWrapped(claim !== null && !inDetails);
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
  // One moment decides the tone and the wording, and it is the server's: at it the take is still
  // refused, after it granted, which is why `claimTakeableNow` compares strictly.
  const takeable = lapsed || (unresponsive && claimTakeableNow(heard, lastSeen));
  const unchecked =
    holding === "unknown" && (registry.known || registry.isError || liveness?.holder_state != null);
  // What the chip's tooltip says, built only where a tooltip is drawn.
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
  // In a row of Details the parts are the words of one sentence, so a space stands between each
  // two of them where the pill's gap stands, and a line breaks there as between any two words.
  // The pill draws none, as on `main`.
  const space = inDetails ? " " : null;
  return (
    <span
      className={
        inDetails
          ? // A block of text, not a flex box, so a part that does not fit breaks across lines as
            // a sentence does rather than moving whole to a line of its own. Below 1280 px the
            // holder's name, an inline link, takes 6 px of padding above and below for a finger
            // (`styles.css`'s `.dispatch-inline-link`), which moves no line: the 28 px line keeps
            // that padded box off the letters of the lines above and below it, which text-sm's
            // own 20 px line would let it reach into. From 1280 px the link has no padding, and
            // the line is text-sm's own.
            `block min-w-0 max-w-full text-sm leading-7 [overflow-wrap:anywhere] xl:leading-5 ${pageInkText}`
          : // Every pill is in the shape that wraps (`pillClassName`'s `wraps`), so Since can move
            // under Holder; inside `NoTooltips` its tone is the new issue page's (`onPage`).
            `${pillClassName(takeable ? "label" : "selected-label", page !== null, true, pill.wrapped)} min-w-0 max-w-full gap-1`
      }
      data-testid="issue-claim"
      ref={pill.ref}
      title={tooltips ? claimTitle() : undefined}
    >
      <ChipGroup box={holderGroup}>
        {inDetails ? null : (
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
        {space}
        <span aria-hidden="true" className={part} {...page?.pageChrome}>
          ·
        </span>
        {space}
        <Timestamp at={claim.at} className={part} exact />
        {lapsed ? (
          <>
            {space}
            <span aria-hidden="true" className={part} {...page?.pageChrome}>
              ·
            </span>
            {space}
            <span className={part} data-testid="issue-claim-lapsed" {...page?.pageChrome}>
              {page?.CONTROL_LABELS.not_running ?? "not running"}
            </span>
          </>
        ) : null}
        {unresponsive ? (
          <>
            {space}
            <span aria-hidden="true" className={part} {...page?.pageChrome}>
              ·
            </span>
            {space}
            <span className={part} data-testid="issue-claim-unresponsive" {...page?.pageChrome}>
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
                      {/* The moment itself, and no relative age: the words before it end in
                        "from", and a `Timestamp` would finish the sentence with "in 3 minutes"
                        or, inside the last minute of the wait, with "just now" - which reads as
                        free while the server still refuses the take. */}
                      <time className={part} dateTime={takeableAt} {...page.authorText}>
                        {exactTimeLabel(new Date(takeableAt))}
                      </time>
                    </>
                  )}
                </span>
              )}
            </span>
          </>
        ) : null}
        {/* Where a tooltip carries it, the title's `uncheckedNote` says it; inside `NoTooltips` the
          chip says it, because a claim nobody could judge is not a held one and a reader on a
          phone or on the keyboard has no other way to that. */}
        {unchecked && page !== null ? (
          <>
            {space}
            <span aria-hidden="true" className={part} {...page.pageChrome}>
              ·
            </span>
            {space}
            <span className={part} data-testid="issue-claim-unchecked" {...page.pageChrome}>
              {page.CONTROL_LABELS.unchecked}
            </span>
          </>
        ) : null}
      </ChipGroup>
    </span>
  );
}

/** One of `ClaimChip`'s groups, Holder or Since: a box of its own where it has one (`box`), else
 *  its parts alone. */
function ChipGroup({ box, children }: { box: string | undefined; children: ReactNode }): ReactNode {
  return box === undefined ? children : <span className={box}>{children}</span>;
}
