import type { Facts } from "./facts";
import { type Host, removedBy } from "./host";
import { newsFaults } from "./news";
import { tellsRefusals } from "./refusals";
import { savedListFaults, tells } from "./removals";
import { matches, restorationFaults, tellsRestored } from "./restoration";
import { takesWaiting } from "./taking";
import type { SessionNews } from "./types";

function gapFaults(facts: Facts, news: SessionNews, after: Host): readonly string[] {
  const isGapOwed = [...facts.slept.gaps].some(
    ([name, word]) => word === "has to" && !after.gaps.has(name)
  );
  if (news.listAskIsOver && (facts.slept.isLost || facts.slept.after !== undefined || isGapOwed))
    return ["follows: the ask for the list is over before a page without a gap has shown it"];
  return [];
}

const isWaiting = ({ waitingList }: Facts, { list }: SessionNews): boolean =>
  waitingList !== undefined &&
  waitingList.list.log_id === list?.at.logId &&
  waitingList.list.list_seq === list.at.listSeq;

export function savedFacts(
  facts: Facts,
  news: SessionNews,
  before: Host,
  after: Host,
  asked: Host["changes"]
): { readonly facts: Facts; readonly faults: readonly string[] } {
  const saves = facts.saves + 1;
  const told = tells(facts.removals, news, saves);
  const lists = savedListFaults(facts.expected, news);
  const refused = tellsRefusals(facts.refusals, news.refused, news.answered);
  const follows = new Set([...news.takenOn.map(({ topic }) => topic), ...after.topics]);
  const off = [...facts.toldOff, ...removedBy(news)].filter((topic) => !follows.has(topic));
  const next: Facts = {
    ...facts,
    saves,
    slept: news.listAskIsOver ? { ...facts.slept, from: undefined } : facts.slept,
    toldOff: new Set(off),
    removals: told.removals,
    expected: lists.expected,
    refusals: refused.refusals,
    listObservations: facts.listObservations.map((one) =>
      matches(news, one) || tellsRestored(news, one) ? { ...one, wasSaved: true } : one
    ),
  };
  return {
    facts: news.listAskIsOver && facts.waitingList?.isByMark ? takesWaiting(next, after) : next,
    faults: [
      ...newsFaults(before, news, after, { asked, toldOff: facts.toldOff }),
      ...gapFaults(facts, news, after),
      ...restorationFaults(facts.listObservations, news, before),
      ...told.faults,
      ...(isWaiting(facts, news)
        ? ["follows: a list is saved before the host has named its own"]
        : lists.faults),
      ...refused.faults,
    ],
  };
}

/** @internal What an answer has said of the topics and no save has told the host. */
export function untold({ refusals, removals }: Facts): readonly string[] {
  return [
    ...(removals.due.length > 0
      ? ["removals: the host never hears that the service took a topic off"]
      : []),
    ...(removals.words.size > 0
      ? ["removals: the service never hears that the host has saved a removal"]
      : []),
    ...(refusals.due.length > 0 ? ["follows: the host never hears of a refusal"] : []),
  ];
}
