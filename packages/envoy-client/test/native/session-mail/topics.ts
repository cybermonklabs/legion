import {
  AGENT_TOPIC_PREFIX,
  perSessionForm,
  ROLE_TOPIC_PREFIX,
  topicForms,
} from "@legion/contracts";
import {
  DISPATCH_AGENT_PREFIX,
  ENVOY_NOTICE_PREFIX,
  GITHUB_MERGE_STATE_PREFIX,
  type SessionCallRefusal,
  type SessionListChange,
  type SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import { taskSubagentOwner } from "../../../src/task-subagent-address";
import type { Ledger } from "./ledger";
import type { ServiceState } from "./types";
import type { ServiceView } from "./view";

const bytes = new TextEncoder();

export interface Topics {
  readonly topics: string[];
  /** @internal The topics of the old path that this list follows. */
  readonly added: string[];
  readonly taken: Map<string, readonly string[]>;
  readonly waiting: Map<string, number>;
  readonly refused: SessionTopicRefusal[];
  readonly later: string[];
  readonly gaps: number[];
  wait: number;
}

interface Basis {
  readonly isNone: boolean;
  readonly isNew: boolean;
  readonly isFirst: boolean;
}

const OPEN_LANE = "notifications.envoy.github_rate.";
const CLOSED_LANES = [
  ROLE_TOPIC_PREFIX,
  DISPATCH_AGENT_PREFIX,
  GITHUB_MERGE_STATE_PREFIX,
  "notifications.legion.",
  "notifications.envoy.",
];

/** @internal Whether a topic lies in a lane that belongs to a role, to the daemons, to one session or to Envoy itself. Direct names
 * are no part of this. */
export const isClosedLane = (topic: string): boolean =>
  !topic.startsWith(OPEN_LANE) && CLOSED_LANES.some((lane) => topic.startsWith(lane));

function isOwnName(session: string, topic: string): boolean {
  if (topic.startsWith(`${GITHUB_MERGE_STATE_PREFIX}${session}.`)) return true;
  const lanes = [`${DISPATCH_AGENT_PREFIX}*.${session}`, `${ENVOY_NOTICE_PREFIX}*.${session}`];
  if (perSessionForm(topic)?.session === session || lanes.includes(topic)) return true;
  return topicForms(topic)
    .filter((form) => form.startsWith(AGENT_TOPIC_PREFIX))
    .map((form) => form.slice(AGENT_TOPIC_PREFIX.length))
    .some((address) => address === session || taskSubagentOwner(address) === session);
}

function reasonOf(
  { topicRules }: ServiceState,
  session: string,
  topic: string
): SessionTopicRefusal | "own" | undefined {
  const tokens = topic.split(".");
  if (
    /\s|\p{Cc}/u.test(topic) ||
    tokens.some(
      (token, i) =>
        token === "" ||
        (token.includes(">") && (token !== ">" || i !== tokens.length - 1)) ||
        (token.includes("*") && token !== "*")
    )
  )
    return { topic, reason: "not_a_topic" };
  if (isOwnName(session, topic)) return "own";
  const [name = "*", ...before] = tokens.slice(2).reverse();
  if (topic.startsWith(AGENT_TOPIC_PREFIX) && before.length <= 1 && !["*", ">"].includes(name))
    return { topic, reason: "name_of_another_session" };
  if (topic.startsWith(AGENT_TOPIC_PREFIX) || isClosedLane(topic))
    return { topic, reason: "private_lane" };
  const rule = topicRules.get(topic);
  return rule !== undefined && "refused" in rule
    ? {
        topic,
        reason: rule.refused,
        ...(rule.instead === undefined ? {} : { instead: rule.instead }),
      }
    : undefined;
}

/** @internal The topics of the list that a change leads to, and what the answer says of each that is not followed. The first list after
 * a move takes in the topics of the old path as if the call had named them. A later start is told how each of them stands. */
export function judgeTopics(
  { state, clock }: Ledger,
  session: string,
  change: SessionListChange,
  { current, takenOff }: ServiceView,
  { isNone, isNew, isFirst }: Basis,
  old: readonly string[]
): Topics | SessionCallRefusal {
  const topics = (isNone ? [] : [...(current?.list.topics ?? [])]).filter(
    (topic) => !change.remove.includes(topic)
  );
  const taken = new Map(change.whole ? [] : takenOff);
  const touched = [...change.saved, ...change.add, ...change.remove];
  for (const [reason, names] of taken) {
    const left = names.filter((topic) => !touched.includes(topic));
    if (left.length === 0) taken.delete(reason);
    else taken.set(reason, left);
  }
  const waiting = new Map(
    [...(current?.waiting ?? [])].filter(([topic]) => !change.whole || change.add.includes(topic))
  );
  for (const topic of change.remove) waiting.delete(topic);
  const result: Topics = {
    topics,
    added: [],
    taken,
    waiting,
    refused: [],
    later: [],
    gaps: [],
    wait: 0,
  };
  const hasRoomFor = (topic: string) => {
    const names = new Set([...topics, topic, ...[...taken.values()].flat(), ...waiting.keys()]);
    return bytes.encode(JSON.stringify([...names])).length <= 64_000;
  };
  for (const topic of [...change.add, ...(isFirst ? old : [])]) {
    const reason = reasonOf(state, session, topic);
    if (reason === "own") continue;
    if (reason !== undefined) {
      result.refused.push(reason);
      const existing = topics.indexOf(topic);
      if (existing !== -1) topics.splice(existing, 1);
      continue;
    }
    const rule = state.topicRules.get(topic);
    if (rule !== undefined && "later" in rule) {
      if (change.whole && !isNew) {
        if (!hasRoomFor(topic)) {
          result.refused.push({ topic, reason: "list_full" });
          continue;
        }
        waiting.set(topic, clock.now());
      }
      result.later.push(topic);
      result.wait = Math.max(result.wait, rule.later);
      continue;
    }
    if (!topics.includes(topic)) {
      if (!hasRoomFor(topic)) {
        if (!change.whole && !old.includes(topic)) return { code: "list_too_large" };
        result.refused.push({ topic, reason: "list_full" });
        continue;
      }
      topics.push(topic);
    }
    const since = waiting.get(topic);
    if (since !== undefined) {
      result.gaps.push(since);
      waiting.delete(topic);
    }
  }
  for (const topic of old) {
    const reason = reasonOf(state, session, topic);
    if (reason === "own") continue;
    if (topics.includes(topic)) result.added.push(topic);
    else if (!isFirst && waiting.has(topic)) {
      const rule = state.topicRules.get(topic);
      result.later.push(topic);
      result.wait = Math.max(
        result.wait,
        rule !== undefined && "later" in rule ? rule.later : 1_000
      );
    } else if (!isFirst && ![...taken.values()].flat().includes(topic))
      result.refused.push(reason ?? { topic, reason: "not_taken_over" });
  }
  return result;
}
