import {
  actorAttribution,
  actorName,
  sessionLabel,
  shortSessionId,
} from "@legion/contracts/actor-label";
import { createContext, type MouseEventHandler, type ReactNode, useContext, useState } from "react";

import type { Actor } from "../../api/types";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { type PageWords, usePageWords, useTooltips } from "../../components/tooltips";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_NAMING_ATTRIBUTE } from "../../lib/timing-contract";
import {
  liveDotBg,
  offlineDotBorder,
  pageSegmentDoneBg,
  stalledDotBorder,
  unknownDotBorder,
} from "../../theme/shell-classes";
import { type AgentRegistry, type AgentState, useRegistrySettled } from "./agent-registry";
import {
  AGENT_SPAN_CLASS,
  BYLINE_LINK_GROUP,
  BYLINE_TAIL_ATTRIBUTE,
  INLINE_LINK_CLASS,
  LINK_CLASS,
  LINK_WORDS_CLASS,
  MARK_CLASS,
  NAME_BOX_CLASS,
  PAGE_LINK_CLASS,
  PAGE_LINK_WORDS_CLASS,
  WRAPPING_NAME_CLASS,
} from "./byline-classes";
import { buildAgentLivePath } from "./page-routes";
import { relativeTimeLabel } from "./relative-time";
import { WorkspaceLink } from "./WorkspaceLink";

export { AGENT_SPAN_CLASS } from "./byline-classes";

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
  | {
      kind?: "link" | "static";
      control?: never;
      onNavigate?: MouseEventHandler<HTMLAnchorElement>;
      replace?: boolean;
    }
  | {
      kind: "control";
      // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
      control: (name: ReactNode) => ReactNode;
      onNavigate?: never;
      replace?: never;
    };

export interface SessionNameBox {
  readonly identifier: string;
  readonly shows: readonly string[];
}

export const BylineCutsLine = createContext(false);

export const SessionNameBoxContext = createContext<SessionNameBox | undefined>(undefined);

const STATE_MARK_CLASS: Record<AgentState, string> = {
  "not-running": `${MARK_CLASS} border-2 border-solid ${offlineDotBorder}`,
  running: `${MARK_CLASS} ${liveDotBg}`,
  unknown: `${MARK_CLASS} border border-dashed ${unknownDotBorder}`,
  unresponsive: `${MARK_CLASS} border-2 border-solid ${stalledDotBorder}`,
};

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

const STATE_NOTE: Record<AgentState, string> = {
  "not-running": "",
  running: "",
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
  const identifier = useInboxOpenElementTiming();
  const { registry, settled } = useRegistrySettled(
    { sessions: ["actor" in subject ? subject.actor.id : subject.sessionId] },
    identifier !== undefined
  );
  const { attribution, sessionId } = resolveAgent(subject, registry);
  const [settledFor, setSettledFor] = useState<string | undefined>(undefined);
  if (identifier !== undefined && settled && settledFor !== sessionId) setSettledFor(sessionId);
  const naming = identifier !== undefined && !settled && settledFor !== sessionId;
  const { name, unnamed } = drawnSessionName(subject, registry, page);
  const fallbackMark = unnamed ? page?.pageChrome : undefined;
  const words = fallbackMark === undefined ? name : <span {...fallbackMark}>{name}</span>;
  const state = subjectState ?? registry.state(sessionId);
  const cuts = useContext(BylineCutsLine);
  const linked = variant.kind !== "static";
  const box: SessionNameBox | undefined =
    identifier === undefined ? undefined : { identifier, shows: [state, name] };
  const shownName =
    box === undefined ? (
      words
    ) : !cuts ? (
      <InboxOpenTextBox className={WRAPPING_NAME_CLASS} {...box}>
        {words}
      </InboxOpenTextBox>
    ) : (
      <InboxOpenTextBox className={NAME_BOX_CLASS} {...box}>
        {linked ? (
          <span
            className={`${tooltips ? LINK_WORDS_CLASS : PAGE_LINK_WORDS_CLASS}${inline === true || !tooltips ? " underline" : ""}`}
          >
            {words}
          </span>
        ) : (
          words
        )}
      </InboxOpenTextBox>
    );
  const cutBox = box !== undefined && cuts;
  const linkClass = tooltips ? LINK_CLASS : PAGE_LINK_CLASS;
  const to = buildAgentLivePath({ left: sessionId, right: null });

  let named: ReactNode;
  let liveLink: ReactNode = null;
  if (variant.kind === "control") {
    named = <SessionNameBoxContext value={box}>{variant.control(words)}</SessionNameBoxContext>;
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
    const sentenceClass = inline ? `${linkClass} ${INLINE_LINK_CLASS}` : linkClass;
    named = (
      <WorkspaceLink
        className={cutBox ? `${sentenceClass} ${BYLINE_LINK_GROUP}` : sentenceClass}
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
      {...{ [INBOX_OPEN_NAMING_ATTRIBUTE]: naming ? "" : undefined }}
      title={tooltips && name === shortSessionId(sessionId) ? sessionId : undefined}
      {...(fallbackMark === undefined ? page?.authorText : undefined)}
    >
      <AgentStateMark lastSeen={registry.lastSeen(sessionId)} state={state} words={stateWords} />
      {named}
      {variant.kind === "control" && attribution !== "" ? (
        <span
          data-agent-attribution=""
          {...(fallbackMark === undefined ? undefined : page?.authorText)}
        >
          {attribution}
        </span>
      ) : attribution === "" ? (
        attribution
      ) : cutBox ? (
        <span
          {...{ [BYLINE_TAIL_ATTRIBUTE]: "" }}
          {...(fallbackMark === undefined ? undefined : page?.authorText)}
        >
          {attribution}
        </span>
      ) : fallbackMark === undefined ? (
        attribution
      ) : (
        <span {...page?.authorText}>{attribution}</span>
      )}
      {liveLink}
    </span>
  );
}
