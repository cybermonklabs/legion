import type { AgentStreamSubagentState } from "@legion/contracts";
import {
  readAgentStreamToolKind,
  readAgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import { type ReactNode, useEffect, useRef, useState, useSyncExternalStore } from "react";

import { SUBAGENT_LOOKS } from "./ActivityLists";
import { firstWords } from "./ActivityPills";
import { currentEntry } from "./activity";
import type { AgentConversation } from "./conversation";
import { useLiveViews } from "./live-views";
import { askQuestionOf } from "./native-question";
import type { AgentStreamState } from "./useAgentStream";

export const ANNOUNCE_GAP_MS = 1_500;

type EndedState = Extract<AgentStreamSubagentState, "completed" | "failed">;

interface Seen {
  readonly current: string | undefined;
  readonly states: ReadonlyMap<string, AgentStreamSubagentState>;
  readonly turn: AgentConversation["turn"];
}

interface News {
  readonly asked: ReadonlySet<string>;
  readonly currentMoved: boolean;
  readonly ended: ReadonlyMap<string, { readonly state: EndedState; readonly title: string }>;
  readonly endedTurn: string | undefined;
}

export interface Announcement {
  readonly count: number;
  readonly text: string;
}

function seenOf({ plan, subagents, turn }: AgentConversation): Seen {
  return {
    current: plan === undefined ? undefined : currentEntry(plan)?.content,
    states: new Map(subagents?.subagents.map(({ id, state }) => [id, state])),
    turn,
  };
}

function mayStillRun(before: Seen["turn"], now: Seen["turn"]): boolean {
  return before?.running === true && now?.running === false && !now.stoppable;
}

function waitingQuestions({ historyMessages, messages, results }: AgentConversation): string[] {
  return messages.flatMap((message) =>
    message.role !== "assistant" || historyMessages?.has(message.id) === true
      ? []
      : message.parts.flatMap((part) => {
          if (part.type !== "tool-call") return [];
          const answered = results[part.toolCallId] !== undefined;
          const streaming = message.streaming === true;
          if (readAgentStreamToolKind(part.kind) !== "question") {
            const drawn =
              part.kind === undefined
                ? askQuestionOf(part.toolName, part.argsText, answered, streaming)
                : undefined;
            return drawn === undefined ? [] : [part.toolCallId];
          }
          const status = readAgentStreamToolStatus(part.status) ?? "in_progress";
          const waits = status === "pending" || status === "in_progress";
          return waits && !answered && !streaming ? [part.toolCallId] : [];
        })
  );
}

function newsBetween(
  before: Seen & { readonly planKnown: boolean; readonly subagentsKnown: boolean },
  now: Seen,
  { subagents }: AgentConversation,
  asked: ReadonlySet<string>,
  saidTurn: string | undefined
): News {
  const ended = new Map<string, { state: EndedState; title: string }>();
  if (before.subagentsKnown) {
    for (const { id, state, title } of subagents?.subagents ?? []) {
      const was = before.states.get(id);
      if (
        (state === "completed" || state === "failed") &&
        was !== "completed" &&
        was !== "failed"
      ) {
        ended.set(id, { state, title });
      }
    }
  }
  const { turn } = before;
  const turnEnded =
    turn?.running === true &&
    turn.turnId !== saidTurn &&
    now.turn !== undefined &&
    (!now.turn.running || now.turn.turnId !== turn.turnId);
  return {
    asked,
    currentMoved: before.planKnown && now.current !== before.current,
    ended,
    endedTurn: turnEnded ? turn.turnId : undefined,
  };
}

function refreshed(news: News, { subagents }: AgentConversation): News {
  const ended = new Map(news.ended);
  for (const { id, state, title } of subagents?.subagents ?? []) {
    if (!ended.has(id)) continue;
    if (state === "completed" || state === "failed") ended.set(id, { state, title });
    else ended.delete(id);
  }
  return { ...news, ended };
}

function merged(earlier: News | null, later: News): News {
  if (earlier === null) return later;
  return {
    asked: new Set([...earlier.asked, ...later.asked]),
    currentMoved: earlier.currentMoved || later.currentMoved,
    ended: new Map([...earlier.ended, ...later.ended]),
    endedTurn: later.endedTurn ?? earlier.endedTurn,
  };
}

function sentence(words: string): string {
  return /[.!?…]$/u.test(words) ? words : `${words}.`;
}

function wordsOf(
  news: News,
  conversation: AgentConversation,
  lastCurrent: string | undefined
): { readonly current: string | undefined; readonly words: readonly string[] } {
  const words: string[] = [];
  if (waitingQuestions(conversation).some((id) => news.asked.has(id))) {
    words.push("The agent is waiting for your answer.");
  }
  const ended = [...news.ended.values()];
  if (ended.length > 2) {
    const tally = (["completed", "failed"] as const)
      .map((state) => [ended.filter((child) => child.state === state).length, state] as const)
      .filter(([count]) => count > 0)
      .map(([count, state]) => `${count} ${SUBAGENT_LOOKS[state].word}`);
    words.push(`${ended.length} subagents ended: ${tally.join(", ")}.`);
  } else {
    for (const { state, title } of ended) {
      words.push(sentence(`Subagent ${firstWords(title)}: ${SUBAGENT_LOOKS[state].word}`));
    }
  }
  const { plan } = conversation;
  const now = news.currentMoved && plan !== undefined ? currentEntry(plan)?.content : undefined;
  const current = now === lastCurrent ? undefined : now;
  if (current !== undefined) words.push(sentence(`Current to-do: ${firstWords(current)}`));
  if (news.endedTurn !== undefined) words.push("The agent's turn ended.");
  return { current, words };
}

export function useLiveAnnouncement(
  sessionId: string,
  label: string,
  {
    conversation,
    replays,
    restored,
    status,
  }: Pick<AgentStreamState, "conversation" | "replays" | "restored" | "status">
): Announcement {
  const views = useLiveViews();
  const besideAnother = useSyncExternalStore(
    views.subscribe,
    () =>
      views.state(sessionId) === "live" &&
      views.mounted().some((id) => id !== sessionId && views.state(id) === "live")
  );
  const prefix = besideAnother ? `${label}: ` : "";
  const [announcement, setAnnouncement] = useState<Announcement>({ count: 0, text: "" });
  const memory = useRef({
    asked: new Set<string>(),
    awaitsPlan: true,
    awaitsSubagents: true,
    conversation,
    lastCurrent: undefined as string | undefined,
    pending: null as News | null,
    prefix,
    replays,
    saidTurn: undefined as string | undefined,
    seen: null as Seen | null,
    settle: undefined as number | undefined,
    timer: undefined as number | undefined,
  });

  useEffect(() => {
    memory.current.prefix = prefix;
  }, [prefix]);

  useEffect(() => {
    const held = memory.current;
    held.conversation = conversation;
    const asked = new Set(waitingQuestions(conversation).filter((id) => !held.asked.has(id)));
    for (const id of asked) held.asked.add(id);
    const before = held.seen;
    const now = seenOf(conversation);
    held.seen = now;
    if (now.current === undefined) held.lastCurrent = undefined;
    const planRestored = restored.plan?.replay === replays;
    const subagentsRestored = restored.subagents?.replay === replays;
    if (replays !== held.replays) {
      held.replays = replays;
      window.clearTimeout(held.timer);
      held.timer = undefined;
      held.pending = null;
      held.lastCurrent = undefined;
      held.awaitsPlan = !planRestored;
      held.awaitsSubagents = !subagentsRestored;
      window.clearTimeout(held.settle);
      held.settle = window.setTimeout(() => {
        if (held.conversation.plan === undefined) held.awaitsPlan = false;
        if (held.conversation.subagents === undefined) held.awaitsSubagents = false;
        held.settle = undefined;
      }, ANNOUNCE_GAP_MS);
      return;
    }
    if (before !== null && mayStillRun(before.turn, now.turn)) {
      held.seen = { ...now, turn: before.turn };
    }
    const start = seenOf({
      ...conversation,
      plan: restored.plan?.state,
      subagents: restored.subagents?.state,
    });
    const known = before && {
      ...before,
      current: held.awaitsPlan ? start.current : before.current,
      planKnown: !held.awaitsPlan || planRestored,
      states: held.awaitsSubagents ? start.states : before.states,
      subagentsKnown: !held.awaitsSubagents || subagentsRestored,
    };
    if (planRestored) held.awaitsPlan = false;
    if (subagentsRestored) held.awaitsSubagents = false;
    if (status !== "live") {
      window.clearTimeout(held.timer);
      held.timer = undefined;
      held.pending = null;
    }
    if (known === null || status !== "live") return;
    const news = newsBetween(known, held.seen, conversation, asked, held.saidTurn);
    if (held.pending !== null) held.pending = refreshed(held.pending, conversation);
    const speak = (said: News): boolean => {
      const { current, words } = wordsOf(said, held.conversation, held.lastCurrent);
      if (words.length === 0) return false;
      if (current !== undefined) held.lastCurrent = current;
      if (said.endedTurn !== undefined) held.saidTurn = said.endedTurn;
      const text = `${held.prefix}${words.join(" ")}`;
      setAnnouncement((previous) => ({ count: previous.count + 1, text }));
      return true;
    };
    const pause = (): void => {
      held.timer = window.setTimeout(() => {
        const pending = held.pending;
        held.pending = null;
        held.timer = undefined;
        if (pending !== null && speak(pending)) pause();
      }, ANNOUNCE_GAP_MS);
    };
    if (held.timer !== undefined) held.pending = merged(held.pending, news);
    else if (speak(news)) pause();
  }, [conversation, replays, restored, status]);

  useEffect(() => {
    const held = memory.current;
    return () => {
      window.clearTimeout(held.timer);
      window.clearTimeout(held.settle);
      held.timer = undefined;
      held.settle = undefined;
      held.pending = null;
    };
  }, []);

  return announcement;
}

export function LiveAnnouncer({ count, text }: Announcement): ReactNode {
  return (
    <p aria-live="polite" className="sr-only" data-testid="agent-live-announcer" role="status">
      <span key={count}>{text}</span>
    </p>
  );
}
