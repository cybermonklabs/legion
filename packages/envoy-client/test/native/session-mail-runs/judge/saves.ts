import type { SessionListLacks } from "@legion/contracts/envoy-native";
import type { SessionNews } from "../client";
import type { Save } from "../events";
import { gapKey } from "../host";
import type { Due } from "./dues";
import type { Facts } from "./facts";
import type { Known, Wish } from "./known";
import type { MakeRules } from "./rules";
import { SaveState, type TakenIn } from "./save-state";
import { byTopic, checkTold, same } from "./told";

const AGAIN_MS = 5_000;
const OTHERS = "*";

/** What the host writes of the list: each list with its number, each word once, and the mark. */
export const saveRules =
  (state: SaveState): MakeRules =>
  (facts, report, dues) => {
    let isPastGaps = false;
    const marked = new Set<string>();
    let hasListAnswer = false;
    const lacks = new Set<string>();

    const isStill = (): boolean =>
      state.open === undefined && !state.isAsking && facts.known?.hasEnded === false;

    dues.watch((): Due | undefined => {
      const owed = facts.known?.list.owedSave;
      if (owed === undefined || !isStill()) return undefined;
      const taken = state.taken.get(SaveState.keyOf(owed.at));
      if (taken?.needsHost) {
        return { statement: "add back", key: "ask", text: "the host is not asked for its topics" };
      }
      const key = SaveState.keyOf(owed.at);
      return {
        statement: "save",
        key,
        after: state.failedMost,
        text: `the list ${key} is not saved`,
      };
    });
    dues.watch((): Due | undefined => {
      const { failed } = state;
      if (failed === undefined || !isStill()) return undefined;
      const statement = failed.news.listAskIsOver ? "the mark" : "save";
      const text = "a save that failed does not go again";
      return { statement, key: `${failed.id}`, after: state.failedMost, text };
    });
    dues.watch((): Due | undefined => {
      const [first] = state.owedRemovals;
      if (first === undefined || !isStill()) return undefined;
      const text = `the host does not hear that ${first[0]} is taken off`;
      return { statement: "told", key: first[0], after: state.failedMost, text };
    });
    dues.watch((): Due | undefined => {
      if (!isMarkOver() || !isStill()) return undefined;
      const text = "the host does not hear that the mark is over";
      return { statement: "the mark", key: "over", after: state.failedMost, text };
    });

    function isMarkOver(): boolean {
      const { known, truth } = facts;
      if (known === undefined || !truth.host.listWasAsked || !isPastGaps) return false;
      const { mail, list } = known;
      if (list.recovery !== undefined || !mail.hasPage) return false;
      return mail.gapHolds.every(({ key }) => mail.gapsSaved.has(key));
    }

    function mayMarkBeOver(): boolean {
      const { known, truth } = facts;
      if (known === undefined || !truth.host.listWasAsked || !isPastGaps) return false;
      const { gapsSaved } = known.mail;
      return known.list.recovery === undefined && [...marked].every((key) => gapsSaved.has(key));
    }

    const checkAnswered = (known: Known, news: SessionNews, taken: TakenIn | undefined): void => {
      const { wishes } = known.list;
      const refused = new Set(news.refused.map(({ topic }) => topic));
      const off = new Set(news.takenOff.map(({ topic }) => topic));
      for (const id of news.answered) {
        const wish = wishes.find(({ change }) => change.id === id);
        if (wish === undefined) {
          report("wish", "must not", `${id} has its answer twice`);
          continue;
        }
        const { topic, kind, wasFollowed } = wish.change;
        const isEnded = kind === "follow" && wasFollowed && off.has(topic);
        if (wish.isAnswered || isEnded || (refused.has(topic) && wish.isTooLarge)) continue;
        const statement = hasListAnswer ? "wish" : "save";
        report(statement, "must not", `the change ${id} of ${topic} is struck without its answer`);
      }
      if (taken === undefined) return;
      const isLeftOut = ({ isAnswered, change }: Wish) =>
        isAnswered && !news.answered.includes(change.id);
      const left = wishes.find(isLeftOut);
      const isNewest = same(news.list?.at, known.list.at);
      if (left !== undefined && isNewest) {
        report("save", "has to", `the list is saved without the answer to ${left.change.id}`);
      }
    };

    const checkList = (known: Known, news: SessionNews): TakenIn | undefined => {
      if (news.list === undefined) return undefined;
      const { at, topics, leavesOut } = news.list;
      const taken = state.taken.get(SaveState.keyOf(at));
      if (taken === undefined) {
        report(
          "save",
          "must not",
          `a list is saved under ${SaveState.keyOf(at)}, which no answer has`
        );
        return undefined;
      }
      if (taken.needsHost) {
        report(
          "add back",
          "has to",
          "the list is saved, and the host was not asked for its topics"
        );
      }
      const kept = taken.list.topics.filter((topic) => !state.told.has(topic));
      const isRight = same([...topics].sort(), [...kept].sort());
      if (!isRight)
        report("save", "must not", `the list ${SaveState.keyOf(at)} is saved with ${topics}`);
      const out = taken.list.leaves_out.filter(({ topic }) => topics.includes(topic));
      if (!same(byTopic(out), byTopic(leavesOut.filter(({ topic }) => topics.includes(topic))))) {
        report("told", "has to", "the host does not hear what a topic leaves out");
      }
      if (known.list.owedSave !== undefined && taken.isSaved && !same(at, known.list.owedSave.at)) {
        report("save", "must not", `the list ${SaveState.keyOf(at)} is saved again`);
      }
      return taken;
    };

    const checkMark = (known: Known, news: SessionNews): void => {
      if (news.listWasAsked && known.list.recovery === undefined) {
        report("the mark", "must not", "the mark is set, and no answer said that there is no list");
      }
      if (news.listAskIsOver && !isMarkOver() && !mayMarkBeOver()) {
        report(
          "the mark",
          "must not",
          "the mark ends before a page past the own gaps and their saves"
        );
      }
      if (news.followsGone && !known.list.recovery?.isGone) {
        report("whole list", "must not", "the follows are gone, and the host has not said so");
      }
    };

    const checkNotices = (known: Known, news: SessionNews): void => {
      const { context, projectsOf } = { ...known.rights, ...facts.truth.service.contexts };
      const isOwn = known.list.context === context;
      const own = projectsOf(context);
      const due = [...lacks].filter((name) => isOwn && (name === OTHERS || own.includes(name)));
      const told = (news.notices ?? []).map((one) =>
        one.kind === "mail-may-be-missing" ? OTHERS : one.project
      );
      for (const name of told) {
        if (!lacks.has(name))
          report("save", "must not", `a notice names ${name}, and no answer explains it`);
      }
      const missing = due.find((name) => !told.includes(name));
      if (news.list !== undefined && missing !== undefined && same(news.list.at, known.list.at)) {
        report("save", "has to", `the host does not hear that mail of ${missing} may be missing`);
      }
    };

    const noteLacks = (one: SessionListLacks | undefined): void => {
      for (const project of one?.projects ?? []) lacks.add(project);
      if (one?.others) lacks.add(OTHERS);
    };

    const closeLacks = ({ notices }: SessionNews): void => {
      for (const one of notices ?? []) {
        lacks.delete(one.kind === "mail-may-be-missing" ? OTHERS : one.project);
      }
    };

    const checkSave = (known: Known, { news }: Save): void => {
      const { failed, failedAt } = state;
      if (failed !== undefined && facts.now() < failedAt + AGAIN_MS) {
        report(
          "save",
          "must not",
          `a save goes ${facts.now() - failedAt} ms after one that failed`
        );
      }
      const taken = checkList(known, news);
      checkAnswered(known, news, taken);
      checkTold({ facts, state, report }, known, news, taken);
      checkMark(known, news);
      checkNotices(known, news);
    };

    return (event) => {
      const { known } = facts;
      if (event.kind === "start") {
        const last = state.open?.news;
        const { savedList } = event.start;
        if (last?.list !== undefined && same(savedList?.at, last.list.at)) closeLacks(last);
        isPastGaps = false;
        marked.clear();
        hasListAnswer = false;
      }
      if (known === undefined) return;
      switch (event.kind) {
        case "save":
          checkSave(known, event.save);
          return;
        case "saved": {
          if (event.isSaved) closeLacks(event.save.news);
          return;
        }
        case "ask":
          if (known.list.recovery === undefined && ![...state.taken.values()].at(-1)?.needsHost) {
            report("add back", "must not", "the host is asked for its topics without a reason");
          }
          return;
        case "answer": {
          const { call, answered } = event;
          if (known.heard.has(call.id) || answered === undefined || !("result" in answered.answer))
            return;
          if (answered.verb === "list") {
            hasListAnswer = true;
            const { result } = answered.answer;
            if (result.status === "changed" || result.status === "no_list") noteLacks(result.lacks);
            if (result.status === "no_list") {
              isPastGaps = false;
              marked.clear();
            }
          }
          if (answered.verb !== "mail") return;
          const page = answered.answer.result;
          const through = Number([...page.through.values()][0]?.seq ?? 0n);
          const after = known.sent.get(call.id)?.number;
          const isOver = !page.more && page.retry_after_ms === undefined;
          const isPast =
            page.copies.length > 0 || (after !== undefined && through > after) || isOver;
          const isTaken =
            known.list.recovery === undefined && known.lanes.mail.open?.id === call.id;
          isPastGaps ||= isPast && isTaken;
          if (isTaken) for (const gap of page.gaps) marked.add(gapKey(gap));
          return;
        }
        case "finish":
          checkEnd(facts, known, report);
          return;
        default:
          return;
      }
    };
  };

function checkEnd(facts: Facts, known: Known, report: Parameters<MakeRules>[1]): void {
  if (known.connection === undefined || known.closing !== undefined) return;
  const { host, service } = facts.truth;
  const { entry } = service.stores.lists;
  const saved = host.savedList;
  if (entry === undefined || entry.isEnded) return;
  if (
    saved === undefined ||
    saved.at.logId !== entry.logId ||
    Number(saved.at.listSeq) !== entry.seq
  ) {
    report(
      "list in the end",
      "has to",
      `the host has the list ${saved?.at.listSeq}, and the service ${entry.seq}`
    );
  } else if (!same([...saved.topics].sort(), [...entry.topics].sort())) {
    report(
      "list in the end",
      "must not",
      `the host has ${saved.topics}, and the service ${entry.topics}`
    );
  }
}
