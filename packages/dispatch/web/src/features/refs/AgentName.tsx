import { actorActText, shortSessionId } from "@legion/contracts/actor-label";
import { firstGrapheme } from "@legion/contracts/text-cut";
import type { PersonValue } from "@legion/design/components/forms/types";
import { useTooltips } from "@legion/design/components/surface";
import { inlineWarningText } from "@legion/design/theme/classes";
import { Fragment, type ReactNode, useContext, useMemo } from "react";
import { UNSAFE_LocationContext, UNSAFE_NavigationContext } from "react-router-dom";
import type { Actor, AskResolution } from "../../api/types";
import { agentLiveStatusValue, personValue } from "../../components/form-adapters";
import { type PageWords, usePageWords } from "../../components/tooltips";
import { pageStateText } from "../../theme/classes";
import { askResolutionBadge } from "./actor";
import { type AgentRegistry, type AgentState, useAgentRegistry } from "./agent-registry";
import { isPlainClick, opensInThisTab } from "./picture-lightbox";
import { relativeTimeLabel } from "./relative-time";
import {
  AGENT_SPAN_CLASS,
  AgentControlNamingIs,
  type AgentRef,
  type AgentStateWords,
  type AgentVariant,
  agentLiveHref,
  drawnSessionName,
  isSessionActor,
  markedSessionName,
  type RegistryTitles,
  resolveAgent,
  SessionAgentControl,
  SessionAgentName,
  STATE_WORDS,
  useAgentControlNaming,
} from "./SessionName";
import { Timestamp } from "./Timestamp";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "./WorkspaceLink";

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
    /** The words the session's state mark says, where its host words them (`AgentStateWords`):
     *  the issue page's box, on its target line and in its picker's agent rows
     *  (`RefPickerWords.marks`). With none, the mark's own (`SessionName.tsx`'s `STATE_WORDS`). */
    stateWords?: AgentStateWords;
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
 * text and reads no registry; a person an agent acted for also carries that agent
 * (`actorActText`). A session renders in one `<span data-agent-name data-agent-state>`: its state
 * mark, its name, and its attribution. A host that keeps its own control around the name draws
 * `AgentControl` instead.
 */
export function AgentName(props: AgentNameProps): ReactNode {
  const page = usePageWords();
  if (props.sessionId !== undefined) {
    return (
      <SessionAgentName
        className={props.className}
        inline={props.inline}
        stateWords={props.stateWords}
        subject={{ sessionId: props.sessionId, storedTitle: props.storedTitle }}
        variant={props}
      />
    );
  }
  const { actor } = props;
  if (!isSessionActor(actor)) {
    const name = personName(actor, props.author === true, page);
    return props.className === undefined ? name : <span className={props.className}>{name}</span>;
  }
  return (
    <SessionAgentName
      className={props.className}
      inline={props.inline}
      stateWords={props.stateWords}
      subject={{ actor }}
      variant={props}
    />
  );
}

/**
 * An agent around its host's own control: the host draws its control as `children`, with
 * `AgentControlName` inside it where the name goes, and keeps the control's own element, class,
 * ref, events and accessible name. A session is drawn as `AgentName` draws it, in one
 * `<span data-agent-name data-agent-state>` with the host's control in the name's place: its
 * state mark, the host's control, then its attribution and the separate link to its live
 * conversation, both outside the control (`SessionAgentControl`). A `user` or `system` actor is
 * the host's control alone, inside a span of `className` where one is given, named as
 * `AgentName` names it, with no state, attribution or live link, and reads no registry.
 */
export function AgentControl({
  author = false,
  children,
  className,
  stateWords,
  subject,
}: {
  /** As `AgentName`'s `author`. */
  author?: boolean;
  /** The host's control, with `AgentControlName` inside it. */
  children: ReactNode;
  className?: string;
  /** As `AgentName`'s `stateWords`. */
  stateWords?: AgentStateWords;
  subject: AgentRef;
}): ReactNode {
  if ("sessionId" in subject) {
    return (
      <SessionAgentControl className={className} stateWords={stateWords} subject={subject}>
        {children}
      </SessionAgentControl>
    );
  }
  const { actor } = subject;
  if (!isSessionActor(actor)) {
    const named = (
      <AgentControlNamingIs naming={{ actor, author, kind: "person" }}>
        {children}
      </AgentControlNamingIs>
    );
    return className === undefined ? named : <span className={className}>{named}</span>;
  }
  return (
    <SessionAgentControl className={className} stateWords={stateWords} subject={{ actor }}>
      {children}
    </SessionAgentControl>
  );
}

