import { type Follows, isRecoveryOpen } from "./follows";
import { afterList } from "./list-answer";
import { chain, type PendingChange, waitOf } from "./session-changes";
import { afterSave, movedBy, queueNews, removedBy, wordsAfter } from "./session-news";

export function saveNews(state: Follows, id: number): Follows {
  const entry = state.news[0];
  if (entry?.id !== id) return state;
  const changes = new Map<string, PendingChange>();
  for (const [topic, word] of state.changes) {
    const left = wordsAfter(chain(word), topic, entry.news);
    const last = left.at(-1);
    if (last === undefined) continue;
    const before = left.slice(0, -1);
    changes.set(topic, { ...last, topic, before, ...waitOf(last, word) });
  }
  const saved = new Map(state.saved);
  for (const topic of removedBy(entry.news))
    if (state.told.get(topic)?.notice === id) saved.set(topic, { notice: id, isMove: false });
  for (const topic of movedBy(entry.news)) saved.set(topic, { notice: id, isMove: true });
  const waiting = new Set([...changes.values()].flatMap(chain).map(({ id }) => id));
  const { listAsk, isPastGaps, ...rest } = state;
  const isAskOver = listAsk === undefined || entry.endsAsk === listAsk;
  const savedList = afterSave(state.savedList, entry.news);
  return closeQuestion({
    ...rest,
    changes,
    split: state.split
      .map((ids) => ids.filter((word) => waiting.has(word)))
      .filter(({ length }) => length > 0),
    saved,
    ...(savedList === undefined ? {} : { savedList }),
    ...(entry.news.pathChangeSaved === undefined
      ? {}
      : { pathChangeSaved: entry.news.pathChangeSaved }),
    news: state.news.slice(1),
    savedNews: id,
    ...(isAskOver ? {} : { listAsk, ...(isPastGaps === undefined ? {} : { isPastGaps }) }),
    ...(entry.news.listWasAsked ? { listWasAsked: true } : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  });
}

function closeQuestion(state: Follows): Follows {
  const { hostQuestion, ...rest } = state;
  return hostQuestion?.taken === undefined || !hostQuestion.isByMark || state.listWasAsked
    ? state
    : afterList(rest, hostQuestion.taken, false);
}

export function pastGaps(state: Follows): Follows {
  return isRecoveryOpen(state) && !state.isPastGaps ? { ...state, isPastGaps: true } : state;
}

export function endAsk(state: Follows): Follows {
  const { listAsk } = state;
  if (
    !state.isPastGaps ||
    listAsk === undefined ||
    state.hostQuestion !== undefined ||
    state.news.some(({ endsAsk }) => endsAsk === listAsk)
  )
    return state;
  return queueNews(state, { listAskIsOver: true }, { holds: "host", endsAsk: listAsk });
}

export function askEndFailed(state: Follows): Follows {
  const [first, ...later] = state.news;
  if (!first?.news.listAskIsOver) return state;
  if (state.hostQuestion?.taken !== undefined) return { ...state, news: later };
  if (!later.some(({ news }) => news.listWasAsked)) return state;
  const news = later.filter(({ news }) => !news.listWasAsked);
  return { ...state, news };
}
