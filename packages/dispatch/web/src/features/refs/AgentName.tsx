import { actorActText } from "@legion/contracts/actor-label";
import { firstGrapheme } from "@legion/contracts/text-cut";
import { Fragment, type ReactNode, useMemo } from "react";

import type { Actor, AskResolution } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { type PageWords, usePageWords, useTooltips } from "../../components/tooltips";
import { inlineWarningText, pageStateText } from "../../theme/classes";
import { askResolutionBadge } from "./actor";
import { type AgentState, useAgentTitles, useRegistryTitles } from "./agent-registry";
import {
  AGENT_SPAN_CLASS,
  type AgentRef,
  type AgentStateWords,
  type AgentVariant,
  drawnSessionName,
  isSessionActor,
  namesNobody,
  type RegistryTitles,
  resolveAgent,
  SessionAgentName,
} from "./SessionName";

/**
 * How Dispatch shows an agent (a session), in one place: named by its current registry title
 * when the registry lists it, else by today's rule (the title stamped on the write, else
 * `session:<8>…`; inside `NoTooltips`, the new issue page's word for an agent nothing names),
 * with its running state from the registry and a link to its live conversation. A session is
 * drawn, and named, by this module's session half (`SessionName.tsx`, which says why it is a
 * module of its own). The two own the SPA's use of the contracts naming functions; the
 * reference short form in `routes.ts` is the one other reader, and it does not show an agent.
 * The root `biome.json` restricts those imports in `web/src`. It also restricts `AGENT_LIVE_PATH`
 * from `app-route-paths.ts`: `app.tsx` mounts the route, `page-routes.ts` matches it, and
 * `SessionName.tsx` builds links to it. Lint misses namespace member use, so review the hits
 * from this search at the repository root:
 *
 *     rg -n --glob '!*.test.*' 'liveDotBg|offlineDotBorder|stalledDotBorder|unknownDotBorder|/live`|AGENT_LIVE_PATH|actorAttribution|actorLabel|actorName|sessionLabel|shortSessionId|session_title' packages/dispatch/web/src
 */

/** No registry title at all: what an agent is named by before the registry answers, or where
 *  no registry is read (`actorLabelText`). */
const NO_TITLES: RegistryTitles = { title: () => undefined, titles: new Map() };

/** `AgentText.label`'s words for an agent, by the titles `registry` holds: its name, with the
 *  agent a person's act was made through, then its attribution. */
function labelText(ref: AgentRef, registry: RegistryTitles): string {
  const { attribution, name } = resolveAgent(ref, registry);
  // The same name `AgentName` draws, the agent an act was made through included, so a title
  // or an aria-label never says a person wrote what their agent wrote for them.
  const acted =
    "actor" in ref && ref.actor.kind === "user" ? actorActText(name, ref.actor.act) : name;
  return `${acted}${attribution}`;
}

type AgentSubject =
  | { actor: Actor; sessionId?: never; storedTitle?: never }
  | { actor?: never; sessionId: string; storedTitle: string | undefined };

