import {
  actorAttribution,
  actorName,
  sessionLabel,
  shortSessionId,
} from "@legion/contracts/actor-label";
import { Tooltip } from "@legion/design";
import { useTooltips } from "@legion/design/components/surface";
import { focusVisibleRing, linkHoverText, linkText } from "@legion/design/theme/shell-classes";
import {
  createContext,
  type MouseEventHandler,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import type { Actor } from "../../api/types";
import { type PageWords, usePageWords } from "../../components/tooltips";
import {
  liveDotBg,
  offlineDotBorder,
  stalledDotBorder,
  unknownDotBorder,
} from "../../theme/shell-classes";
import { type AgentRegistry, type AgentState, useAgentRegistry } from "./agent-registry";
import { buildAgentLivePath } from "./page-routes";
import { relativeTimeLabel } from "./relative-time";
import { WorkspaceLink } from "./WorkspaceLink";

/**
 * A session as `AgentName` draws it (`AgentName.tsx`): its state mark, its name and its link to
 * the live conversation, and the rule that names it. `AgentName` draws every session through
 * this, and so does `AgentControl` around a host's own control, so there is one way to show one.
 *
 * WHY A MODULE OF ITS OWN. A session's drawing and naming are here, apart from the rest of
 * `AgentName.tsx` - a person's name, an author's, the plain-text forms, the resolution lines and
 * the unresponsive note - so that a module that shows only a session can import this half alone.
 *
 * The root `biome.json` permits the naming imports here and in `AgentName.tsx` and `routes.ts`.
 * This module builds live links with `buildAgentLivePath` (`AgentName.tsx` explains the restriction).
 */

type SessionActor = Actor & { kind: "session" };

/** Whether an actor is a session's. An actor's kind reaches the browser as the string the route
 *  table declares, and `session` is the one word that names a session; every surface that needs
 *  the session itself narrows here. */
export function isSessionActor(actor: Actor): actor is SessionActor {
  return actor.kind === "session";
}

/** An agent to name: an actor, or a bare session id with the title stamped where it was
 *  recorded. */
export type AgentRef = { actor: Actor } | { sessionId: string; storedTitle: string | undefined };

type SessionRef = { actor: SessionActor } | { sessionId: string; storedTitle: string | undefined };

interface ResolvedAgent {
  /** The session the agent is; `undefined` for a user or system actor. */
  readonly sessionId: string | undefined;
  /** A session's registry title, else the title stamped on the write, else `session:<8>…`; a
   *  user's or system's id. */
  readonly name: string;
  /** What follows the name: ` (for <owner>)`, ` (as <namespace>/<name>)`, or `""`. */
  readonly attribution: string;
}

/** What `resolveAgent` reads of the registry: its titles alone. */
export type RegistryTitles = Pick<AgentRegistry, "title" | "titles">;

/** The name and attribution `main` gives an agent: every name `AgentName.tsx` spells as text
 *  (`AgentText`'s `label`, `part`, `sessionText` and `initials`, on every surface) and every name
 *  it draws outside `NoTooltips` comes from here. Inside `NoTooltips` a drawn session name follows
 *  `drawnSessionName`, and `AgentText.author` names an author, instead. */
export function resolveAgent(
  ref: SessionRef,
  registry: RegistryTitles
): ResolvedAgent & { readonly sessionId: string };
export function resolveAgent(ref: AgentRef, registry: RegistryTitles): ResolvedAgent;
export function resolveAgent(ref: AgentRef, registry: RegistryTitles): ResolvedAgent {
  if ("actor" in ref) {
    const { actor } = ref;
    return {
      attribution: actorAttribution(actor),
      name: actorName(actor, registry.titles),
      sessionId: isSessionActor(actor) ? actor.id : undefined,
    };
  }
  return {
    attribution: "",
    name: sessionLabel(ref.sessionId, registry.title(ref.sessionId) ?? ref.storedTitle),
    sessionId: ref.sessionId,
  };
}

/** A session's name as every form of `AgentName` draws it on the surface it is on, the one rule
 *  for a drawn session name. Everywhere but inside `NoTooltips` (`words` null) it is
 *  `resolveAgent`'s name. Inside, it is the name the new issue page gives an author: the
 *  registry title, else the title stamped on the write, else the page's word for an agent nothing
 *  names (`unnamed`: a word of the page, not a name somebody gave). There it has no
 *  `session:<8>…` fallback: a reader looks to a name for who it is, and a short id names
 *  nobody. */
export function drawnSessionName(
  ref: SessionRef,
  registry: AgentRegistry,
  words: PageWords | null
): { readonly name: string; readonly unnamed: boolean } {
  if (words === null) return { name: resolveAgent(ref, registry).name, unnamed: false };
  const sessionId = "actor" in ref ? ref.actor.id : ref.sessionId;
  const storedTitle = "actor" in ref ? ref.actor.origin?.session_title : ref.storedTitle;
  const title = registry.title(sessionId) ?? storedTitle?.trim();
  return title === undefined || title === ""
    ? { name: words.CONTROL_LABELS.unnamed_author, unnamed: true }
    : { name: title, unnamed: false };
}

/** `link` (default): the name links to the live conversation, pushing the address, so Back walks
 *  the pages the reader came from. `replace` is the rail's pinned rows alone (INFRA-812): a move
 *  from one pinned agent to another replaces the live view the reader is in rather than stacking
 *  it. `onNavigate` runs on click before navigation, including on modifier clicks. Call
 *  `preventDefault()` to stop the link's own action.
 *  `static`: no link, for places a link cannot sit (a tooltip, a listbox option, the live page's
 *  own header). A host that keeps its own control around the name draws `AgentControl` instead
 *  (`AgentName.tsx`). */
export type AgentVariant = {
  kind?: "link" | "static";
  onNavigate?: MouseEventHandler<HTMLAnchorElement>;
  replace?: boolean;
};

const LINK_CLASS = `rounded-control outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;
const UNDERLINED_LINK_CLASS = `rounded-control outline-none focus-visible:ring-2 ${focusVisibleRing} text-text underline`;

const MARK_CLASS = "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle";

export const AGENT_SPAN_CLASS = "min-w-0 [overflow-wrap:anywhere]";

/** Filled, amber-ringed, hollow and dashed: the states read apart without colour. */
const STATE_MARK_CLASS: Record<AgentState, string> = {
  "not-running": `${MARK_CLASS} border-2 border-solid ${offlineDotBorder}`,
  running: `${MARK_CLASS} ${liveDotBg}`,
  unknown: `${MARK_CLASS} border border-dashed ${unknownDotBorder}`,
  unresponsive: `${MARK_CLASS} border-2 border-solid ${stalledDotBorder}`,
};

const STATE_LABEL: Record<AgentState, string> = {
  "not-running": "Not running",
  running: "Running",
  unknown: "Running state unknown",
  unresponsive: "Unresponsive",
};

/** What each state's mark says beyond its name. An unresponsive session's whole point is when
 *  it was last heard from - that is what tells a reader whether to wait for it - so its mark
 *  says so as a running one's does, and says that it has not ended. */
const STATE_NOTE: Record<AgentState, string> = {
  "not-running": "",
  running: "",
  unknown: "",
  unresponsive:
    " · it has missed its heartbeats without ending: it keeps its roles and claims, and messages are stored for it",
};

/** What a session's state mark says: the name of each state (`labels`), what stands between it
 *  and how long ago a running or unresponsive session was seen (`seen`), and what each state's
 *  mark says beyond both (`notes`), which is what an unresponsive one's state means and nothing
 *  for the others in the mark's own words (`STATE_NOTE`). A host that words the mark gives its
 *  own (`AgentName`'s `stateWords`). */
export interface AgentStateWords {
  readonly labels: Readonly<Record<AgentState, string>>;
  readonly notes: Readonly<Record<AgentState, string>>;
  readonly seen: string;
}

/** The state mark's own words, on every surface whose host gives none. */
export const STATE_WORDS: AgentStateWords = {
  labels: STATE_LABEL,
  notes: STATE_NOTE,
  seen: " · seen ",
};

export function agentStateReading(
  state: AgentState,
  lastSeen: number | undefined,
  words: AgentStateWords = STATE_WORDS,
  now = Date.now()
): string {
  const seen =
    (state === "running" || state === "unresponsive") && lastSeen !== undefined
      ? relativeTimeLabel(new Date(lastSeen), now)
      : undefined;
  return `${words.labels[state]}${seen === undefined ? "" : `${words.seen}${seen}`}${words.notes[state]}`;
}

export function sessionIdTooltip(name: string, sessionId: string): string | undefined {
  return name === shortSessionId(sessionId) && sessionId.trim() !== "" ? sessionId : undefined;
}

function AgentStateMark({
  lastSeen,
  state,
  words = STATE_WORDS,
}: {
  lastSeen: number | undefined;
  state: AgentState;
  words?: AgentStateWords;
}): ReactNode {
  const tooltips = useTooltips();
  const reading = agentStateReading(state, lastSeen, words);
  // Inside `NoTooltips` (`components/tooltips.tsx`) the whole reading - the state, how long ago
  // a running or unresponsive session was seen, and what an unresponsive one's state means - is
  // the mark's accessible name instead, so nothing is kept for a pointer alone; the shape says
  // the state to everyone either way.
  return (
    <Tooltip
      content={reading}
      contributorId="features/refs/SessionName.tsx::AgentStateMark"
      keepTrigger
    >
      <span
        aria-label={tooltips ? words.labels[state] : reading}
        className={STATE_MARK_CLASS[state]}
        role="img"
        tabIndex={tooltips ? 0 : undefined}
      />
    </Tooltip>
  );
}

/** The canonical standalone live URL, shared by the drawn name and typed person adapters. */
export function agentLiveHref(sessionId: string): string {
  return buildAgentLivePath({ left: sessionId, right: null });
}

/** What every form of a drawn session reads of it: its name and attribution by the one rule
 *  (`resolveAgent`, `drawnSessionName`), its state, and the surface it is drawn on. */
interface DrawnSession {
  readonly attribution: string;
  /** The page's mark, where the name is the page's word for an agent nothing names. */
  readonly fallbackMark: Readonly<Record<string, string>> | undefined;
  readonly lastSeen: number | undefined;
  readonly linkClass: string;
  readonly name: string;
  readonly page: PageWords | null;
  readonly sessionId: string;
  readonly state: AgentState;
}

function useDrawnSession(subject: SessionRef): DrawnSession {
  const tooltips = useTooltips();
  const page = usePageWords();
  const registry = useAgentRegistry(true);
  const { attribution, sessionId } = resolveAgent(subject, registry);
  // Every form names a session by the one rule for a drawn session name, whether the host gave
  // the session's actor or its bare id: inside `NoTooltips` by a title, else the page's word, and
  // never by its short id, an address that names nobody. `data-agent-name` keeps the full id.
  const { name, unnamed } = drawnSessionName(subject, registry, page);
  return {
    attribution,
    fallbackMark: unnamed ? page?.pageChrome : undefined,
    lastSeen: registry.lastSeen(sessionId),
    linkClass: tooltips ? LINK_CLASS : UNDERLINED_LINK_CLASS,
    name,
    page,
    sessionId,
    state: registry.state(sessionId),
  };
}

/** A drawn session's name. The page's word for an agent nothing names is the page's own, so
 *  inside `NoTooltips` it carries that mark (`mark`) and stands outside the mark of a name
 *  somebody was given. */
export function markedSessionName(
  name: string,
  mark: Readonly<Record<string, string>> | undefined
): ReactNode {
  return mark === undefined ? name : <span {...mark}>{name}</span>;
}

/** The one span every form of a drawn session is: the session's id and state, its state mark,
 *  then what the form draws after the mark (`children`). */
function SessionSpan({
  children,
  className,
  session,
  stateWords,
}: {
  children: ReactNode;
  className: string | undefined;
  session: DrawnSession;
  stateWords: AgentStateWords | undefined;
}): ReactNode {
  const { fallbackMark, lastSeen, name, page, sessionId, state } = session;
  const tooltips = useTooltips();
  const root = useRef<HTMLSpanElement>(null);
  const nameOwner = useRef<HTMLElement | null>(null);
  const [ownStop, setOwnStop] = useState(false);
  const fallback = sessionIdTooltip(name, sessionId) !== undefined;
  useLayoutEffect(() => {
    const element = root.current;
    if (element === null) return;
    // An Agents row already has a keyboard route; its name disclosure has its own tooltip.
    const row = element.closest<HTMLElement>("[data-agent-row]");
    const control = element.querySelector<HTMLElement>(
      "a[href]:not([data-session-live]), button, input, select, textarea"
    );
    const surrounding = element.parentElement?.closest<HTMLElement>(
      'a[href], button, [role="option"], [role="listbox"], [role="menu"], [role="tablist"], [contenteditable="true"]'
    );
    nameOwner.current = row ?? control ?? surrounding ?? null;
    setOwnStop(tooltips && fallback && nameOwner.current === null);
  });
  // The name never widens its host: a flex item may shrink below its text (`min-w-0`), and a
  // long title with no space breaks mid-word; a host's `truncate` (nowrap) still ellipsizes.
  // The short form `session:<8>…` does not tell sessions apart (ids minted in the same minute
  // share it), so an agent named by it carries its full id as its tooltip. Inside `NoTooltips`
  // the name, and the person it acted for, are the names they were given, not words the new
  // issue page declares, so the span carries that mark; where the page's word stands for an
  // agent nothing names, only what follows it carries the mark.
  return (
    <Tooltip
      content={fallback ? sessionId : undefined}
      contributorId="features/refs/SessionName.tsx::SessionSpan"
      keepTrigger
      keyboardOwner={ownStop ? root : nameOwner}
    >
      <span
        className={className === undefined ? AGENT_SPAN_CLASS : `${AGENT_SPAN_CLASS} ${className}`}
        data-agent-name={sessionId}
        data-agent-fallback={fallback ? "" : undefined}
        data-agent-state={state}
        ref={root}
        tabIndex={tooltips && fallback && ownStop ? 0 : undefined}
        {...(fallbackMark === undefined ? page?.authorText : undefined)}
      >
        <AgentStateMark lastSeen={lastSeen} state={state} words={stateWords} />
        {children}
      </span>
    </Tooltip>
  );
}

/** `AgentName`'s session: its state mark, its name - the link to its live conversation, or text
 *  for `static` - and its attribution. */
export function SessionAgentName({
  className,
  inline,
  stateWords,
  subject,
  variant,
}: {
  className: string | undefined;
  inline: boolean | undefined;
  stateWords?: AgentStateWords;
  subject: SessionRef;
  variant: AgentVariant;
}): ReactNode {
  const session = useDrawnSession(subject);
  const { attribution, fallbackMark, linkClass, name, page, sessionId } = session;
  const shownName = markedSessionName(name, fallbackMark);
  let named: ReactNode = shownName;
  if (variant.kind !== "static") {
    // No `aria-label`: the link is named by its visible name, and the attribution after it is
    // read once, as text. Inside a sentence it is underlined, as every other inline link of the
    // app is: the link blue alone does not reach 3:1 against the text around it in dark, so
    // colour on its own would be the only thing marking it a link (axe's `link-in-text-block`).
    named = (
      <WorkspaceLink
        className={inline ? `${linkClass} dispatch-inline-link underline` : linkClass}
        onClick={variant.onNavigate}
        replace={variant.replace === true}
        to={agentLiveHref(sessionId)}
      >
        {shownName}
      </WorkspaceLink>
    );
  }
  return (
    <SessionSpan className={className} session={session} stateWords={stateWords}>
      {named}
      {fallbackMark === undefined || attribution === "" ? (
        attribution
      ) : (
        <span {...page?.authorText}>{attribution}</span>
      )}
    </SessionSpan>
  );
}

/** What `AgentControlName` (`AgentName.tsx`) draws inside a host's control for the
 *  `AgentControl` around it, as data alone: the host's control is that `AgentControl`'s own
 *  `children`, drawn where they stand. A session's is its drawn name, with the page's mark where
 *  that name is the page's word for an agent nothing names (`markedSessionName`). A person's or
 *  Dispatch's is the actor, named as `AgentName` names it, as an author where `author` says so. */
type AgentControlNaming =
  | {
      readonly kind: "session";
      readonly mark: Readonly<Record<string, string>> | undefined;
      readonly name: string;
    }
  | { readonly actor: Actor; readonly author: boolean; readonly kind: "person" };

const AgentControlNamingContext = createContext<AgentControlNaming | null>(null);

/** Gives each `AgentControlName` inside `children` the naming of its `AgentControl`. */
export function AgentControlNamingIs({
  children,
  naming,
}: {
  children: ReactNode;
  naming: AgentControlNaming;
}): ReactNode {
  return (
    <AgentControlNamingContext.Provider value={naming}>
      {children}
    </AgentControlNamingContext.Provider>
  );
}

/** The naming of the `AgentControl` the caller is drawn inside. Outside one there is no agent to
 *  name, which is a host's mistake, so it throws. */
export function useAgentControlNaming(): AgentControlNaming {
  const naming = useContext(AgentControlNamingContext);
  if (naming === null) throw new Error("AgentControlName is drawn outside an AgentControl");
  return naming;
}

/** `AgentControl`'s session (`AgentName.tsx`): its state mark, then the host's control
 *  (`children`), whose `AgentControlName` names the session from here, then its attribution and
 *  the separate link to its live conversation, both outside the host's control. */
export function SessionAgentControl({
  children,
  className,
  stateWords,
  subject,
}: {
  children: ReactNode;
  className: string | undefined;
  stateWords: AgentStateWords | undefined;
  subject: SessionRef;
}): ReactNode {
  const session = useDrawnSession(subject);
  const { attribution, fallbackMark, linkClass, name, page, sessionId } = session;
  const openLabel = `Open live conversation with ${name}${attribution}`;
  return (
    <SessionSpan className={className} session={session} stateWords={stateWords}>
      <AgentControlNamingIs naming={{ kind: "session", mark: fallbackMark, name }}>
        {children}
      </AgentControlNamingIs>
      {attribution === "" ? null : (
        <span
          data-agent-attribution=""
          {...(fallbackMark === undefined ? undefined : page?.authorText)}
        >
          {attribution}
        </span>
      )}
      <Tooltip content={openLabel} keepTrigger>
        <WorkspaceLink
          aria-label={openLabel}
          className={`ml-1 px-1 ${linkClass}`}
          data-session-live=""
          to={agentLiveHref(sessionId)}
        >
          <span aria-hidden="true">↗</span>
        </WorkspaceLink>
      </Tooltip>
    </SessionSpan>
  );
}
