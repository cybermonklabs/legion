import type { Actor } from "@legion/contracts";
import {
  actorAttribution,
  actorName,
  sessionLabel,
  shortSessionId,
} from "@legion/contracts/actor-label";
import { Icon } from "@legion/design/ui";
import type { MouseEventHandler, ReactNode } from "react";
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

type SessionActor = Actor & { kind: "session" };

export function isSessionActor(actor: Actor): actor is SessionActor {
  return actor.kind === "session";
}

export type AgentRef = { actor: Actor } | { sessionId: string; storedTitle: string | undefined };

type SessionRef = { actor: SessionActor } | { sessionId: string; storedTitle: string | undefined };

interface ResolvedAgent {
  readonly sessionId: string | undefined;
  readonly name: string;
  readonly attribution: string;
}

export type RegistryTitles = Pick<AgentRegistry, "title" | "titles">;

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

export function sessionTitle(ref: SessionRef, registry: RegistryTitles): string | undefined {
  const sessionId = "actor" in ref ? ref.actor.id : ref.sessionId;
  const storedTitle = "actor" in ref ? ref.actor.origin?.session_title : ref.storedTitle;
  return (registry.title(sessionId) ?? storedTitle?.trim()) || undefined;
}

export function drawnSessionName(
  ref: SessionRef,
  registry: RegistryTitles,
  words: PageWords | null
): { readonly name: string; readonly unnamed: boolean } {
  if (words === null) return { name: resolveAgent(ref, registry).name, unnamed: false };
  const title = sessionTitle(ref, registry);
  return title === undefined
    ? { name: words.CONTROL_LABELS.unnamed_author, unnamed: true }
    : { name: title, unnamed: false };
}

export type AgentVariant =
  | {
      kind?: "link" | "static";
      children?: never;
      onNavigate?: MouseEventHandler<HTMLAnchorElement>;
      replace?: boolean;
    }
  | {
      kind: "control";
      children: (name: ReactNode) => ReactNode;
      onNavigate?: never;
      replace?: never;
    };

const LINK_CLASS = `rounded outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`;

const PAGE_LINK_CLASS = `rounded outline-none focus-visible:ring-2 ${focusVisibleRing} ${pageInkText} underline`;

const MARK_CLASS = "mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle";

export const AGENT_SPAN_CLASS = "min-w-0 [overflow-wrap:anywhere]";

const STATE_MARK_CLASS: Record<AgentState, string> = {
  "not-running": `${MARK_CLASS} border-2 border-solid ${offlineDotBorder}`,
  running: `${MARK_CLASS} ${liveDotBg}`,
  suspended: `${MARK_CLASS} border-2 border-dashed ${stalledDotBorder}`,
  unknown: `${MARK_CLASS} border border-dashed ${unknownDotBorder}`,
  unresponsive: `${MARK_CLASS} border-2 border-solid ${stalledDotBorder}`,
};

const PAGE_STATE_MARK_CLASS: Record<AgentState, string> = {
  "not-running": `${MARK_CLASS} border-2 border-solid border-page-not-run`,
  running: `${MARK_CLASS} ${pageSegmentDoneBg}`,
  suspended: `${MARK_CLASS} border-2 border-dashed border-page-waiting`,
  unknown: `${MARK_CLASS} border border-dashed border-page-not-run`,
  unresponsive: `${MARK_CLASS} border-2 border-solid border-page-waiting`,
};

const STATE_LABEL: Record<AgentState, string> = {
  "not-running": "Not running",
  running: "Running",
  suspended: "Suspended",
  unknown: "Running state unknown",
  unresponsive: "Unresponsive",
};

const STATE_NOTE: Record<AgentState, string> = {
  "not-running": "",
  running: "",
  suspended: " · a message sent to it is stored and wakes it",
  unknown: "",
  unresponsive:
    " · it has missed its heartbeats without ending: it keeps its roles and claims, and messages are stored for it",
};

export interface AgentStateWords {
  readonly labels: Readonly<Record<AgentState, string>>;
  readonly notes: Readonly<Record<AgentState, string>>;
  readonly seen: string;
}

const STATE_WORDS: AgentStateWords = { labels: STATE_LABEL, notes: STATE_NOTE, seen: " · seen " };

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
  const seen =
    (state === "running" || state === "unresponsive") && lastSeen !== undefined
      ? relativeTimeLabel(new Date(lastSeen), Date.now())
      : undefined;
  const reading = `${words.labels[state]}${seen === undefined ? "" : `${words.seen}${seen}`}${words.notes[state]}`;
  return (
    <span
      aria-label={tooltips ? words.labels[state] : reading}
      className={(tooltips ? STATE_MARK_CLASS : PAGE_STATE_MARK_CLASS)[state]}
      role="img"
      title={tooltips ? reading : undefined}
    />
  );
}

export function SessionAgentName({
  className,
  inline,
  state: subjectState,
  stateWords,
  subject,
  variant,
}: {
  className: string | undefined;
  inline: boolean | undefined;
  state?: AgentState | undefined;
  stateWords?: AgentStateWords;
  subject: SessionRef;
  variant: AgentVariant;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const registry = useAgentRegistry({
    sessions: ["actor" in subject ? subject.actor.id : subject.sessionId],
  });
  const { attribution, sessionId } = resolveAgent(subject, registry);
  const { name, unnamed } = drawnSessionName(subject, registry, page);
  const fallbackMark = unnamed ? page?.pageChrome : undefined;
  const shownName = fallbackMark === undefined ? name : <span {...fallbackMark}>{name}</span>;
  const state = subjectState ?? registry.state(sessionId);
  const linkClass = tooltips ? LINK_CLASS : PAGE_LINK_CLASS;
  const to = buildAgentLivePath({ left: sessionId, right: null });

  let named: ReactNode;
  let liveLink: ReactNode = null;
  if (variant.kind === "control") {
    named = variant.children(shownName);
    const openLabel = `Open live conversation with ${name}${attribution}`;
    liveLink = (
      <WorkspaceLink
        aria-label={openLabel}
        className={`ml-1 px-1 ${linkClass}`}
        title={tooltips ? openLabel : undefined}
        to={to}
      >
        <span className="inline-flex align-text-bottom">
          <Icon name="arrow-up-right" />
        </span>
      </WorkspaceLink>
    );
  } else if (variant.kind === "static") {
    named = shownName;
  } else {
    named = (
      <WorkspaceLink
        className={inline ? `${linkClass} dispatch-inline-link underline` : linkClass}
        onClick={variant.onNavigate}
        replace={variant.replace === true}
        to={to}
      >
        {shownName}
      </WorkspaceLink>
    );
  }

  return (
    <span
      className={className === undefined ? AGENT_SPAN_CLASS : `${AGENT_SPAN_CLASS} ${className}`}
      data-agent-name={sessionId}
      data-agent-state={state}
      title={tooltips && name === shortSessionId(sessionId) ? sessionId : undefined}
      {...(fallbackMark === undefined ? page?.authorText : undefined)}
    >
      <AgentStateMark lastSeen={registry.lastSeen(sessionId)} state={state} words={stateWords} />
      {named}
      {attribution === "" ? null : (
        <span
          data-agent-attribution=""
          {...(fallbackMark === undefined ? undefined : page?.authorText)}
        >
          {attribution}
        </span>
      )}
      {liveLink}
    </span>
  );
}