/** The name of the agent of the `AgentControl` around it, inside the host's control there: a
 *  session's or a person's as `AgentName` draws it, with its marks inside `NoTooltips`. */
export function AgentControlName(): ReactNode {
  const naming = useAgentControlNaming();
  const page = usePageWords();
  return naming.kind === "session"
    ? markedSessionName(naming.name, naming.mark)
    : personName(naming.actor, naming.author, page);
}

/** A person's or Dispatch's name as `AgentName` draws it: its id, and inside `NoTooltips`
 *  (`page`) its marks (`markedPersonName`). */
function personName(actor: Actor, author: boolean, page: PageWords | null): ReactNode {
  // An act an agent made for its person is recorded as the person's, so the person's name
  // carries the agent beside it, by the one rule every reader of an act follows.
  const text = actor.kind === "user" ? actorActText(actor.id, actor.act) : actor.id;
  return page === null ? text : markedPersonName(actor, author, text, page);
}

/** A Conversation avatar's initials: the first grapheme of each of the first two words in the
 *  agent's name (never its attribution). */
function agentInitials(name: string): string {
  return name
    .split(/\s+/)
    .filter(Boolean)
    .slice(0, 2)
    .map((part) => firstGrapheme(part).toUpperCase())
    .join("");
}

export interface AgentText {
  /** Who wrote a thing, as the new issue page names an author.
   *  Inside `NoTooltips`: a session as `sessionShown` names it there (by its registry title, else
   *  the title stamped on its write, else the page's word for an agent nothing names, and never by
   *  its short id); a person by their login, with an act made through a session named by what it
   *  is; and the page's words for no actor. Everywhere else: an actor as `label` names it, and no
   *  actor as "". */
  author(actor: Actor | undefined): string;
  /** The full label: name plus ` (for <owner>)` / ` (as ns/name)`. The name is `main`'s on every
   *  surface (`resolveAgent`): inside `NoTooltips` too, a session nothing names is its short id,
   *  not the page's word that `AgentName` draws there. */
  label(actor: Actor): string;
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
  /** The Conversation avatar's initials (`agentInitials`). */
  initials(actor: Actor): string;
}

/**
 * `AgentText.label` for a caller that reads no agent registry, such as a pure model: the label
 * `useAgentText` spells before the registry has answered, or with no registry. A person by login,
 * with the agent an act was made through; a session by the title stamped on its write, else its
 * short id (`session:<8>…`); and the attribution after either. Where the registry lists a session
 * under a title, `label` names it by that title and this does not.
 */
export function actorLabelText(actor: Actor): string {
  return labelText({ actor }, NO_TITLES);
}

/** `AgentText.author` inside `NoTooltips`: a session as `drawnSessionName` names it there, a
 *  person as `personAuthor` does, and no actor by the page's words for an author nobody
 *  recorded. */
