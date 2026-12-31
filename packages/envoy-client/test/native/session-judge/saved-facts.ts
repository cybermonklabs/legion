import { answerGapFaults, answerGapSaved } from "./answer-gaps";
import { endedWith } from "./deferral";
import type { Facts } from "./facts";
import { endsMark, type Host, removedBy } from "./host";
import { newsFaults } from "./news";
import { lacksSaved, lacksUntold } from "./projects";
import { tellsRefusals } from "./refusals";
import { savedListFaults, tells } from "./removals";
import { matches, restorationFaults, restoredTopics, tellsRestored } from "./restoration";
import { takesWaiting } from "./taking";
import { atOf, isAt, type SessionNews } from "./types";

function gapFaults(facts: Facts, news: SessionNews, after: Host): readonly string[] {
  if (!news.listAskIsOver) return [];
  const { from, gaps, isLost, isShown } = facts.slept;
  const isGapOwed = [...gaps].some(([name, word]) => word === "has to" && !after.gaps.has(name));
  const isAsking =
    facts.question === "open" ||
    facts.listObservations.some((one) => !matches(news, one) && restoredTopics(one).length > 0);
  return [
    ...((from === undefined ? isLost : !isShown) || isGapOwed
      ? ["follows: the ask for the list is over before a page without a gap has shown it"]
      : []),
    ...(isAsking
      ? ["follows: the ask for the list is over before the host has saved the topics that it names"]
      : []),
  ];
}

const isWaiting = ({ waitingList }: Facts, { list }: SessionNews): boolean =>
  waitingList !== undefined && isAt(list?.at, atOf(waitingList.list));

export function savedFacts(
  facts: Facts,
  news: SessionNews,
  before: Host,
  after: Host,
  asked: Host["changes"]
): { readonly facts: Facts; readonly faults: readonly string[] } {
  const { slept } = facts;
  const saves = facts.saves + 1;
  const told = tells(facts.removals, news, saves);
  const lists = savedListFaults(facts.expected, news);
  const lacks = lacksSaved(facts.lacking, news);
  const at = facts.expected.findIndex((one) => isAt(news.list?.at, one));
  const adopted = at === -1 ? [asked] : facts.expected.slice(0, at + 1).map((one) => one.changes);
  const list = facts.expected[at];
  const joined = facts.expected.slice(0, Math.max(0, at));
  const { due, told: named } = facts.removals;
  const wasOff = new Set(
    before.topics.filter(
      (topic) =>
        joined.some(({ topics }) => !topics.includes(topic)) &&
        !named.has(topic) &&
        !due.some((one) => one.topic === topic)
    )
  );
  const wasOn = new Set(
    [...facts.toldOn].filter((topic) => joined.some(({ topics }) => topics.includes(topic)))
  );
  const refused = tellsRefusals(facts.refusals, news.refused, news.answered);
  const follows = new Set([...news.takenOn.map(({ topic }) => topic), ...after.topics]);
  const off = [...facts.toldOff, ...removedBy(news)].filter((topic) => !follows.has(topic));
  const answered = before.changes.filter(({ id }) => news.answered.includes(id));
  const gone = new Set([
    ...after.topics,
    ...[...news.takenOff, ...answered].map(({ topic }) => topic),
  ]);
  const on = [...facts.toldOn, ...news.takenOn.map(({ topic }) => topic)];
  const isOnNow = news.takenOn
    .map(({ topic }) => topic)
    .filter((topic) => news.list?.topics.includes(topic));
  const next: Facts = {
    ...facts,
    saves,
    lacking: lacks.lacking,
    toldOn: new Set(on.filter((topic) => !gone.has(topic))),
    slept: news.listAskIsOver
      ? { ...slept, isLost: slept.isLost && !slept.isShown, from: undefined, isShown: false }
      : slept,
    deferred: endedWith(facts.deferred, removedBy(news), after),
    toldOff: new Set(off),
    removals: told.removals,
    expected: lists.expected.map((one) =>
      isOnNow.length === 0 ? one : { ...one, promised: [...one.promised, ...isOnNow] }
    ),
    refusals: refused.refusals,
    listObservations: facts.listObservations.map((one) =>
      matches(news, one) || tellsRestored(news, one) ? { ...one, wasSaved: true } : one
    ),
  };
  return {
    facts: answerGapSaved(
      endsMark(news) && facts.waitingList?.isByMark ? takesWaiting(next, after) : next,
      news
    ),
    faults: [
      ...newsFaults(before, news, after, {
        asked,
        adopted,
        toldOff: facts.toldOff,
        wasOff,
        wasOn,
        ...(list && {
          later: list.later,
          isAddBack: list.isAddBack,
          promised: new Set(list.promised.filter((topic) => before.topics.includes(topic))),
        }),
      }),
      ...gapFaults(facts, news, after),
      ...answerGapFaults(facts, news, at, before),
      ...lacks.faults,
      ...restorationFaults(facts.listObservations, news, before),
      ...told.faults,
      ...(at === -1 && isWaiting(facts, news)
        ? ["follows: a list is saved before the host has named its own"]
        : lists.faults),
      ...refused.faults,
    ],
  };
}

/** @internal What an answer has said of the topics and no save has told the host. */
export function untold({ lacking, refusals, removals }: Facts): readonly string[] {
  return [
    ...lacksUntold(lacking),
    ...(removals.due.length > 0
      ? ["removals: the host never hears that the service took a topic off"]
      : []),
    ...([...removals.words.values()].some(({ isOwed }) => isOwed)
      ? ["removals: the service never hears that the host has saved a removal"]
      : []),
    ...(refusals.due.length > 0 ? ["follows: the host never hears of a refusal"] : []),
  ];
}