type AgentNameProps = AgentSubject &
  AgentVariant & {
    /** Inside `NoTooltips`, names a person as the new issue page names an author
     *  (`AgentText.author`): an act made through a session names the agent by what it is.
     *  A session is named as an author is in every form there, with or without `author`.
     *  Everywhere else it changes nothing. */
    author?: boolean;
    className?: string;
    /** Inside a sentence: the link keeps its line box (`.dispatch-inline-link`, `styles.css`). */
    inline?: boolean;
    /** Whether a session's state mark follows its name instead of leading it: a byline that
     *  already draws the agent's avatar beside the name passes it, so agent names and person
     *  names start on the same column (`SessionName.tsx`; step 9's review, visual issue a #7). */
    markAfterName?: boolean;
    /** A compact writer keeps the start of its name and omits the complete key suffix when the
     *  full name cannot fit. Other one-line hosts keep their whole-key behaviour. */
    omitKeyWhenTight?: boolean;
    /** Whether the host draws the name on one line and cuts what does not fit (`SessionName`'s
     *  `oneLine`): the name then keeps the issue key its title ends in whole, and gives way in
     *  its role's words. */
    oneLine?: boolean;
    /** Whether the run a one-line host cuts carries the whole name as its tooltip (the design's
     *  Part 5, 21.2 rule 4: a cut line gives back what it cut): the Inbox's phone rows pass it.
     *  Off by default, so every surface of `main` keeps the titles `main` sets. */
    oneLineTitle?: boolean;
    /** Whether the run a one-line host cuts ends after a whole word (`SessionName`'s
     *  `wholeWords`): the turn line's Asked-of chip passes it, through `AskAgent`
     *  (`ask-body/AskTurnLine.tsx`). */
    wholeWords?: boolean;
    /** The words the session's state mark says, where its host words them (`AgentStateWords`):
     *  the issue page's box, on its target line and in its picker's agent rows
     *  (`RefPickerWords.marks`). With none, the mark's own (`SessionName.tsx`'s `STATE_WORDS`). */
    stateWords?: AgentStateWords;
    /** Outside `NoTooltips`, the word a session with no title is drawn by in place of its short
     *  id (`session:<8>…`), which names nobody: the ask card's "An agent" (the design's Part 2,
     *  9.2 row 4). Its whole id stays its tooltip. Without it the short id is drawn, as today. */
    unnamedAs?: string;
  };

/** What becomes of a message sent to an unresponsive session: the Agents page's words, which the
 *  Inbox's compose dialog also draws beside such a recipient before Send. */
export const UNRESPONSIVE_KEEPS_MESSAGES = "messages sent to it are stored until it answers";

/**
 * The visible mark beside an unresponsive session on a surface that lists sessions (the Agents
 * page's row, its live conversation's header). The state mark alone is a ring a reader must
 * hover to read, and this state is the one a person has to act on - wait for the session, or
 * decide it is lost - so it is also said in words, with the heartbeat it was last seen at.
 * Renders nothing for any other state, so a page of running sessions stays quiet.
 */
export function AgentUnresponsiveNote({
  className,
  lastSeen,
  state,
}: {
  className?: string;
  lastSeen: number | undefined;
  state: AgentState;
}): ReactNode {
  const tooltips = useTooltips();
  if (state !== "unresponsive") {
    return null;
  }
  const seen = lastSeen === undefined ? undefined : new Date(lastSeen).toISOString();
  return (
    <span
      // Inside `NoTooltips` the words are the new issue page's warning, its waiting orange,
      // and the note narrows to its line rather than keep its width, since it holds the
      // heartbeat's instant, a value that wraps there.
      className={`${className === undefined ? "" : `${className} `}${tooltips ? "shrink-0" : "min-w-0 max-w-full"} text-xs ${tooltips ? inlineWarningText : pageStateText.waiting}`}
      data-testid="agent-unresponsive"
      title={
        tooltips
          ? `This session has missed its heartbeats${seen === undefined ? "" : ` since ${new Date(seen).toLocaleString()}`}. It has not ended: it keeps its roles and claims, and ${UNRESPONSIVE_KEEPS_MESSAGES}.`
          : undefined
      }
    >
      Unresponsive
      {seen === undefined ? null : (
        <>
          {" "}
          · seen <Timestamp at={seen} />
        </>
      )}
    </span>
  );
}

/**
 * An agent, as every place in the app shows one. A `user` or `system` actor is its id as plain
 * text (inside the host's control, for `kind="control"`) and reads no registry; a person an
 * agent acted for also carries that agent (`actorActText`). A session renders in one
 * `<span data-agent-name data-agent-state>`: its state mark, its name, and its attribution.
 */
