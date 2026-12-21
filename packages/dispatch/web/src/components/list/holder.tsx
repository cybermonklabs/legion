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

/**
 * What the registry says about a claim's holder, as `claimHolds` judges it. The registry lists
 * the unresponsive sessions beside the live ones and marks each row's state, so membership is
 * no longer the whole answer: a holder that has missed its heartbeats without ending still
 * holds the issue (`unresponsive`), and only a session the latest successful read does not list
 * at all has lapsed, which is exactly when the server lets any agent take the issue. A human's
 * claim never lapses - there is no session to end, and only a human releases or forces it.
 *
 * The current test is the whole point. A chip paints the stamped title before the registry
 * answers, so "the registry has not arrived" and "the holder is gone" look identical to a bare
 * lookup; the registry's `unknown` state (no successful read yet, or the latest read failed) is
 * never lapsed, or every claim on the page would read free for a moment, and free for good
 * whenever the listener is unreachable or refilling. So `claimHolds` gets the registry's titles
 * only once a read has landed and the latest one succeeded.
 */
export function claimHolding(
  claim: IssueClaim,
  registry: Pick<AgentRegistry, "state" | "titles">
): ClaimHolding {
  const state = registry.state(claim.actor.id);
  return claimHolds(claim, state === "unknown" ? undefined : registry.titles, {
    holder_state:
      state === "unresponsive" ? "unresponsive" : state === "not-running" ? "gone" : null,
  });
}

/**
 * The same judgement made against an issue read: the read's own verdict on the holder where it
 * gave one, and the live registry otherwise. One function, so the chip on the issue and the
 * bar's offer of that issue's agent never disagree about who is on it.
 */