function authorName(actor: Actor | undefined, registry: AgentRegistry, words: PageWords): string {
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
 * what `AgentName` draws on the surface they are read on. Reads the registry titles the cache
 * already holds and fetches nothing itself.
 */
export function useAgentText(): AgentText {
  const registry = useAgentRegistry(false);
  const page = usePageWords();
  return useMemo(() => {
    const label = (ref: AgentRef) => labelText(ref, registry);
    return {
      author: (actor: Actor | undefined) =>
        page !== null
          ? authorName(actor, registry, page)
          : actor === undefined
            ? ""
            : label({ actor }),
      initials: (actor: Actor) => agentInitials(resolveAgent({ actor }, registry).name),
      label: (actor: Actor) => label({ actor }),
      part: (part: AgentPart) => (typeof part === "string" ? part : label(part)),
      sessionShown: (sessionId: string, storedTitle: string | undefined) =>
        drawnSessionName({ sessionId, storedTitle }, registry, page).name,
      sessionText: (sessionId: string, storedTitle: string | undefined) =>
        resolveAgent({ sessionId, storedTitle }, registry).name,
    };
  }, [page, registry]);
}

/** The same resolved identity as AgentName, supplied as typed data to foundation compositions.
 *  `disclosure` makes the name the trigger of the panel its host opens around it (`PanelRoot`);
 *  a session's live conversation is then the separate link `AgentControl` draws beside its
 *  host's control, named by the same words. */
export function useAgentPerson(
  actor: Actor | undefined,
  {
    author = false,
    disclosure = false,
    live = true,
    link = true,
    stateWords = STATE_WORDS,
  }: {
    author?: boolean;
    disclosure?: boolean;
    live?: boolean;
    link?: boolean;
    stateWords?: AgentStateWords;
  } = {}
): PersonValue {
  const session = actor !== undefined && isSessionActor(actor);
  const registry = useAgentRegistry(session && live);
  const page = usePageWords();
  const tooltips = useTooltips();
  const workspace = useContext(AgentWorkspaceNavigation);
  const navigation = useContext(UNSAFE_NavigationContext);
  const location = useContext(UNSAFE_LocationContext);
  const href =
    session && link
      ? `${navigation?.basename.replace(/\/$/u, "") ?? ""}${agentLiveHref(actor.id)}`
      : undefined;
  if (actor === undefined) return { kind: "unknown" };
  if (!session) {
    const person = page === null ? undefined : personAuthor(actor, page);
    return {
      ...personValue({
        kind: actor.kind,
        name:
          person === undefined
            ? actor.kind === "user"
              ? actorActText(actor.id, actor.act)
              : actor.id
            : author
              ? person.login
              : `${person.login}${person.through}`,
      }),
      dataAttributes: page?.authorText,
      attribution:
        !author || person === undefined || person.through === ""
          ? undefined
          : { text: person.through, dataAttributes: page?.pageChrome },
      disclosure: disclosure ? {} : undefined,
    };
  }
  const { attribution } = resolveAgent({ actor }, registry);
  const { name, unnamed } = drawnSessionName({ actor }, registry, page);
  const state = registry.state(actor.id);
  const lastSeen = registry.lastSeen(actor.id);
  const seen =
    (state === "running" || state === "unresponsive") && lastSeen !== undefined
      ? relativeTimeLabel(new Date(lastSeen), Date.now())
      : undefined;
  return {
    kind: "agent",
    name,
    href,
    dataAttributes: unnamed ? page?.pageChrome : page?.authorText,
    containerDataAttributes: { "data-agent-name": actor.id, "data-agent-state": state },
    attribution:
      attribution === "" ? undefined : { text: attribution, dataAttributes: page?.authorText },
    disclosure: disclosure
      ? {
          hrefLabel:
            href === undefined ? undefined : `Open live conversation with ${name}${attribution}`,
        }
      : undefined,
    status: live
      ? agentLiveStatusValue(state === "not-running" ? "not_running" : state)
      : undefined,
    statusDescription: live
      ? `${stateWords.labels[state]}${seen === undefined ? "" : `${stateWords.seen}${seen}`}${stateWords.notes[state]}`
      : undefined,
    tooltip: tooltips && name === shortSessionId(actor.id) ? actor.id : undefined,
    onNavigate: (event) => {
      const anchor = event.currentTarget;
      if (
        event.defaultPrevented ||
        !isPlainClick(event.nativeEvent) ||
        !opensInThisTab(anchor) ||
        anchor.origin !== window.location.origin
      )
        return;
      if (openStandaloneAgentPath(workspace, anchor, anchor.pathname, anchor.search, anchor.hash)) {
        event.preventDefault();
        return;
      }
      if (navigation?.navigator == null) return;
      event.preventDefault();
      const to = { pathname: anchor.pathname, search: anchor.search, hash: anchor.hash };
      const current = location?.location;
      const same =
        current?.pathname === to.pathname &&
        current.search === to.search &&
        current.hash === to.hash;
      if (same) navigation.navigator.replace(to);
      else navigation.navigator.push(to);
    },
  };
}

/** The text before and after a resolution's actor. A withdrawal is the close of the ask's issue,
 *  so it names the closer: `Withdrawn when <agent> closed the issue`. A decline is the person's
 *  own act, so it says what they did: `<agent> declined to answer`. Else `<Verb> by <agent>`. */
function resolutionFrame(resolution: AskResolution): readonly [before: string, after: string] {
  if (resolution.kind === "withdrawn") return ["Withdrawn when ", " closed the issue"];
  if (resolution.kind === "declined") return ["", " declined to answer"];
  return [`${askResolutionBadge(resolution)} by `, ""];
}

/** `Resolved by <agent>` / `Retracted by <agent>` / `Withdrawn when <agent> closed the issue` /
 *  `<agent> declined to answer`: the actor sentence of a resolution, for callers that render its
 *  reason (`askResolutionReason`) with their own markup. `agent="static"` names the agent
 *  without its link, for a host that is itself one control (a listbox option). */
export function AskResolutionLine({
  agent,
  resolution,
}: {
  agent?: "link" | "static";
  resolution: AskResolution;
}): ReactNode {
  const [before, after] = resolutionFrame(resolution);
  return (
    <>
      {before}
      <AgentName actor={resolution.actor} inline kind={agent} />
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
