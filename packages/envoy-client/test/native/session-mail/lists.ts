import type {
  CanonicalScope,
  SessionCallRefusal,
  SessionListChange,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import { noteRefusal } from "./gaps";
import { cameBack, lacksOf } from "./lacks";
import type { Ledger, Settled } from "./ledger";
import { unknownLoss } from "./recovery-view";
import { listBasis, type ServiceView } from "./view";

const bytes = new TextEncoder();

interface Topics {
  readonly topics: string[];
  readonly taken: Map<string, readonly string[]>;
  readonly waiting: Map<string, number>;
  readonly refused: SessionTopicRefusal[];
  readonly later: string[];
  readonly gaps: number[];
  wait: number;
}

export class Lists {
  constructor(readonly ledger: Ledger) {}

  #reason(session: string, topic: string): SessionTopicRefusal | "own" | undefined {
    const tokens = topic.split(".");
    if (
      topic === `notifications.agent.${session}` ||
      topic.startsWith(`notifications.agent.subagent~${session}~`)
    )
      return "own";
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
    if (topic.startsWith("notifications.agent.") && !["*", ">"].includes(tokens[2] ?? ""))
      return { topic, reason: "name_of_another_session" };
    if (topic.startsWith("notifications.role.") || topic.startsWith("notifications.envoy."))
      return { topic, reason: "private_lane" };
    const rule = this.ledger.state.topicRules.get(topic);
    return rule !== undefined && "refused" in rule
      ? {
          topic,
          reason: rule.refused,
          ...(rule.instead === undefined ? {} : { instead: rule.instead }),
        }
      : undefined;
  }

  #topics(
    session: string,
    change: SessionListChange,
    { current, takenOff }: ServiceView,
    { isNone, isNew }: { readonly isNone: boolean; readonly isNew: boolean }
  ): Topics | SessionCallRefusal {
    const topics = (isNone ? [] : [...(current?.list.topics ?? [])]).filter(
      (topic) => !change.remove.includes(topic)
    );
    const taken = new Map(takenOff);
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
    const result: Topics = { topics, taken, waiting, refused: [], later: [], gaps: [], wait: 0 };
    for (const topic of change.add) {
      const reason = this.#reason(session, topic);
      if (reason === "own") continue;
      if (reason !== undefined) {
        result.refused.push(reason);
        const existing = topics.indexOf(topic);
        if (existing !== -1) topics.splice(existing, 1);
        continue;
      }
      const rule = this.ledger.state.topicRules.get(topic);
      if (rule !== undefined && "later" in rule) {
        result.later.push(topic);
        result.wait = Math.max(result.wait, rule.later);
        if (change.whole && !isNew && !waiting.has(topic))
          waiting.set(topic, this.ledger.clock.now());
        continue;
      }
      if (!topics.includes(topic)) {
        const names = [...topics, topic, ...[...taken.values()].flat()];
        const size = bytes.encode(JSON.stringify(names)).length;
        if (size > 64_000) {
          if (!change.whole) return { code: "list_too_large" };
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
    return result;
  }

  change(
    session: string,
    change: SessionListChange,
    context: string,
    scope: CanonicalScope,
    { gap: lost }: Settled
  ): SessionListResult | SessionCallRefusal {
    if (
      !change.whole &&
      [change.add, change.remove, change.saved].some(
        (names) => bytes.encode(JSON.stringify(names)).length > 64_000
      )
    )
      return { code: "list_too_large" };
    const { state, clock } = this.ledger;
    const view = this.ledger.view(session);
    const { current, wanted } = view;
    const basis = listBasis(view, change);
    const lacks = current === undefined ? {} : lacksOf(current, scope, change.base);
    if (basis.isNone && !change.whole) {
      const came_by = state.cameBy.get(session);
      return { status: "no_list", ...lacks, ...(came_by === undefined ? {} : { came_by }) };
    }
    if (
      !basis.isNone &&
      current !== undefined &&
      (change.whole ||
        change.base?.list_seq !== current.list.list_seq ||
        change.base.write !== current.list.write)
    )
      return {
        status: "changed",
        list: current.list,
        context_id: current.context,
        ...lacks,
        ...(lost === undefined ? {} : { gap: lost }),
      };
    const result = this.#topics(session, change, view, basis);
    if ("code" in result) return result;
    const found = [
      ...result.gaps.map((since) => ({ since })),
      ...(wanted === undefined ? [] : [{ since: wanted.since }]),
      ...(basis.isGapDue ? [unknownLoss(clock.now())] : []),
    ];
    const refusal =
      found.length > 0 ? noteRefusal(state, this.ledger.record(session).gaps) : undefined;
    if (refusal !== undefined) return refusal;
    const list_id = (change.start ? undefined : current?.list.list_id) ?? `list-${++state.serial}`;
    const written = this.ledger.write(
      session,
      { list_id, topics: result.topics, taken_off: result.taken },
      { context, scope, waiting: result.waiting, ...cameBack(current, scope) }
    );
    if ("code" in written) return written;
    const isOfList = lost !== undefined || wanted !== undefined || basis.isGapDue;
    const noted = this.ledger.noteFound(session, found, isOfList) ?? lost;
    const gap = lost === undefined && wanted === undefined ? undefined : noted;
    const record = this.ledger.record(session);
    record.context = context;
    if (change.start) record.stated_records_id = state.records.id;
    delete record.whole_wanted;
    return {
      status: "stored",
      list: written.list,
      added: [],
      refused: result.refused,
      ...(result.later.length === 0
        ? {}
        : { later: { topics: result.later, retry_after_ms: result.wait } }),
      ...(change.replaces === undefined
        ? {}
        : {
            replaced: new Map(
              change.replaces.map((name) => [name, { status: "unknown" as const }])
            ),
          }),
      ...(gap === undefined ? {} : { gap }),
    };
  }

  /** @internal Why the service has to try again. While the log is short a closed topic stays, and nothing waits. */
  takeOff(session: string): SessionCallRefusal | undefined {
    const { current: entry, isLogShort } = this.ledger.view(session);
    if (entry === undefined || entry.ended || isLogShort) return undefined;
    const taken_off = new Map(entry.list.taken_off);
    const topics = entry.list.topics.filter((topic) => {
      const rule = this.ledger.state.topicRules.get(topic);
      if (rule === undefined || !("refused" in rule)) return true;
      taken_off.set(rule.refused, [...(taken_off.get(rule.refused) ?? []), topic]);
      return false;
    });
    if (topics.length === entry.list.topics.length) return undefined;
    const written = this.ledger.write(session, { ...entry.list, topics, taken_off }, entry);
    return "code" in written ? written : undefined;
  }
}
