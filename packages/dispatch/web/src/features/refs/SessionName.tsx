import {
  actorAttribution,
  actorName,
  sessionLabel,
  shortSessionId,
} from "@legion/contracts/actor-label";
import {
  Fragment,
  type MouseEventHandler,
  type ReactNode,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import type { Actor } from "../../api/types";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { type PageWords, usePageWords, useTooltips } from "../../components/tooltips";
import {
  focusVisibleRing,
  linkHoverText,
  linkText,
  liveDotBg,
  offlineDotBorder,
  pageInkText,
  pageSegmentDoneBg,
  stalledDotBorder,
  unknownDotBorder,
} from "../../theme/shell-classes";
import { type AgentRegistry, type AgentState, useAgentRegistry } from "./agent-registry";
import { buildAgentLivePath } from "./page-routes";
import { WorkspaceLink } from "./WorkspaceLink";

/**
 * A session as `AgentName` draws it (`AgentName.tsx`): its state mark, its name and its link to
 * the live conversation, and the rule that names it. `AgentName` draws every session through
 * this, so there is one way to show one.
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

/** Whether `drawnName` is the short id that names nobody - `session:<8>…`, the form a session
 *  with no title takes - so a host's word for an agent nothing names stands in for it. A Legion
 *  daemon's id is its own name (`shortSessionId` hands it back whole), and a record that says
 *  the daemon closed the issue must say which daemon (`AskResolutionLine`, the row that an
 *  agent session's close names the session on the withdrawn decision). */
export function namesNobody(sessionId: string, drawnName: string): boolean {
  return drawnName === shortSessionId(sessionId) && !sessionId.startsWith("legion-daemon:");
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
  registry: RegistryTitles,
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

export type AgentVariant =
  /** `link` (default): the name links to the live conversation, pushing the address, so Back
   *   walks the pages the reader came from. `replace` is the rail's pinned rows alone
   *   (INFRA-812): a move from one pinned agent to another replaces the live view the reader is
   *   in rather than stacking it. `onNavigate` runs on click before navigation, including on
   *   modifier clicks. Call `preventDefault()` to stop the link's own action.
   *   `static`: no link, for places a link cannot sit (a tooltip, a listbox option, the live
   *   page's own header). */
  | {
      kind?: "link" | "static";
      control?: never;
      onNavigate?: MouseEventHandler<HTMLAnchorElement>;
      replace?: boolean;
    }
  /** `control`: the host keeps its own control around the name, and the live link renders
   *  beside it, outside the host control. */
  | {
      kind: "control";
      control: (name: ReactNode) => ReactNode;
      onNavigate?: never;
      replace?: never;
    };

const LINK_CLASS = `rounded outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

/** `LINK_CLASS` inside `NoTooltips`: the new issue page's link, in the ink with its underline,
 *  since ink beside ink says link by the underline alone; the focus ring stays `main`'s, the
 *  application's one focus indicator. */
const PAGE_LINK_CLASS = `rounded outline-none focus-visible:ring-2 ${focusVisibleRing} ${pageInkText} underline`;

const MARK_CLASS = "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle";

export const AGENT_SPAN_CLASS = "min-w-0 [overflow-wrap:anywhere]";

/** Filled, amber-ringed, hollow and dashed: the states read apart without colour. */
const STATE_MARK_CLASS: Record<AgentState, string> = {
  "not-running": `${MARK_CLASS} border-2 border-solid ${offlineDotBorder}`,
  running: `${MARK_CLASS} ${liveDotBg}`,
  unknown: `${MARK_CLASS} border border-dashed ${unknownDotBorder}`,
  unresponsive: `${MARK_CLASS} border-2 border-solid ${stalledDotBorder}`,
};

/** `STATE_MARK_CLASS` inside `NoTooltips`, in the new issue page's colours:
 *  running is the passed green, unresponsive the waiting orange, and not running or unknown the
 *  not-run grey, in the same shapes, which say the state without colour. */
const PAGE_STATE_MARK_CLASS: Record<AgentState, string> = {
  "not-running": `${MARK_CLASS} border-2 border-solid border-page-not-run`,
  running: `${MARK_CLASS} ${pageSegmentDoneBg}`,
  unknown: `${MARK_CLASS} border border-dashed border-page-not-run`,
  unresponsive: `${MARK_CLASS} border-2 border-solid border-page-waiting`,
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
const STATE_WORDS: AgentStateWords = { labels: STATE_LABEL, notes: STATE_NOTE, seen: " · seen " };

/** A session's state mark, with how long ago it was seen where the registry gives a time
 *  (`AgentRegistry.lastSeen`): the full list gives one for every session, so a page reading it
 *  draws `Running · seen …`; the states read gives one for an unresponsive session alone, so a
 *  running session drawn from it reads `Running` with no seen time, and an unresponsive one
 *  `Unresponsive · seen …` from either. */
function AgentStateMark({
  after = false,
  lastSeen,
  state,
  words = STATE_WORDS,
}: {
  /** Whether the mark follows the name, after its generated visual space. */
  after?: boolean;
  lastSeen: number | undefined;
  state: AgentState;
  words?: AgentStateWords;
}): ReactNode {
  const tooltips = useTooltips();
  const seen =
    (state === "running" || state === "unresponsive") && lastSeen !== undefined
      ? relativeTimeLabel(new Date(lastSeen), Date.now())
      : undefined;
  const reading = `${words.labels[state]}${seen === undefined ? "" : `${words.seen}${seen}`}${words.notes[state]}`;
  // Inside `NoTooltips` (`components/tooltips.tsx`) the whole reading - the state, how long ago
  // a running or unresponsive session was seen, and what an unresponsive one's state means - is
  // the mark's accessible name instead, so nothing is kept for a pointer alone; the shape says
  // the state to everyone either way.
  return (
    <span
      aria-label={tooltips ? words.labels[state] : reading}
      className={`${(tooltips ? STATE_MARK_CLASS : PAGE_STATE_MARK_CLASS)[state]}${
        after ? " mr-0" : ""
      }`}
      role="img"
      title={tooltips ? reading : undefined}
    />
  );
}

/** Where a session's title ends in an issue key - "Legion architect · HAC-1196", the title a
 *  Legion role's claim gives it - the name is drawn in two parts, so a host that cuts it cuts
 *  the role's words and never the key: a key cut to "INFRA-…" reads as another issue, and the
 *  design's 9.2 row 4 and c-fixes row 25 both forbid it
 *  (`doc-block-ask-linux1622-390x844.png`, `margin-anchored-1196-1440x900.png`). A title whose
 *  key stands anywhere else is one run: a cut there falls in its words. */
const NAME_KEY_TAIL = /\s·\s[A-Z][A-Z0-9]*-\d+$/u;

/** `name` as the lead that gives way and the key that never does, or undefined where the name
 *  ends in no key. */
function splitKeyTail(name: string): { lead: string; tail: string } | undefined {
  const at = name.search(NAME_KEY_TAIL);
  return at <= 0 ? undefined : { lead: name.slice(0, at), tail: name.slice(at) };
}

/** The ellipsis a cut name ends in, the one `text-overflow` draws. */
const ELLIPSIS = "…";

/** How far a box the browser lays out may be from a canvas's measure of the same text, in
 *  pixels: each box is laid out to a fraction of a pixel the canvas does not round to
 *  (`issue-page/one-line.ts`'s `ROUNDING`). */
const ROUNDING = 1;

/** Calls `read` now, from the layout effect that calls this and so before paint, and again
 *  whenever `run`'s box changes size, where the browser has a `ResizeObserver`, and whenever the
 *  document's fonts finish loading; the cleanup it returns stops both. */
function readAndWatch(run: HTMLElement, read: () => void): () => void {
  read();
  const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(read);
  sizes?.observe(run);
  const fonts = "fonts" in document ? document.fonts : undefined;
  fonts?.addEventListener("loadingdone", read);
  return () => {
    sizes?.disconnect();
    fonts?.removeEventListener("loadingdone", read);
  };
}

/** A one-line name's words, each an atomic box of its own, so a cut ends after a whole word.
 *  Where the name is cut, a word is drawn only while its box ends before the run's edge less the
 *  ellipsis `text-overflow` draws after it, which would hide it; every other word is clipped to
 *  nothing (`clip-path: inset(50%)`, `sr-only`'s clip), which moves no box, so the accessible
 *  name keeps every word once and a clipped word returns once its box fits. The empty first box
 *  keeps an oversized first word from being clipped halfway (CSS Overflow 3). Where no word
 *  fits, a CSS-painted ellipsis has no text node for range-based layout readers. The first box
 *  then holds the ellipsis as text, hidden from the accessible name, and the run clips without
 *  painting a second one. The words are read from their boxes, before paint and on resize or
 *  font loading, never counted in characters. */
function WordRuns({ text, title }: { text: string; title: string | undefined }): ReactNode {
  const words = useMemo(() => text.split(" "), [text]);
  const [fit, setFit] = useState(Number.POSITIVE_INFINITY);
  const visible = Math.min(fit, words.length);
  const ref = useRef<HTMLSpanElement>(null);
  const canvas = useRef<CanvasRenderingContext2D | null | undefined>(undefined);
  useLayoutEffect(() => {
    const run = ref.current;
    if (run === null) return;
    // The ellipsis in the run's face, measured on a canvas, which lays out nothing.
    const ellipsisWidth = (): number => {
      if (canvas.current === undefined) {
        canvas.current = document.createElement("canvas").getContext("2d");
      }
      const context = canvas.current;
      if (context === null) return 0;
      const style = getComputedStyle(run);
      context.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      return context.measureText(ELLIPSIS).width + ROUNDING;
    };
    const read = () => {
      const edge = run.getBoundingClientRect();
      const first = run.firstElementChild;
      const last = run.lastElementChild;
      if (edge.width <= 0 || first === null || last === null) return;
      // Every word stands the first box's width further on: the ellipsis it draws while no word
      // is drawn, else nothing. A clipped word keeps its box, so it is read where it stands.
      const shift = first.getBoundingClientRect().width;
      let count = words.length;
      if (last.getBoundingClientRect().right - shift > edge.right) {
        const room = edge.right - ellipsisWidth();
        count = 0;
        for (let word = first.nextElementSibling; word !== null; word = word.nextElementSibling) {
          if (word.getBoundingClientRect().right - shift > room) break;
          count++;
        }
      }
      if (count !== visible) setFit(count);
    };
    return readAndWatch(run, read);
  }, [visible, words]);
  // While no word is drawn, the first box draws the ellipsis and the run clips without a second.
  const none = visible === 0;
  let at = 0;
  return (
    <span
      className={none ? "min-w-0 overflow-hidden whitespace-nowrap" : "min-w-0 truncate"}
      data-name-cut=""
      ref={ref}
      title={title}
    >
      <span aria-hidden="true" className="inline-block">
        {none ? ELLIPSIS : null}
      </span>
      {words.map((word, index) => {
        const start = at;
        at += word.length + 1;
        return (
          <Fragment key={start}>
            {index === 0 ? null : " "}
            <span
              className={index < visible ? "inline-block" : "inline-block [clip-path:inset(50%)]"}
            >
              {word}
            </span>
          </Fragment>
        );
      })}
    </span>
  );
}

/** A compact host's name on one line: the lead, which the run cuts, and the issue key the title
 *  ends in, drawn only while its box ends before the run's edge. Where it does not fit, the key
 *  is clipped to nothing (`clip-path: inset(50%)`, `sr-only`'s clip), which moves no box and
 *  keeps the key in the accessible name, so the line shows the name's start and the run's own
 *  ellipsis rather than a leading dot or half a key, and the key returns whole once the run is
 *  wide enough. The key keeps its box either way, so what the read measures never moves with
 *  what it decides. Read before paint and on resize or font loading, as `WordRuns` reads its
 *  words, never counted in characters. */
function CompactName({
  lead,
  tail,
  title,
}: {
  lead: string;
  tail: string;
  title: string | undefined;
}): ReactNode {
  const [whole, setWhole] = useState(true);
  const ref = useRef<HTMLSpanElement>(null);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the name is the trigger, so a renamed session is measured again; the boxes are read as they stand.
  useLayoutEffect(() => {
    const run = ref.current;
    const key = run?.lastElementChild;
    if (run === null || key === null || key === undefined) return;
    const read = () => {
      const edge = run.getBoundingClientRect();
      if (edge.width <= 0) return;
      setWhole(key.getBoundingClientRect().right <= edge.right + ROUNDING);
    };
    return readAndWatch(run, read);
  }, [lead, tail]);
  return (
    <span className="min-w-0 truncate" data-name-cut="" ref={ref} title={title}>
      {lead}
      <span
        className={`inline-block whitespace-pre${whole ? "" : " [clip-path:inset(50%)]"}`}
        data-name-key=""
      >
        {tail}
      </span>
    </span>
  );
}

/** The name as the host draws it: the page's word for a session nothing names in its own mark
 *  (`fallbackMark`); else the name, in a run the host cuts where it draws it on one line
 *  (`oneLine`), after a whole word where it asks for that (`byWords`, `WordRuns`), and with the
 *  issue key its title ends in (`parts`) a run of its own that never breaks, beside the role's
 *  words the host cuts. Compact writers omit that suffix if the full name cannot fit.
 *  `cutTitle` is the cut run's tooltip. */
function shownNameOf(
  name: string,
  parts: { lead: string; tail: string } | undefined,
  fallbackMark: Readonly<Record<string, string>> | undefined,
  oneLine: boolean,
  byWords: boolean,
  omitKeyWhenTight: boolean,
  cutTitle: string | undefined
): ReactNode {
  if (fallbackMark !== undefined) return <span {...fallbackMark}>{name}</span>;
  if (!oneLine) {
    if (parts === undefined) return name;
    return (
      <>
        {parts.lead}
        <span className="whitespace-nowrap" data-name-key="">
          {parts.tail}
        </span>
      </>
    );
  }
  if (parts !== undefined && omitKeyWhenTight) {
    return <CompactName lead={parts.lead} tail={parts.tail} title={cutTitle} />;
  }
  const cutText = parts?.lead ?? name;
  const cut = byWords ? (
    <WordRuns text={cutText} title={cutTitle} />
  ) : (
    <span className="min-w-0 truncate" data-name-cut="" title={cutTitle}>
      {cutText}
    </span>
  );
  if (parts === undefined) return cut;
  return (
    <>
      {cut}
      <span className="shrink-0 whitespace-pre" data-name-key="">
        {parts.tail}
      </span>
    </>
  );
}

export function SessionAgentName({
  className,
  inline,
  markAfterName = false,
  omitKeyWhenTight = false,
  oneLine = false,
  oneLineTitle = false,
  stateWords,
  subject,
  unnamedAs,
  variant,
  wholeWords = false,
}: {
  className: string | undefined;
  inline: boolean | undefined;
  /** Whether the state mark follows the name instead of leading it: a byline that already
   *  draws the agent's avatar (`ask-body/ask-agent.tsx`'s `AskAvatar`) puts the mark after the
   *  name, so an agent's name starts on the same column as a person's rather than 12 px right
   *  of it - the mark's 8 px and its 4 px of room (step 9's review, visual issue a #7; the
   *  design's Part 5, 21.2 rule 1). */
  markAfterName?: boolean;
  /** Whether a one-line compact writer omits its entire key suffix when the full name cannot
   *  fit, keeping the lead instead. Other one-line hosts keep their whole-key behaviour. */
  omitKeyWhenTight?: boolean;
  /** Whether the host draws the name on one line and cuts what does not fit: the turn line's
   *  Asked-of chip does (`ask-body/AskTurnLine.tsx`'s `data-one-line-name`), and so do the
   *  Inbox's phone rows (`inbox/PhoneRows.tsx`) and its compact rows' writer line
   *  (`inbox/RowParts.tsx`'s `ThreadWriterLine`). The name then gives way in its role's words
   *  and keeps the issue key its title ends in whole (`splitKeyTail`). */
  oneLine?: boolean;
  /** Whether the run the host cuts carries the whole name as its tooltip (`AgentName`'s
   *  `oneLineTitle`). */
  oneLineTitle?: boolean;
  stateWords?: AgentStateWords;
  subject: SessionRef;
  unnamedAs: string | undefined;
  variant: AgentVariant;
  /** Whether the run a one-line host cuts ends after a whole word (`WordRuns`): the turn line's
   *  Asked-of chip asks for it (`ask-body/ask-agent.tsx`'s `AskAgent`, which
   *  `ask-body/AskTurnLine.tsx` hands `oneLine`). */
  wholeWords?: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const registry = useAgentRegistry({
    sessions: ["actor" in subject ? subject.actor.id : subject.sessionId],
  });
  const { attribution, sessionId } = resolveAgent(subject, registry);
  // Every form names a session by the one rule for a drawn session name, whether the host gave
  // the session's actor or its bare id: inside `NoTooltips` by a title, else the page's word, and
  // never by its short id, an address that names nobody. `data-agent-name` keeps the full id.
  const drawn = drawnSessionName(subject, registry, page);
  // A session named by nothing but its short id is drawn by the host's word for it, where the
  // host gives one (`unnamedAs`); its whole id stays the tooltip below.
  const shortId = namesNobody(sessionId, drawn.name);
  const name = tooltips && shortId && unnamedAs !== undefined ? unnamedAs : drawn.name;
  const { unnamed } = drawn;
  // The page's word for an agent nothing names is the page's own, so inside `NoTooltips` it
  // carries that mark and stands outside the mark of a name somebody was given.
  const fallbackMark = unnamed ? page?.pageChrome : undefined;
  // Wherever a title ends in an issue key, the key is a run of its own and never breaks inside
  // itself: a host that cuts the name (`oneLine`) gives way in the role's words, two parts in
  // one link, and a host that wraps it keeps " · HAC-1196" together on one line - the Claimed
  // by row and History drew "INFRA-" over "1149" (`sidebar-1196-new-1440x900-whole-2.png`; the
  // triage's item 25; the design's Part 2, 9.3 and Part 5, 22.4 fault 3). The page's own word
  // for a session nothing names is one run as it was.
  const parts = fallbackMark === undefined ? splitKeyTail(name) : undefined;
  // A host that cuts the name cuts it inside its own run, so what follows the name on that line
  // - a state mark drawn after the name (`markAfterName`) - stays whole beside the cut: a
  // name the host cut as one nowrap run took the mark past the run's end, and the box clipped
  // it (`layout-rule.stub.e2e.ts`'s `clipped [aria-label="Running"]`, the Inbox's approval card
  // and the Conversation at 360 and 1280 px; the layout rule's 2). Where the host asks for it
  // (`oneLineTitle`), and where tooltips are drawn, the run it cuts carries the whole name as its
  // tooltip: a cut line gives back what it cut (the design's Part 5, 21.2 rule 4).
  const cutTitle = oneLineTitle && tooltips ? name : undefined;
  const shownName = shownNameOf(
    name,
    parts,
    fallbackMark,
    oneLine,
    wholeWords,
    omitKeyWhenTight,
    cutTitle
  );
  // Whether the name stands in a run of its own that gives way inside the host's line.
  const ownRun = oneLine && fallbackMark === undefined;
  const state = registry.state(sessionId);
  const linkClass = tooltips ? LINK_CLASS : PAGE_LINK_CLASS;
  const to = buildAgentLivePath({ left: sessionId, right: null });

  let named: ReactNode;
  let liveLink: ReactNode = null;
  if (variant.kind === "control") {
    named = variant.control(shownName);
    const openLabel = `Open live conversation with ${name}${attribution}`;
    liveLink = (
      <WorkspaceLink
        aria-label={openLabel}
        className={`ml-1 px-1 ${linkClass}`}
        title={tooltips ? openLabel : undefined}
        to={to}
      >
        <span aria-hidden="true">↗</span>
      </WorkspaceLink>
    );
  } else if (variant.kind === "static") {
    named = shownName;
  } else {
    // No `aria-label`: the link is named by its visible name, and the attribution after it is
    // read once, as text. Inside a sentence it is underlined, as every other inline link of the
    // app is: the link blue alone does not reach 3:1 against the text around it in dark, so
    // colour on its own would be the only thing marking it a link (axe's `link-in-text-block`).
    named = (
      <WorkspaceLink
        className={`${inline ? `${linkClass} dispatch-inline-link underline` : linkClass}${
          ownRun ? " inline-flex min-w-0 max-w-full items-baseline align-bottom" : ""
        }`}
        onClick={variant.onNavigate}
        replace={variant.replace === true}
        to={to}
      >
        {shownName}
      </WorkspaceLink>
    );
  }
  const shownAttribution =
    variant.kind === "control" && attribution !== "" ? (
      <span
        data-agent-attribution=""
        {...(fallbackMark === undefined ? undefined : page?.authorText)}
      >
        {attribution}
      </span>
    ) : fallbackMark === undefined || attribution === "" ? (
      attribution
    ) : (
      <span {...page?.authorText}>{attribution}</span>
    );
  // Generated whitespace collapses at a wrapped line's start without adding another textual
  // separator to the byline the host supplies.
  const mark = (
    <AgentStateMark
      after={markAfterName}
      lastSeen={registry.lastSeen(sessionId)}
      state={state}
      words={stateWords}
    />
  );

  // The name never widens its host: a flex item may shrink below its text (`min-w-0`), and a
  // long title with no space breaks mid-word; a host's `truncate` (nowrap) still ellipsizes.
  // The short form `session:<8>…` does not tell sessions apart (ids minted in the same minute
  // share it), so an agent named by it carries its full id as its tooltip. Inside `NoTooltips`
  // the name, and the person it acted for, are the names they were given, not words the new
  // issue page declares, so the span carries that mark; where the page's word stands for an
  // agent nothing names, only what follows it carries the mark.
  return (
    <span
      className={`${className === undefined ? AGENT_SPAN_CLASS : `${AGENT_SPAN_CLASS} ${className}`}${
        ownRun ? " inline-flex max-w-full items-baseline" : ""
      }`}
      data-agent-name={sessionId}
      data-agent-state={state}
      title={tooltips && drawn.name === shortSessionId(sessionId) ? sessionId : undefined}
      {...(fallbackMark === undefined ? page?.authorText : undefined)}
    >
      {markAfterName ? null : mark}
      {named}
      {shownAttribution}
      {markAfterName ? <span aria-hidden="true" className="before:content-['_']" /> : null}
      {markAfterName ? mark : null}
      {liveLink}
    </span>
  );
}
