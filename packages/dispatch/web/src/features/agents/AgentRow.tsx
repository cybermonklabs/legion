import type { Agent, AgentPodRow } from "@legion/contracts";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import {
  Checkbox,
  Chip,
  CopyWordsButton,
  DisclosureButton,
  XL_CLEARANCE_FOR_28,
} from "@legion/design/ui";
import { type ReactNode, useId, useState } from "react";
import { Link } from "react-router-dom";
import { CappedGroup } from "../../components/CappedGroup";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { LabelPill } from "../../components/Pill";
import { PinButton } from "../../components/PinButton";
import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  card,
  linkHoverText,
  linkText,
  listFocusRing,
  pressClearanceAroundMore,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { useHeldSends } from "../conversation/held-sends";
import { AgentName, AgentUnresponsiveNote, useAgentText } from "../refs/AgentName";
import { buildMachinePath } from "../refs/routes";
import { sessionMachine, sessionMachineAndHost } from "../refs/session-machine";
import { type AgentReply, agentSendKey } from "./AgentMessageComposer";
import { AgentPodLine } from "./AgentPodLine";
import { AgentRowDetails } from "./AgentRowDetails";
import { AskCountPill } from "./ui/AskCountPill";
import { unreadRepliesLabel } from "./unread";

/** The last segment of a session's directory, which is what the row shows in place of the whole
 *  path. A trailing slash names no segment, and a path of nothing but slashes has none at all,
 *  so both keep the path itself rather than show an empty directory. */
function lastPathSegment(dir: string): string {
  const segments = dir.split("/").filter((segment) => segment !== "");
  return segments.at(-1) ?? dir;
}

/** A row's machine name, the one link in its directory line. It sits inside that line's
 *  sentence, so it keeps its line box (`dispatch-inline-link`, `styles.css`) rather than taking
 *  the 44 px touch floor below 1280 px where a pointer of the device is coarse. The floor would
 *  make every row on a phone a line taller. The link's padding reaches the hit size instead. */
const machineLink = `dispatch-inline-link rounded max-md:any-pointer-coarse:pt-1! underline ${listFocusRing} ${linkText} ${linkHoverText}`;

/**
 * One session's row. Its groups, in this order: Who (the select box, the name that opens the row,
 * its live link, and the copy buttons of its session ID and title, which stay in the name's
 * group, after it), Place (the machine and the directory), Roles (at most ten, then a "+N" that
 * shows the rest) and State (unresponsive, last activity, the unread and ask counts, the pin).
 * Each is one flex item, so a row too narrow for all of them moves the last group that does not
 * fit to the next line whole, and nothing is cut or scrolls sideways; on a phone Who wraps its
 * live link and copy buttons under the name before the name is cut. From `md` the directory
 * stays on the line while 160 px are left there and shortens to an ellipsis, with the whole path
 * one hover away, and the name shortens past 256 px. Below `md` the directory takes a line of its
 * own under the others and shows its whole path, since a phone has no hover.
 */
