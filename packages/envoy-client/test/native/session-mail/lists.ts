import { topicForms } from "@legion/contracts";
import type {
  CanonicalScope,
  SessionCallRefusal,
  SessionListChange,
  SessionListResult,
  SessionMailPageGap,
  SessionTopicRefusal,
} from "@legion/contracts/envoy-native";
import { taskSubagentAddress } from "../../../src/task-subagent-address";
import { cameBack, lacksOf } from "./lacks";
import type { Ledger } from "./ledger";
import { listBasis, type ServiceView } from "./view";

const bytes = new TextEncoder();
const TRY_AGAIN: SessionCallRefusal = { code: "unavailable", retry_after_ms: 1_000 };

interface Topics {
  readonly topics: string[];
  readonly taken: Map<string, readonly string[]>;
  readonly waiting: Map<string, number>;
  readonly refused: SessionTopicRefusal[];
  readonly later: string[];
  readonly gaps: number[];
  wait: number;
}

type Decision =
  | {
      readonly answer: SessionListResult | SessionCallRefusal;
      readonly topics?: undefined;
      readonly isGapDue?: undefined;
    }
  | { readonly topics: Topics; readonly isGapDue: boolean; readonly answer?: undefined };

function isOwnName(session: string, topic: string): boolean {
  const child = topic.slice(topic.lastIndexOf("~") + 1);
  const names = [session, taskSubagentAddress(session, child) ?? session].map(
    (address) => `notifications.agent.${address}`
  );
  return topicForms(topic).some((form) => names.includes(form));
}

export class Lists {
  constructor(readonly ledger: Ledger) {}

  #reason(session: string, topic: string): SessionTopicRefusal | "own" | undefined {
    const tokens = topic.split(".");
    if (isOwnName(session, topic)) return "own";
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

  /** @internal The answer where nothing is written, or what the list would hold. */
  #decide(session: string, change: SessionListChange, view: ServiceView): Decision {
    if (
      !change.whole &&
      [change.add, change.remove, change.saved].some(
        (names) => bytes.encode(JSON.stringify(names)).length > 64_000
      )
    )
      return { answer: { code: "list_too_large" } };
    const { current } = view;
    if (view.isLacking) return { answer: TRY_AGAIN };
    const basis = listBasis(view, change);
    if (basis.isNone && !change.whole) return { answer: { status: "no_list" } };
    if (
      !basis.isNone &&
      current !== undefined &&
      (change.whole ||
        change.base?.list_seq !== current.list.list_seq ||
        change.base.write !== current.list.write)
    )
      return { answer: { status: "changed", list: current.list, context_id: current.context } };
    const topics = this.#topics(session, change, view, basis);
    return "code" in topics ? { answer: topics } : { topics, isGapDue: basis.isGapDue };
  }

  needsGap(session: string, change: SessionListChange, view: ServiceView): boolean {
    const { topics, isGapDue } = this.#decide(session, change, view);
    return isGapDue === true || (topics?.gaps.length ?? 0) > 0;
  }

  change(
    session: string,
    change: SessionListChange,
    context: string,
    scope: CanonicalScope,
    baseGap?: SessionMailPageGap
  ): SessionListResult | SessionCallRefusal {
    const view = this.ledger.view(session);
    const { current } = view;
    const { answer, topics: result, isGapDue } = this.#decide(session, change, view);
    if (result === undefined) {
      if (!("status" in answer) || (answer.status !== "changed" && answer.status !== "no_list"))
        return answer;
      const lacks = current === undefined ? {} : lacksOf(current, scope, change.base);
      const came_by = this.ledger.state.cameBy.get(session);
      return {
        ...answer,
        ...lacks,
        ...(answer.status === "no_list" && came_by !== undefined ? { came_by } : {}),
      };
    }
    if ((isGapDue || result.gaps.length > 0) && !view.canNote) return TRY_AGAIN;
    const written = this.ledger.write(
      session,
      {
        log_id: this.ledger.state.log.id,
        list_seq: 1n,
        write: "",
        list_id: change.start
          ? `list-${++this.ledger.state.serial}`
          : (current?.list.list_id ?? `list-${++this.ledger.state.serial}`),
        topics: result.topics,
        taken_off: result.taken,
        leaves_out: [],
      },
      { context, scope, waiting: result.waiting, ...cameBack(current, scope) }
    );
    if (written === undefined) return TRY_AGAIN;
    const waited = result.gaps.map((since) => ({ since }));
    if (view.wanted !== undefined) waited.push({ since: view.wanted.since });
    const gap =
      isGapDue || view.wanted !== undefined
        ? this.ledger.noteLostList(session, waited)
        : this.ledger.noteFound(session, waited);
    const record = this.ledger.record(session);
    record.context = context;
    if (change.start) record.stated_records_id = this.ledger.state.records.id;
    delete record.whole_wanted;
    delete record.first_list_open;
    return {
      status: "stored",
      list: written.list,
      added: [],
      refused: result.refused,
      ...(gap === undefined && baseGap === undefined ? {} : { gap: gap ?? baseGap }),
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

  /** @internal False where the service has to try again. While the log takes no list a closed topic stays, and nothing waits. */
  takeOff(session: string): boolean {
    const { current: entry, isLogClosed } = this.ledger.view(session);
    if (entry === undefined || entry.ended || isLogClosed) return true;
    const taken_off = new Map(entry.list.taken_off);
    const topics = entry.list.topics.filter((topic) => {
      const rule = this.ledger.state.topicRules.get(topic);
      if (rule === undefined || !("refused" in rule)) return true;
      taken_off.set(rule.refused, [...(taken_off.get(rule.refused) ?? []), topic]);
      return false;
    });
    return (
      topics.length === entry.list.topics.length ||
      this.ledger.write(session, { ...entry.list, topics, taken_off }, entry) !== undefined
    );
  }
}