export function AgentName(props: AgentNameProps): ReactNode {
  const page = usePageWords();
  // The session `SessionAgentName` draws: the bare id the host gave, or its session actor.
  let subject: Parameters<typeof SessionAgentName>[0]["subject"];
  if (props.sessionId !== undefined) {
    subject = { sessionId: props.sessionId, storedTitle: props.storedTitle };
  } else {
    const { actor } = props;
    if (!isSessionActor(actor)) {
      // An act an agent made for its person is recorded as the person's, so the person's name
      // carries the agent beside it, by the one rule every reader of an act follows.
      const text = actor.kind === "user" ? actorActText(actor.id, actor.act) : actor.id;
      const name =
        page === null ? text : markedPersonName(actor, props.author === true, text, page);
      const named = props.kind === "control" ? props.control(name) : name;
      return props.className === undefined ? (
        named
      ) : (
        <span className={props.className}>{named}</span>
      );
    }
    subject = { actor };
  }
  return (
    <SessionAgentName
      className={props.className}
      inline={props.inline}
      markAfterName={props.markAfterName}
      omitKeyWhenTight={props.omitKeyWhenTight}
      oneLine={props.oneLine}
      oneLineTitle={props.oneLineTitle}
      stateWords={props.stateWords}
      subject={subject}
      unnamedAs={props.unnamedAs}
      wholeWords={props.wholeWords}
      variant={props}
    />
  );
}

/** A Conversation avatar's initials: the first grapheme of each of the first two words of an
 *  agent's name (never its attribution), so an emoji, a flag or an accented letter stays whole.
 *  With `passOverEmoji` an emoji names no initial: a word that begins with no letter and no digit
 *  is passed over while the name holds one that does ("🦉 ARCH: …" is "AT", where it is "🦉A"
 *  without), and a name of emoji alone keeps its first two whole. Off by default, so every avatar
 *  of `main` keeps its initials. */
function agentInitials(name: string, passOverEmoji: boolean): string {
  const words = name.split(/\s+/).filter(Boolean);
  const lettered = passOverEmoji
    ? words.filter((word) => /[\p{L}\p{N}]/u.test(firstGrapheme(word)))
    : [];
  return (lettered.length > 0 ? lettered : words)
    .slice(0, 2)
    .map((part) => firstGrapheme(part).toUpperCase())
    .join("");
}

export interface AgentText {
  /** The same session labels from the client's registry, without holding a name or starting a
   *  read (`useCachedAgentText`). Candidate lists use these before filtering; drawn and addressed
   *  parties hold their own names. */
  readonly cached: Pick<AgentText, "author" | "label" | "sessionShown" | "sessionText">;
  /** The naming generation the other methods hold names in, compared by identity: a new value at
   *  each change of `useAgentText`'s sources or of `DraftNaming` and at each route change, and the
   *  same across the registry's polls. A memo that keeps a method across polls depends on it, so
   *  what it keeps calls the method again in each generation, which holds its names in the page's
   *  set again (`one-line.ts`'s `useNamedActorsAuthor`). */
  readonly generation: unknown;
  /** Who wrote a thing, as the new issue page names an author.
   *  Inside `NoTooltips`: a session as `sessionShown` names it there (by its registry title, else
   *  the title stamped on its write, else the page's word for an agent nothing names, and never by
   *  its short id); a person by their login, with an act made through a session named by what it
   *  is; and the page's words for no actor. Everywhere else: an actor as `label` names it, a
   *  session nothing names by `unnamedAs` where the caller gives it (`UNNAMED_AGENT`), and no
   *  actor as "". */
  author(actor: Actor | undefined, unnamedAs?: string): string;
  /** The full label: name plus ` (for <owner>)` / ` (as ns/name)`. The name is `main`'s on every
   *  surface (`resolveAgent`): inside `NoTooltips` too, a session nothing names is its short id,
   *  not the page's word that `AgentName` draws there. A caller that draws a card hands
   *  `unnamedAs`, the word that stands in place of a short id there, so a name taken from the
   *  cache says what the drawn name says (`ask-body/ask-agent.tsx`; step 9's review, fix 25). */
  label(actor: Actor, unnamedAs?: string): string;
  /** An `AgentPart` as text: a text part as is, an agent part as `label` spells it, which is the
   *  rule `AgentParts` draws it by everywhere but inside `NoTooltips`. */
  part(part: AgentPart): string;
  /** A bare session id's name: its registry title, else `storedTitle`, else its short id, on every
   *  surface. The mention composer stores it as a mention's `@` text, where the short id still
   *  names the session and the page's word for an agent nothing names would name nobody. */
  sessionText(sessionId: string, storedTitle: string | undefined): string;
  /** A bare session id's name as `AgentName` draws it on this surface (`drawnSessionName`), for a
   *  sentence a reader takes beside the drawn name, such as a dialog's question or a screen
   *  reader's words: everywhere but inside `NoTooltips` it is `sessionText`; inside, its registry
   *  title, else `storedTitle`, else the page's word for an agent nothing names, and never its
   *  short id. Never for text that is stored or sent: that is `sessionText`. */
  sessionShown(sessionId: string, storedTitle: string | undefined): string;
  /** The Conversation avatar's initials (`agentInitials`), passing over a leading emoji where the
   *  caller asks for it (`passOverEmoji`). */
  initials(actor: Actor, options?: { passOverEmoji?: boolean }): string;
  /** Whether `actor` is a session nothing names: no registry title and none stamped on its
   *  write, so `label` would spell it `session:<8>…`, an address that names nobody. A byline's
   *  avatar draws the neutral agent glyph for one rather than the first letter of that address
   *  (the design's Part 2, 9.2 row 4). */
  unnamedSession(actor: Actor): boolean;
}

