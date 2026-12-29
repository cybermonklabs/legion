import type {
  CanonicalScope,
  SessionCallRefusal,
  SessionListChange,
  SessionListResult,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import type { Ledger } from "./ledger";

const bytes = new TextEncoder();

export class Lists {
  constructor(readonly ledger: Ledger) {}

  change(
    session: string,
    change: SessionListChange,
    context: string,
    scope: CanonicalScope
  ): SessionListResult | SessionCallRefusal {
    const { state, clock } = this.ledger;
    const { log, records } = state;
    const record = this.ledger.record(session);
    const current = this.ledger.current(session);
    const base = change.base?.log_id === log.id ? change.base : null;
    if (base !== null && log.last < base.list_seq)
      return { code: "unavailable", retry_after_ms: 1_000 };
    const lostNewer =
      base !== null && (current === undefined || base.list_seq > current.list.list_seq);
    if (lostNewer && (record.whole_wanted?.above ?? 0n) < base.list_seq) {
      if (!state.settings.canNoteGaps) return { code: "unavailable", retry_after_ms: 1_000 };
      if (!record.lostListNoted) this.ledger.note(session);
      record.whole_wanted = { above: base.list_seq, since: clock.now() };
      record.lostListNoted = true;
    }
    const noList =
      current === undefined ||
      current.ended ||
      lostNewer ||
      (base === null &&
        record.whole_wanted !== undefined &&
        record.whole_wanted.above === undefined);
    if (noList && !change.whole) return { status: "no_list" };
    if (!noList && (change.whole || base?.list_seq !== current.list.list_seq))
      return { status: "changed", list: current.list };
    const isNew =
      change.new_session &&
      current === undefined &&
      record.place.seq === 0n &&
      record.gaps.length === 0 &&
      !record.lostListNoted &&
      record.log_id === log.id &&
      record.mailbox_id === state.mailboxes.id &&
      record.records_id === records.id;
    const gapDue =
      noList && change.whole && current?.ended !== true && !isNew && !record.lostListNoted;
    if (gapDue && !state.settings.canNoteGaps)
      return { code: "unavailable", retry_after_ms: 1_000 };
    const topics = (noList ? [] : [...current.list.topics]).filter(
      (topic) => !change.remove.includes(topic)
    );
    const taken = new Map(noList ? [] : current.list.taken_off);
    const touched = [...change.saved, ...change.add, ...change.remove];
    for (const [reason, names] of taken) {
      const left = names.filter((topic) => !touched.includes(topic));
      if (left.length === 0) taken.delete(reason);
      else taken.set(reason, left);
    }
    const waiting = { ...(current?.waiting ?? {}) };
    for (const topic of change.remove) delete waiting[topic];
    const refused: SessionTopicRefusal[] = [];
    const later: string[] = [];
    const topicGaps: number[] = [];
    let wait = 0;
    let size = bytes.encode(
      JSON.stringify(topics) + JSON.stringify(Object.fromEntries(taken))
    ).length;
    for (const topic of change.add) {
      const tokens = topic.split(".");
      if (
        topic === `notifications.agent.${session}` ||
        topic.startsWith(`notifications.agent.subagent~${session}~`)
      )
        continue;
      if (
        /\s|\p{Cc}/u.test(topic) ||
        tokens.some(
          (token, i) =>
            token === "" ||
            (token.includes(">") && (token !== ">" || i !== tokens.length - 1)) ||
            (token.includes("*") && token !== "*")
        )
      ) {
        refused.push({ topic, reason: "not_a_topic" });
        continue;
      }
      if (topic.startsWith("notifications.agent.") && !["*", ">"].includes(tokens[2] ?? "")) {
        refused.push({ topic, reason: "name_of_another_session" });
        continue;
      }
      if (topic.startsWith("notifications.role.") || topic.startsWith("notifications.envoy.")) {
        refused.push({ topic, reason: "private_lane" });
        continue;
      }
      const rule = state.topicRules[topic];
      if (rule !== undefined && "refused" in rule) {
        refused.push({
          topic,
          reason: rule.refused,
          ...(rule.instead === undefined ? {} : { instead: rule.instead }),
        });
        continue;
      }
      if (rule !== undefined && "later" in rule) {
        later.push(topic);
        wait = Math.max(wait, rule.later);
        if (change.whole && !isNew) waiting[topic] ??= clock.now();
        continue;
      }
      if (!topics.includes(topic)) {
        const extra = bytes.encode(JSON.stringify(topic)).length + (topics.length === 0 ? 0 : 1);
        if (size + extra > 64_000) {
          if (change.whole) {
            refused.push({ topic, reason: "list_full" });
            continue;
          }
          return { code: "list_too_large" };
        }
        size += extra;
        topics.push(topic);
      }
      if (waiting[topic] !== undefined) {
        topicGaps.push(waiting[topic]);
        delete waiting[topic];
      }
    }
    if ((gapDue || topicGaps.length > 0) && !state.settings.canNoteGaps)
      return { code: "unavailable", retry_after_ms: 1_000 };
    if (gapDue) this.ledger.note(session);
    for (const since of topicGaps) this.ledger.note(session, { since });
    record.context = context;
    if (change.start) record.stated_records_id = records.id;
    record.lostListNoted = false;
    delete record.whole_wanted;
    const list = this.ledger.write(
      session,
      {
        log_id: log.id,
        list_seq: 1n,
        list_id: change.start
          ? `list-${++state.serial}`
          : (current?.list.list_id ?? `list-${++state.serial}`),
        topics,
        taken_off: taken,
        leaves_out: topics.flatMap((topic) => {
          const rule = state.topicRules[topic];
          return rule !== undefined && "leaves_out" in rule
            ? [{ topic, what: rule.leaves_out }]
            : [];
        }),
      },
      { context, scope, waiting }
    ).list;
    return {
      status: "stored",
      list,
      added: [],
      refused,
      ...(later.length === 0 ? {} : { later: { topics: later, retry_after_ms: wait } }),
      ...(change.replaces === undefined
        ? {}
        : {
            replaced: new Map(change.replaces.map((session) => [session, { status: "unknown" }])),
          }),
    };
  }

  takeOff(session: string): void {
    const entry = this.ledger.current(session);
    if (entry === undefined || entry.ended) return;
    const taken_off = new Map(entry.list.taken_off);
    const topics = entry.list.topics.filter((topic) => {
      const rule = this.ledger.state.topicRules[topic];
      if (rule === undefined || !("refused" in rule)) return true;
      taken_off.set(rule.refused, [...(taken_off.get(rule.refused) ?? []), topic]);
      return false;
    });
    if (topics.length !== entry.list.topics.length)
      this.ledger.write(session, { ...entry.list, topics, taken_off }, entry);
  }
}
