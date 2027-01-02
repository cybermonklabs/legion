import type { Actor, AskResolution } from "@legion/contracts";
import { actorActText } from "@legion/contracts/actor-label";
import { PersonAvatar, type PersonAvatarProps } from "@legion/design/forms";
import { Fragment, type ReactNode, useMemo } from "react";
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
  type RegistryTitles,
  resolveAgent,
  SessionAgentName,
  sessionTitle,
} from "./SessionName";

const NO_TITLES: RegistryTitles = { title: () => undefined, titles: new Map() };

function labelText(ref: AgentRef, registry: RegistryTitles): string {
  const { attribution, name } = resolveAgent(ref, registry);
  const acted =
    "actor" in ref && ref.actor.kind === "user" ? actorActText(name, ref.actor.act) : name;
  return `${acted}${attribution}`;
}

type AgentSubject =
  | { actor: Actor; sessionId?: never; storedTitle?: never }
  | { actor?: never; sessionId: string; storedTitle: string | undefined };

type AgentNameProps = AgentSubject &
  AgentVariant & {
    author?: boolean;
    className?: string;
    inline?: boolean;
    state?: AgentState | undefined;
    stateWords?: AgentStateWords;
  };

export const UNRESPONSIVE_KEEPS_MESSAGES = "messages sent to it are stored until it answers";

export const SUSPENDED_WAKES =
  "This session is suspended. A message sent to it is stored and wakes it.";

export function AgentAvailabilityNote({
  className,
  lastSeen,
  state,
}: {
  className?: string;
  lastSeen: number | undefined;
  state: AgentState;
}): ReactNode {
  const tooltips = useTooltips();
  if (state === "suspended") {
    return (
      <span
        className={`${className === undefined ? "" : `${className} `}shrink-0 text-xs ${tooltips ? inlineWarningText : pageStateText.waiting}`}
        data-testid="agent-suspended"
        title={tooltips ? SUSPENDED_WAKES : undefined}
      >
        Suspended
      </span>
    );
  }
  if (state !== "unresponsive") {
    return null;
  }
  const seen = lastSeen === undefined ? undefined : new Date(lastSeen).toISOString();
  return (
    <span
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

export function AgentName(props: AgentNameProps): ReactNode {
  const page = usePageWords();
  if (props.sessionId !== undefined) {
    return (
      <SessionAgentName
        className={props.className}
        inline={props.inline}
        state={props.state}
        stateWords={props.stateWords}
        subject={{ sessionId: props.sessionId, storedTitle: props.storedTitle }}
        variant={props}
      />
    );
  }
  const { actor } = props;
  if (!isSessionActor(actor)) {
    const text = actor.kind === "user" ? actorActText(actor.id, actor.act) : actor.id;
    const name = page === null ? text : markedPersonName(actor, props.author === true, text, page);
    const named = props.kind === "control" ? props.children(name) : name;
    return props.className === undefined ? named : <span className={props.className}>{named}</span>;
  }
  return (
    <SessionAgentName
      className={props.className}
      inline={props.inline}
      state={props.state}
      stateWords={props.stateWords}
      subject={{ actor }}
      variant={props}
    />
  );
}

export interface AgentText {
  readonly cached: Pick<AgentText, "author" | "label" | "sessionShown" | "sessionText"> & {
    byline(actor: Actor): string;
  };
  readonly generation: unknown;
  author(actor: Actor | undefined): string;
  label(actor: Actor): string;
  part(part: AgentPart): string;
  sessionText(sessionId: string, storedTitle: string | undefined): string;
  sessionShown(sessionId: string, storedTitle: string | undefined): string;
  name(actor: Actor): string | undefined;
}

export function actorLabelText(actor: Actor): string {
  return labelText({ actor }, NO_TITLES);
}

function authorName(actor: Actor | undefined, registry: RegistryTitles, words: PageWords): string {
  if (actor === undefined) return words.CONTROL_LABELS.unknown_author;
  if (!isSessionActor(actor)) {
    const { login, through } = personAuthor(actor, words);
    return `${login}${through}`;
  }
  return drawnSessionName({ actor }, registry, words).name;
}

function personAuthor(
  actor: Actor,
  words: PageWords
): { readonly login: string; readonly through: string } {
  const session = actor.act?.session;
  return session === undefined || session === ""
    ? { login: actorActText(actor.id, actor.act), through: "" }
    : { login: actor.id, through: `, acting through ${words.AUTHOR_KIND_WORDS.agent}` };
}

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

export function useAgentText(...sources: readonly [unknown, ...unknown[]]): AgentText {
  const { name, registry } = useAgentTitles(...sources);
  const cached = useCachedLabels(registry);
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
      author: (actor: Actor | undefined) => {
        if (actor !== undefined) nameRef({ actor });
        return cached.author(actor);
      },
      label: (actor: Actor) => label({ actor }),
      name: (actor: Actor) => {
        nameRef({ actor });
        return isSessionActor(actor) ? sessionTitle({ actor }, registry) : actor.id;
      },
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

export function Avatar({
  actor,
  size = "medium",
}: {
  actor: Actor;
  size?: PersonAvatarProps["size"];
}): ReactNode {
  const tooltips = useTooltips();
  const name = useAgentText(actor).name(actor);
  return (
    <PersonAvatar
      size={size}
      solid={!tooltips}
      value={{
        kind: actor.kind === "session" ? "agent" : "person",
        ...(name === undefined ? {} : { name }),
      }}
    />
  );
}

export function useCachedAgentText(): AgentText["cached"] {
  return useCachedLabels(useRegistryTitles());
}

function useCachedLabels(registry: RegistryTitles): AgentText["cached"] {
  const page = usePageWords();
  return useMemo<AgentText["cached"]>(
    () => ({
      author: (actor) =>
        page === null
          ? actor === undefined
            ? ""
            : labelText({ actor }, registry)
          : authorName(actor, registry, page),
      byline: (actor) =>
        isSessionActor(actor)
          ? `${drawnSessionName({ actor }, registry, page).name}${resolveAgent({ actor }, registry).attribution}`
          : labelText({ actor }, registry),
      label: (actor) => labelText({ actor }, registry),
      sessionShown: (sessionId, storedTitle) =>
        drawnSessionName({ sessionId, storedTitle }, registry, page).name,
      sessionText: (sessionId, storedTitle) =>
        resolveAgent({ sessionId, storedTitle }, registry).name,
    }),
    [page, registry]
  );
}

function resolutionFrame(resolution: AskResolution): readonly [before: string, after: string] {
  if (resolution.kind === "withdrawn") return ["Withdrawn when ", " closed the issue"];
  if (resolution.kind === "declined") return ["", " declined to answer"];
  return [`${askResolutionBadge(resolution)} by `, ""];
}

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

export type AgentPart = string | AgentRef;

export function sessionPart(sessionId: string | null | undefined): AgentPart {
  return sessionId ? { sessionId, storedTitle: undefined } : "an agent";
}

export function AgentParts({ parts }: { parts: readonly AgentPart[] }): ReactNode {
  return parts.map((part, index) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: the parts are one fixed sentence, in order.
    <Fragment key={index}>
      {typeof part === "string" ? part : <AgentName {...part} inline />}
    </Fragment>
  ));
}

export function askResolutionParts(resolution: AskResolution): AgentPart[] {
  const [before, after] = resolutionFrame(resolution);
  return [before, { actor: resolution.actor }, after];
}