/**
 * `AgentText.label` for a caller that reads no agent registry, such as a pure model: the label
 * `useAgentText` spells before the registry has answered, or with no registry. A person by login,
 * with the agent an act was made through; a session by the title stamped on its write, else its
 * short id (`session:<8>…`); and the attribution after either. Where the registry lists a session
 * under a title, `label` names it by that title and this does not. Where the caller gives
 * `unnamedAs`, a session nothing names is that word in place of its short id (`UNNAMED_AGENT`).
 */
export function actorLabelText(actor: Actor, unnamedAs?: string): string {
  return orUnnamed(actor, labelText({ actor }, NO_TITLES), unnamedAs);
}

/** The word for a session nothing names, in place of its short id `session:<8>…`, which names
 *  nobody (the design's Part 2, 9.2 row 4; root R22), where a host asks for it: the `unnamedAs`
 *  of `AgentName`, `AskResolutionLine`, `AgentText.label` and `author`, and `actorLabelText`.
 *  Without it every surface keeps `main`'s short id. */
export const UNNAMED_AGENT = "An agent";

/** `text`, a label of `actor`, or `unnamedAs` in its place where the caller gives one and
 *  `actor` is a session nothing names. */
function orUnnamed(actor: Actor, text: string, unnamedAs: string | undefined): string {
  return unnamedAs !== undefined && isSessionActor(actor) && namesNobody(actor.id, text)
    ? unnamedAs
    : text;
}

/** `AgentText.author` inside `NoTooltips`: a session as `drawnSessionName` names it there, a
 *  person as `personAuthor` does, and no actor by the page's words for an author nobody
 *  recorded. */
function authorName(actor: Actor | undefined, registry: RegistryTitles, words: PageWords): string {
  if (actor === undefined) return words.CONTROL_LABELS.unknown_author;
  if (!isSessionActor(actor)) {
    const { login, through } = personAuthor(actor, words);
    return `${login}${through}`;
  }
  return drawnSessionName({ actor }, registry, words).name;
}

/** A person, or Dispatch itself, as an author: by login, with the agent an act was made through
 *  named by what it is rather than by its session's id (`actorActText` names the id). `through`
 *  is what follows the login for an act made through a session, in the page's own words, and
 *  empty for any other act. */
function personAuthor(
  actor: Actor,
  words: PageWords
): { readonly login: string; readonly through: string } {
  const session = actor.act?.session;
  return session === undefined || session === ""
    ? { login: actorActText(actor.id, actor.act), through: "" }
    : { login: actor.id, through: `, acting through ${words.AUTHOR_KIND_WORDS.agent}` };
}

/** A person's or Dispatch's name inside `NoTooltips`, with its marks:
 *  the login is a name somebody was given, and what the page says after an author's login of
 *  an act made through a session is the page's own. `text` is the name as `main` draws it. The
 *  login is a value, so it breaks anywhere and never widens its host, as a session's name does
 *  (`AGENT_SPAN_CLASS`). */