export function claimHoldingFromRead(
  claim: IssueClaim,
  registry: Pick<AgentRegistry, "state" | "titles">,
  liveness: ClaimHolderLiveness | undefined
): ClaimHolding {
  return liveness?.holder_state == null
    ? claimHolding(claim, registry)
    : claimHolds(claim, registry.titles, liveness);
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

/**
 * Whether another agent may take this claim now, the question the Unclaimed filter asks and the
 * chip's tone answers. It is the server's own rule (`claimBlockedBy` in
 * `internal/dispatch/api/issue_claim.go`): a holder the latest successful read does not list has
 * gone, so the claim is free; one that has only missed its heartbeats keeps the issue until
 * `claimTakeableAt` - its last registration plus the shared grace - which the server refuses a
 * take until, and grants one after, the strict comparison `claimTakeableNow` makes for both
 * callers of this rule. An unresponsive holder whose last registration nothing dates keeps the
 * claim, because the server refuses that take too.
 *
 * Takeable is not gone. Such a holder still reads "unresponsive" on the chip, still holds its
 * roles, and is still delivered to; this says only that a second agent asking for the issue now
 * would be given it, so the filter that lists pickable work must list it.
 */
export function claimIsTakeable(
  claim: IssueClaim,
  registry: Pick<AgentRegistry, "lastSeen" | "state" | "titles">,
  now: number = Date.now()
): boolean {
  const holding = claimHolding(claim, registry);
  if (holding !== "unresponsive") {
    return holding === "lapsed";
  }
  return claimTakeableNow({ holder_state: "unresponsive" }, registry.lastSeen(claim.actor.id), now);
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
 * A holder the registry no longer lists reads "· not running" in the muted tone, beside its
 * name's own not-running mark, because that claim is free for the taking and a chip that looked
 * held would hide pickable work — the same judgement the Unclaimed filter makes through
 * `claimIsTakeable`. A holder that has only missed its heartbeats reads "· unresponsive since
 * <heartbeat>", the state and the moment R5 asks the chip for, and keeps the held tone while
 * the server would still refuse a take: the chip also names the moment the issue comes free
 * (`liveness`, the issue read's own `takeable_at`), so a reader waiting on it knows how long.
 * Past that moment the chip reads "· takeable now" and wears the free tone, because the server
 * now grants that take and a held-looking chip would hide the issue again — the holder is still
 * drawn as unresponsive, since it has not ended and may yet come back. Without a `liveness` - a
 * List row, a Board card, whose rows carry no such read - the state and the heartbeat are the
 * registry's and the takeable moment is that heartbeat plus the shared grace, the same sum the
 * server uses. The judgement is remade on each render, so it follows the registry poll and the
 * issue read rather than a timer of the chip's own.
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
 * unknown" where the registry could not be read at all, which is a claim nobody has judged
 * rather than a held one. There no part is cut: the holder's name wraps rather than ellipsizes,
 * in the pill too. There `author` names the holder as that page names an author (`AgentName`'s
 * `author`); outside it `author` changes nothing.
 *
 * `inRow` draws the claim as the value of a row whose host draws the label, on either issue page
 * (the sidebar's "Claimed by", `IssueSidebarGroups`): one sentence, its parts divided by spaces
 * that do not break around their "·", which wraps between words and cuts no word, not a pill
 * that says "Claimed by" after the row's own label and cuts the holder inside its issue key
 * (step 9's review, fix 11). The sentence takes the new issue page's ink where that page draws
 * it, and the ink of the box it stands in anywhere else.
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
  // A host that draws the label itself (`inRow`) gets the claim as that row's value on either
  // issue page: the sidebar's own "Claimed by" row is today's page's too (`IssueSidebarGroups`),
  // where a pill inside it read "Claimed by" after the row's label and cut the holder at
  // "Legion architect · l…", inside the issue key (step 9's review, fix 11; c-fixes row 25).
  // Inside `NoTooltips`, in a row that draws the label, and where the host asks it to (`wraps`),
  // nothing of the claim stops its line from wrapping, in a row of Details and in the pill
  // alike, and the holder's name wraps: each part may shrink, and a long part breaks inside
  // itself only where no break between words is left, since the holder's name and the instants
  // are values, which wrap there. Elsewhere Holder holds its line and the holder's name
  // ellipsizes, and the parts of Since move to the next line whole, as Since does.
  const wrapping = page !== null || inRow || wraps;
  // The groups' own boxes where Holder holds its line; elsewhere each part is the pill's own
  // item, or a word of the sentence in a row of Details, with no box between.
  const holderGroup = wrapping
    ? undefined
    : "inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap";
  const sinceGroup = wrapping
    ? undefined
    : "inline-flex min-w-0 max-w-full flex-wrap items-center gap-1";
  // Whether the pill takes more than one line, which its corners follow.
  const pill = usePillWrapped(claim !== null && !inRow);
  if (claim === null) {
    return null;
  }
  // The issue read judged the holder against its own record; a row without one is judged by the
  // registry, which lists every session the listener still holds, live or unresponsive, and
  // whose heartbeat then dates the wait.
  const read: ClaimHolderLiveness = liveness?.holder_state == null ? {} : liveness;
  const judged = read.holder_state == null;
  const holding = claimHoldingFromRead(claim, registry, liveness);
  const lapsed = holding === "lapsed";
  const unresponsive = holding === "unresponsive";
  const lastSeen = registry.lastSeen(claim.actor.id);
  const heard: ClaimHolderLiveness = judged ? { holder_state: "unresponsive" } : read;
  const heardAt = !unresponsive ? null : holderLastSeen(heard, lastSeen);
  const takeableAt = !unresponsive ? null : claimTakeableAt(heard, lastSeen);
  // One moment decides the tone and the wording, and it is the server's: at it the take is still
  // refused, after it granted, which is why `claimTakeableNow` compares strictly.
  const takeable = lapsed || (unresponsive && claimTakeableNow(heard, lastSeen));
  // A session claim the registry could not judge says so, rather than pass for a held one.
  const unchecked = claim.actor.kind === "session" && registry.isError;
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
    const uncheckedNote = unchecked
      ? ` Couldn't check whether that session is still running: ${
          registry.refilling ? AGENT_LIST_REFILLING : "Envoy listener unreachable."
        }`
      : "";
    return `${since} ${explains}${lapsedNote}${unresponsiveNote}${uncheckedNote}`;
  };
  // In a row of Details the parts are the words of one sentence, so a space stands between each
  // two of them where the pill's gap stands. The space is the one that does not break: each
  // "·" keeps the words on both sides of it, so no line of the row ends with "·" and none
  // starts with "· not running" (step 9's review, fix 11; the design's 22.9 fault 10). A line
  // still breaks between the words inside a part, which is where a value too wide for the
  // column gives way. The pill draws no space, as on `main`.
  const space = inRow ? "\u00a0" : null;
  return (
    <span
      className={
        inRow
          ? // A block of text, not a flex box, so a part that does not fit breaks across lines as
            // a sentence does rather than moving whole to a line of its own. Below 1280 px the
            // holder's name, an inline link, takes 6 px of padding above and below for a finger
            // (`styles.css`'s `.dispatch-inline-link`), which moves no line: the 28 px line keeps
            // that padded box off the letters of the lines above and below it, which text-sm's
            // own 20 px line would let it reach into. From 1280 px the link has no padding, and
            // the line is text-sm's own.
            `block min-w-0 max-w-full text-sm leading-7 [overflow-wrap:anywhere] xl:leading-5${page === null ? "" : ` ${pageInkText}`}`
          : // Every pill is in the shape that wraps (`pillClassName`'s `wraps`), so Since can move
            // under Holder; inside `NoTooltips` its tone is the new issue page's (`onPage`).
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
          <AgentName actor={claim.actor} author={author} inline />
        ) : (
          <TruncatedText>
            <AgentName actor={claim.actor} author={author} className="min-w-0 truncate" inline />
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
                      {/* The moment itself, and no relative age: the words before it end in
                        "from", and a `Timestamp` would finish the sentence with "in 3 minutes"
                        or, inside the last minute of the wait, with "just now" - which reads as
                        free while the server still refuses the take. */}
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
        {/* Where a tooltip carries it, the title's `uncheckedNote` says it; inside `NoTooltips` the
          chip says it, because a claim nobody could judge is not a held one and a reader on a
          phone or on the keyboard has no other way to that. */}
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

/** The class each part of `ClaimChip`'s Since draws in: it may shrink, and it breaks inside
 *  itself only where no break between words is left, since the instants are values. */
const PART = "min-w-0 [overflow-wrap:anywhere]";

/** One of `ClaimChip`'s groups, Holder or Since: a box of its own where it has one (`box`), else
 *  its parts alone. */
function ChipGroup({ box, children }: { box: string | undefined; children: ReactNode }): ReactNode {
  return box === undefined ? children : <span className={box}>{children}</span>;
}

/** The child's holder line, after its status and blockers, with the page's author marks. */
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

/** The holder's name alone, one fact among others in a row of facts (the issue map's card):
 *  `className` sizes it inside that row. */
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
