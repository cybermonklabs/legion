import type {
  CanonicalScope,
  SessionCallRefusal,
  SessionListChange,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { Ledger } from "./ledger";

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

  #basis(session: string, change: SessionListChange) {
    const { state, clock } = this.ledger;
    const record = this.ledger.record(session);
    const current = this.ledger.current(session);
    const base = change.base?.log_id === state.log.id ? change.base : null;
    const lostNewer =
      base !== null && (current === undefined || base.list_seq > current.list.list_seq);
    if (lostNewer && (record.whole_wanted?.above ?? 0n) < base.list_seq) {
      if (!state.settings.canNoteGaps)
        return { refusal: { code: "unavailable", retry_after_ms: 1_000 } } as const;
      if (record.whole_wanted === undefined || record.whole_wanted.above !== undefined)
        this.ledger.note(session);
      record.whole_wanted = { log_id: state.log.id, above: base.list_seq, since: clock.now() };
    }
    const noList =
      current === undefined ||
      current.ended ||
      lostNewer ||
      (base === null &&
        record.whole_wanted !== undefined &&
        record.whole_wanted.above === undefined);
    const isNew =
      change.new_session &&
      current === undefined &&
      record.place.seq === 0n &&
      record.gaps.length === 0 &&
      record.whole_wanted === undefined;
    const gapDue =
      noList &&
      change.whole &&
      current?.ended !== true &&
      !isNew &&
      record.whole_wanted === undefined;
    return { record, current, base, noList, isNew, gapDue };
  }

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
    noList: boolean,
    isNew: boolean
  ): Topics | SessionCallRefusal {
    const current = this.ledger.current(session);
    const topics = (noList ? [] : [...(current?.list.topics ?? [])]).filter(
      (topic) => !change.remove.includes(topic)
    );
    const taken = new Map(noList ? [] : current?.list.taken_off);
    const touched = [...change.saved, ...change.add, ...change.remove];
    for (const [reason, names] of taken) {
      const left = names.filter((topic) => !touched.includes(topic));
      if (left.length === 0) taken.delete(reason);
      else taken.set(reason, left);
    }
    const waiting = new Map(current?.waiting);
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
        const size = bytes.encode(
          JSON.stringify([...topics, topic]) + JSON.stringify(Object.fromEntries(taken))
        ).length;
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
    scope: CanonicalScope
  ): SessionListResult | SessionCallRefusal {
    if (
      !change.whole &&
      bytes.encode(JSON.stringify([...change.add, ...change.remove, ...change.saved])).length >
        64_000
    )
      return { code: "list_too_large" };
    const basis = this.#basis(session, change);
    if (basis.refusal !== undefined) return basis.refusal;
    const { record, current, base, noList, isNew, gapDue } = basis;
    if (noList && !change.whole) return { status: "no_list" };
    if (
      !noList &&
      current !== undefined &&
      (change.whole || base?.list_seq !== current.list.list_seq)
    )
      return { status: "changed", list: current.list };
    const result = this.#topics(session, change, noList, isNew);
    if ("code" in result) return result;
    if ((gapDue || result.gaps.length > 0) && !this.ledger.state.settings.canNoteGaps)
      return { code: "unavailable", retry_after_ms: 1_000 };
    if (gapDue) this.ledger.note(session);
    for (const since of result.gaps) this.ledger.note(session, { since });
    record.context = context;
    if (change.start) record.stated_records_id = this.ledger.state.records.id;
    delete record.whole_wanted;
    const list = this.ledger.write(
      session,
      {
        log_id: this.ledger.state.log.id,
        list_seq: 1n,
        list_id: change.start
          ? `list-${++this.ledger.state.serial}`
          : (current?.list.list_id ?? `list-${++this.ledger.state.serial}`),
        topics: result.topics,
        taken_off: result.taken,
        leaves_out: [],
      },
      { context, scope, waiting: result.waiting }
    ).list;
    return {
      status: "stored",
      list,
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
    };
  }

  takeOff(session: string): void {
    const entry = this.ledger.current(session);
    if (entry === undefined || entry.ended) return;
    const taken_off = new Map(entry.list.taken_off);
    const topics = entry.list.topics.filter((topic) => {
      const rule = this.ledger.state.topicRules.get(topic);
      if (rule === undefined || !("refused" in rule)) return true;
      taken_off.set(rule.refused, [...(taken_off.get(rule.refused) ?? []), topic]);
      return false;
    });
    if (topics.length !== entry.list.topics.length)
      this.ledger.write(session, { ...entry.list, topics, taken_off }, entry);
  }
}