function markedPersonName(
  actor: Actor,
  author: boolean,
  text: string,
  words: PageWords
): ReactNode {
  if (!author) {
    return (
      <span className={AGENT_SPAN_CLASS} {...words.authorText}>
        {text}
      </span>
    );
  }
  const { login, through } = personAuthor(actor, words);
  return (
    <>
      <span className={AGENT_SPAN_CLASS} {...words.authorText}>
        {login}
      </span>
      {through === "" ? null : <span {...words.pageChrome}>{through}</span>}
    </>
  );
}

/**
 * An agent's name as plain text, for the places that can hold only a string: an `aria-label` or
 * `title`, `document.title`, a confirmation dialog's sentence, the composer's `@Title` mention
 * text and its notices, a clipboard value, the Inbox empty state. Never a visible name in a
 * byline, chip, heading or sentence: that is `AgentName`. `label`, `part` and `sessionText` spell
 * a name by the rule `AgentName` draws by outside `NoTooltips`, on every surface, so text that is
 * stored or sent names the same session wherever it was written; `sessionShown` and `author` say
 * what `AgentName` draws on the surface they are read on. Each source is a stable input to the
 * text that names agents, compared by identity like a memo dependency. A changed source starts a
 * naming generation, so removed names release their holds and memoized text recollects once.
 * Use primitive values or stable query answers, never a fresh container on every render.
 *
 * Reads the registry titles the client already holds and fetches nothing itself; each session a
 * name resolves goes into the page's set after commit (`useAgentTitles`), so its title stays
 * current. `cached` formats candidates and event-time labels without registering them; a caller
 * that reads `cached` alone takes `useCachedAgentText`, which makes no naming generation.
 */
export function useAgentText(...sources: readonly [unknown, ...unknown[]]): AgentText {
  const { name, registry } = useAgentTitles(...sources);
  const cached = useCachedLabels(registry);
  // Each method names in this generation what it resolves, then answers by the rule `cached`
  // answers by (`labelText` for a label of any reference), so each label has its one rule.
  return useMemo(() => {
    const nameRef = (ref: AgentRef) => {
      if (!("actor" in ref)) name(ref.sessionId);
      else if (isSessionActor(ref.actor)) name(ref.actor.id);
    };
    const label = (ref: AgentRef) => {
      nameRef(ref);
      return labelText(ref, registry);
    };
    return {
      cached,
      generation: name,
      author: (actor: Actor | undefined, unnamedAs?: string) => {
        if (actor !== undefined) nameRef({ actor });
        return cached.author(actor, unnamedAs);
      },
      initials: (actor: Actor, options?: { passOverEmoji?: boolean }) => {
        nameRef({ actor });
        return agentInitials(
          resolveAgent({ actor }, registry).name,
          options?.passOverEmoji === true
        );
      },
      label: (actor: Actor, unnamedAs?: string) => {
        nameRef({ actor });
        return cached.label(actor, unnamedAs);
      },
      unnamedSession: (actor: Actor) =>
        isSessionActor(actor) && namesNobody(actor.id, label({ actor })),
      part: (part: AgentPart) => (typeof part === "string" ? part : label(part)),
      sessionShown: (sessionId: string, storedTitle: string | undefined) => {
        name(sessionId);
        return cached.sessionShown(sessionId, storedTitle);
      },
      sessionText: (sessionId: string, storedTitle: string | undefined) => {
        name(sessionId);
        return cached.sessionText(sessionId, storedTitle);
      },
    };
  }, [cached, name, registry]);
}

/**
 * `AgentText.cached` alone, for a caller that labels candidates or event-time parties and draws
 * none of them as a name it keeps current: it reads the page's titles (`useRegistryTitles`) and
 * makes no naming generation, so it holds no name in the page's set, starts no read, and gives a
 * route change no reader to wait for.
 */
export function useCachedAgentText(): AgentText["cached"] {
  return useCachedLabels(useRegistryTitles());
}

