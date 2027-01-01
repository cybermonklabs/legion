import type {
  CanonicalScope,
  SessionCallRefusal,
  SessionListChange,
  SessionListResult,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import type { Handovers } from "./handovers";
import { cameBack, lacksOf } from "./lacks";
import type { Ledger } from "./ledger";
import { isFirstAfterMove, type OldPath, oldPathOf } from "./moves";
import { judgeTopics, type Topics } from "./topics";
import { listBasis, noList, type ServiceView } from "./view";

const bytes = new TextEncoder();
const TRY_AGAIN: SessionCallRefusal = { code: "unavailable", retry_after_ms: 1_000 };

type Decision =
  | {
      readonly answer: SessionListResult | SessionCallRefusal;
      readonly topics?: undefined;
      readonly old?: undefined;
      readonly isGapDue?: undefined;
    }
  | {
      readonly topics: Topics;
      readonly isGapDue: boolean;
      readonly old?: OldPath;
      readonly answer?: undefined;
    };

export class Lists {
  constructor(
    readonly ledger: Ledger,
    readonly handovers: Handovers
  ) {}

  #decide(session: string, change: SessionListChange, view: ServiceView): Decision {
    if (
      !change.whole &&
      [change.add, change.remove, change.saved].some(
        (names) => bytes.encode(JSON.stringify(names)).length > 64_000
      )
    )
      return { answer: { code: "list_too_large" } };
    const { current } = view;
    if (view.isLacking || (current?.handover !== undefined && !change.start))
      return { answer: TRY_AGAIN };
    const { state, clock } = this.ledger;
    const isFirst = isFirstAfterMove(state, session, view.record, change);
    if (isFirst && !state.settings.canReadMoves) return { answer: TRY_AGAIN };
    const reachesMove = isFirst && state.movedUnder.get(session) === state.log.id;
    const basis = { ...listBasis(view, change, reachesMove), isFirst };
    const none = noList(state, session, clock.now());
    const isAnswer =
      change.whole &&
      change.last_write === none.last_write &&
      change.came_by === (none.came_by ?? null);
    if (basis.isNone && !isAnswer) return { answer: none };
    if (
      !basis.isNone &&
      current !== undefined &&
      (change.whole ||
        change.base?.list_seq !== current.list.list_seq ||
        change.base.write !== current.list.write)
    )
      return { answer: { status: "changed", list: current.list, context_id: current.context } };
    const old = oldPathOf(state, session, change);
    const topics = judgeTopics(this.ledger, session, change, view, basis, old?.topics ?? []);
    return "code" in topics ? { answer: topics } : { topics, isGapDue: basis.isGapDue, old };
  }

  /** @internal Whether the call would store its list, and whether that needs a gap. */
  plan(session: string, change: SessionListChange, view: ServiceView) {
    const { topics, isGapDue } = this.#decide(session, change, view);
    return {
      isStored: topics !== undefined,
      needsGap: isGapDue === true || (topics?.gaps.length ?? 0) > 0,
    };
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
    const { answer, topics: result, isGapDue, old } = this.#decide(session, change, view);
    if (result === undefined) {
      if (!("status" in answer) || (answer.status !== "changed" && answer.status !== "no_list"))
        return answer;
      return {
        ...answer,
        ...(current === undefined ? {} : lacksOf(current, scope, change.base)),
      };
    }
    if ((isGapDue || result.gaps.length > 0) && !view.canNote) return TRY_AGAIN;
    if (change.replaces !== undefined) this.handovers.name(session, change.replaces);
    const written = this.handovers.signIn(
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
    if (written === undefined)
      return this.handovers.isWakeFull(session) ? { ...TRY_AGAIN, gaps_full: true } : TRY_AGAIN;
    const waited = result.gaps.map((since) => ({ since }));
    if (view.wanted !== undefined) waited.push({ since: view.wanted.since });
    const gap =
      isGapDue || view.wanted !== undefined
        ? this.ledger.noteLostList(session, waited)
        : this.ledger.noteFound(session, waited);
    const record = this.ledger.record(session);
    record.context = context;
    if (change.start && change.replaces !== undefined)
      record.stated_records_id = this.ledger.state.records.id;
    delete record.whole_wanted;
    delete record.first_list_open;
    record.place_set_for = written.list.came_by;
    return {
      status: "stored",
      list: written.list,
      added: result.added,
      refused: result.refused,
      ...(old === undefined ? {} : { path_change_saved: old.word }),
      ...(gap === undefined && baseGap === undefined ? {} : { gap: gap ?? baseGap }),
      ...(result.later.length === 0
        ? {}
        : { later: { topics: result.later, retry_after_ms: result.wait } }),
      ...(change.replaces === undefined
        ? {}
        : { replaced: this.handovers.replace(session, change.replaces) }),
    };
  }

  /** @internal False where the service has to try again: a topic is closed, and no list without it can go in now. */
  takeOff(session: string): boolean {
    const { current: entry } = this.ledger.view(session);
    if (entry === undefined || entry.ended || entry.handover !== undefined) return true;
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