export function AgentRow({
  agent,
  expanded,
  hidden,
  liveAgents,
  mdViewport,
  needsYou,
  onExpand,
  onPin,
  onSelect,
  opened,
  onRolesOpen,
  pinned,
  pod,
  rolesOpen,
  section,
  selected,
  unreadReplies,
  waitingOnAgent,
}: {
  agent: Agent;
  /** Whether the row shows its conversation and its composer. The page holds this, not the row:
   *  the list is windowed, and the rows it keeps drawn wherever they have scrolled to are the
   *  ones a reader has opened (`rowWindow.ts`, D1). */
  expanded: boolean;
  /** A row a closed fold or the filters hide, which the page draws only while the reader has it
   *  open: hidden, so what that row holds survives the fold and the filter, as it survives a
   *  scroll. */
  hidden: boolean;
  /** The roster a reply's delivery capabilities are judged against; `undefined` while the agent
   *  list's read is not current, when every capability is unknown (`capabilitiesForTarget`). */
  liveAgents: readonly Agent[] | undefined;
  /** Which side of `md` the page is on, read once for the whole list (`MD_VIEWPORT_QUERY` in
   *  `AgentsPage`): the directory below it shows the whole path, and from it the last segment
   *  with the path one hover away. One listener for two hundred rows, not two hundred. */
  mdViewport: boolean;
  /** This session's open questions that wait on the reader themselves: whose next move is a
   *  person's, which wait on them, and not snoozed. */
  needsYou: number;
  /** Opens the row, or closes it: the page keeps the reader's answer. */
  onExpand: (expanded: boolean) => void;
  onPin: () => void;
  onSelect: (selected: boolean) => void;
  /** Whether the reader has ever opened this row, which is what mounts its conversation and its
   *  composer. They stay mounted, hidden, while the row is collapsed: an unsent draft, an
   *  upload, the unread set and what the reader unfolded each have one owner, which a collapse
   *  no more discards than a pin does. A send and its refusal are the held-send store's. */
  opened: boolean;
  pinned: boolean;
  rolesOpen: boolean;
  onRolesOpen: (open: boolean) => void;
  /** The section the row is listed under, which `keyboard.ts` reads to find that section's
   *  heading (`data-agent-section`). */
  section: string;
  pod: AgentPodRow | undefined;
  selected: boolean;
  /** Replies to this session the reader has not read, from the viewer's agent state. The page
   *  reads that state once for its grouping and hands each row its own number: a query of the
   *  row's own would be one more subscription to the same key per mounted row. */
  unreadReplies: number;
  /** This session's open questions whose next move is its own, counted in their own right
   *  rather than as what is left of `open_asks`. */
  waitingOnAgent: number;
}): ReactNode {
  const text = useAgentText(agent.session_id);
  // The row's attributes name the session as its `AgentName` does: by its current registry title.
  const label = text.sessionText(agent.session_id, agent.title);
  const machine = sessionMachine(agent);
  const machineAndDir = `${sessionMachineAndHost(agent)} · ${agent.dir}`;
  // From `md` the row is one line, so the directory keeps the segment that names the session's
  // work and the whole path is the hover its `title` is. Below `md` it has a line of its own
  // under the name and a phone has no hover to ask that `title` with, so it shows the path
  // whole. The machine is drawn before it as a link of its own, so it is no part of this.
  const shownDir = mdViewport ? lastPathSegment(agent.dir) : agent.dir;
  // What the row holds itself is the reply the composer is answering; the page holds the rest.
  // A send the row's composer holds - out, or refused - still answers its reply when the row
  // mounts again, so the row restores the reply it was sent as.
  const heldSends = useHeldSends();
  const [replyTo, setReplyTo] = useState<AgentReply | null>(() => {
    const held = heldSends.get(agentSendKey(agent.session_id))?.request;
    return held === undefined || held.replyTo === null
      ? null
      : {
          issueKey: held.owner.kind === "issue" ? held.owner.issueKey : null,
          target: held.replyTo,
        };
  });
  const detailsId = useId();

  return (
    <article
      // biome-ignore lint/plugin/literal-style: the 12 px corner that the card of a question has too; rounded-lg would draw it at 8 px
      className={`rounded-xl border ${card} ${borderDefault} ${listFocusRing}`}
      data-agent-row={agent.session_id}
      data-agent-section={section}
      // The issue picker renders only while this row is not answering a message, and a collapsed
      // row's picker is not on screen, so the row itself carries whether `i` can act.
      data-agent-can-pick-issue={replyTo === null ? "" : undefined}
      hidden={hidden}
      tabIndex={-1}
    >
      <div
        // biome-ignore lint/plugin/literal-style: the row keeps the 6 px over and under its line that it has with a mouse; the added class only sets its lines apart by touch.
        className={`flex flex-wrap items-center gap-x-2 gap-y-1 px-3 py-1.5 ${XL_CLEARANCE_FOR_28}`}
      >
        <span className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 max-md:any-pointer-coarse:gap-x-0">
          <span className="flex shrink-0 items-center max-md:any-pointer-coarse:me-2 max-md:any-pointer-coarse:h-[min(44px,2.75rem)]">
            <Checkbox
              checked={selected}
              data-agent-select=""
              label={`Select ${label} for broadcast`}
              labelHidden
              onCheckedChange={(checked) => onSelect(checked)}
              pressSquare
            />
          </span>
          {/* The row's toggle keeps the name; `AgentName` draws the running state before it and
              the live link after it, outside the heading, so the heading's text is the name
              alone. `contents` keeps each of them a flex item of the group, as the heading is.
              The name takes what it needs up to a ceiling, so a long one shortens rather than
              squeezing the directory beside it to nothing. */}
          <AgentName
            className="contents max-md:any-pointer-coarse:*:ml-0"
            kind="control"
            sessionId={agent.session_id}
            storedTitle={agent.title}
          >
            {(name) => (
              <h2
                className={`grid min-h-11 min-w-0 max-w-64 shrink grid-cols-1 items-center text-sm font-semibold md:min-h-8 any-pointer-coarse:min-w-11 ${textPrimaryOnCanvas}`}
              >
                <DisclosureButton
                  aria-controls={detailsId}
                  data-agent-toggle=""
                  dense
                  onClick={() => onExpand(!expanded)}
                  open={expanded}
                >
                  <TruncatedText title={label}>{name}</TruncatedText>
                </DisclosureButton>
              </h2>
            )}
          </AgentName>
          <span className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1 max-md:any-pointer-coarse:gap-x-0 xl:any-pointer-coarse:gap-y-4 xl:any-pointer-coarse:py-2">
            <CopyWordsButton
              label={`Copy session ID ${agent.session_id}`}
              text={agent.session_id}
              words="ID"
            />
            {agent.title.trim() === "" ? null : (
              <CopyWordsButton
                label={`Copy agent title ${agent.title}`}
                text={agent.title}
                words="title"
              />
            )}
          </span>
        </span>
        {/* Place. From `md` it takes the width the rest of the line leaves and keeps the
            segment that names the session's work, with the machine before it and the whole
            path one hover away; it stays on the line while 160 px are left there
            (`md:basis-40`). Below `md` it takes a line of its own under the others
            (`order-last basis-full`) and shows the whole path: a phone has no hover to ask
            with, and on one line a 390 px row squeezed both this and the name button to
            nothing, which left the name untappable - the live link beside it took the press -
            and the directory unpainted. */}
        <span
          className={`order-last basis-full text-xs [overflow-wrap:anywhere] md:order-none md:min-w-0 md:flex-1 md:basis-40 md:truncate ${textMutedOnCanvas}`}
          data-agent-dir=""
          title={machineAndDir}
        >
          <Link className={machineLink} data-agent-machine={machine} to={buildMachinePath(machine)}>
            {machine}
          </Link>
          {` · ${shownDir}`}
        </span>
        {(agent.roles ?? []).length === 0 ? null : (
          <CappedGroup
            className={`flex min-w-0 max-w-full flex-wrap items-center gap-1 [&>span]:min-w-0 [&>span]:max-w-full ${pressClearanceAroundMore}`}
            label="roles"
            name="roles"
            onOpenChange={onRolesOpen}
            open={rolesOpen}
          >
            {(agent.roles ?? []).map((role) => (
              <LabelPill key={role}>
                <TruncatedText className="min-w-0" title={role}>
                  {role}
                </TruncatedText>
              </LabelPill>
            ))}
          </CappedGroup>
        )}
        {/* A session that has missed its heartbeats is still listed and still worth
            messaging, so the row says which it is rather than looking like any other: its
            name's mark alone is a ring a reader would have to hover. */}
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2">
          <AgentUnresponsiveNote
            lastSeen={agent.last_seen}
            state={agent.state === "unresponsive" ? "unresponsive" : "running"}
          />
          <span className={`whitespace-nowrap text-xs ${textMutedOnCanvas}`}>
            {agent.last_activity === null ? (
              "No Dispatch activity"
            ) : (
              <Timestamp at={agent.last_activity} />
            )}
          </span>
          {unreadReplies === 0 ? null : (
            // Opening the conversation is what reads it, so the badge opens it. It is held while
            // the row is open, where its press, which only opens the row, does nothing.
            <Chip
              // The chip's own words first, so the name contains the visible text and a voice
              // user can press what they read (WCAG 2.5.3, axe's
              // `label-content-name-mismatch`); the session's name says whose replies they are.
              aria-label={`${unreadRepliesLabel(unreadReplies)} from ${label}`}
              aria-description={
                expanded ? "This conversation is open." : `Replies from ${label} you have not read`
              }
              {...heldPress(expanded, () => onExpand(true))}
              label={unreadRepliesLabel(unreadReplies)}
              size="page"
              title={`Replies from ${label} you have not read`}
            />
          )}
          {needsYou === 0 ? null : (
            <AskCountPill
              agent={agent}
              count={needsYou}
              selected
              title={`Open asks from ${label} waiting on your answer`}
              wording={DISPATCH_NAMES.asks_waiting_on_you}
            />
          )}
          {waitingOnAgent === 0 ? null : (
            <AskCountPill
              agent={agent}
              // These questions are on anybody's issue, while the Inbox opens on the reader's
              // own, so the link clears the filter: left at the default it would hide the ones
              // on issues the reader does not hold, and show none at all when no question of
              // this session's sits on one of theirs. What it opens is this session's whole
              // open list, both turns, of which this number is the agent-turn part.
              assignees={[]}
              count={waitingOnAgent}
              title={`Open asks from ${label} whose next move is ${label}'s`}
              wording="Waiting on agent"
            />
          )}
          {/* `contents` so the keymap has a handle on the pin without a box in the flex row. */}
          <span className="contents" data-agent-pin="">
            <PinButton
              label={pinned ? `Unpin ${label}` : `Pin ${label}`}
              onClick={onPin}
              pinned={pinned}
              title={pinned ? "Unpin agent" : "Pin agent"}
            />
          </span>
        </div>
      </div>
      {pod === undefined ? null : <AgentPodLine pod={pod} />}
      {opened ? (
        <AgentRowDetails
          agent={agent}
          expanded={expanded}
          hidden={hidden}
          id={detailsId}
          liveAgents={liveAgents}
          replyTo={replyTo}
          setReplyTo={setReplyTo}
        />
      ) : null}
    </article>
  );
}