/** `AgentText.cached` by the titles `registry` holds, in the words of the page it is drawn on. */
function useCachedLabels(registry: RegistryTitles): AgentText["cached"] {
  const page = usePageWords();
  return useMemo<AgentText["cached"]>(() => {
    const named = (actor: Actor, unnamedAs?: string) =>
      orUnnamed(actor, labelText({ actor }, registry), unnamedAs);
    return {
      author: (actor, unnamedAs) =>
        page === null
          ? actor === undefined
            ? ""
            : named(actor, unnamedAs)
          : authorName(actor, registry, page),
      label: named,
      sessionShown: (sessionId, storedTitle) =>
        drawnSessionName({ sessionId, storedTitle }, registry, page).name,
      sessionText: (sessionId, storedTitle) =>
        resolveAgent({ sessionId, storedTitle }, registry).name,
    };
  }, [page, registry]);
}

/** The text before and after a resolution's actor. A withdrawal is the close of the ask's issue,
 *  so it names the closer: `Withdrawn when <agent> closed the issue`. A decline is the person's
 *  own act, so it says what they did: `<agent> declined to answer`. Else `<Verb> by <agent>`, the
 *  delete of the ask's document among them: `Withdrawn: its document was deleted by <agent>`. */
function resolutionFrame(resolution: AskResolution): readonly [before: string, after: string] {
  if (resolution.kind === "withdrawn") return ["Withdrawn when ", " closed the issue"];
  if (resolution.kind === "declined") return ["", " declined to answer"];
  return [`${askResolutionBadge(resolution)} by `, ""];
}

/** `Resolved by <agent>` / `Retracted by <agent>` / `Withdrawn when <agent> closed the issue` /
 *  `Withdrawn: its document was deleted by <agent>` /
 *  `<agent> declined to answer`: the actor sentence of a resolution, for callers that render its
 *  reason (`askResolutionReason`) with their own markup. `agent="static"` names the agent
 *  without its link, for a host that is itself one control (a listbox option). `unnamedAs` is
 *  the host's word for a session with no title, which the sentence names it by in place of its
 *  short id, as the host's byline names it (`ask-body/ask-agent.tsx`; root R22). */
export function AskResolutionLine({
  agent,
  resolution,
  unnamedAs,
}: {
  agent?: "link" | "static";
  resolution: AskResolution;
  unnamedAs?: string;
}): ReactNode {
  const [before, after] = resolutionFrame(resolution);
  return (
    <>
      {before}
      <AgentName actor={resolution.actor} inline kind={agent} unnamedAs={unnamedAs} />
      {after}
    </>
  );
}

/**
 * A sentence that names agents, kept as parts until it is rendered: text, or an agent that
 * `AgentParts` draws through `AgentName`. A builder that describes an event returns these, so
 * the agent keeps its identity (its current name, state and live link) instead of being
 * flattened into a label. A role address is text; only a recorded session is an agent part.
 */
export type AgentPart = string | AgentRef;

/** Draws `AgentPart`s in a line of text: each text part as is (or through `text`, which the
 *  host uses to mark up its own text), each agent part as an inline `AgentName`. */
export function AgentParts({
  parts,
  text,
}: {
  parts: readonly AgentPart[];
  text?: (part: string, index: number) => ReactNode;
}): ReactNode {
  return parts.map((part, index) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: the parts are one fixed sentence, in order.
    <Fragment key={index}>
      {typeof part === "string" ? (
        text === undefined ? (
          part
        ) : (
          text(part, index)
        )
      ) : (
        <AgentName {...part} inline />
      )}
    </Fragment>
  ));
}

/** `Resolved by <agent>` / `Retracted by <agent>` / `Withdrawn when <agent> closed the issue` /
 *  `<agent> declined to answer` as `AgentPart`s, for the description builders (the activity and
 *  event descriptions). The reason is no part of it: it is the resolver's own stored text, which
 *  a builder adds as a part the one reader draws (`askResolutionReason`, `SentenceParts`). */
export function askResolutionParts(resolution: AskResolution): AgentPart[] {
  const [before, after] = resolutionFrame(resolution);
  return [before, { actor: resolution.actor }, after];
}
