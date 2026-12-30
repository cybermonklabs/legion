import { type Follows, isRecoveryOpen } from "./follows";
import { afterList } from "./list-answer";
import { chain, type PendingChange } from "./session-changes";
import { afterSave, queueNews, removedBy, wordsAfter } from "./session-news";

/** The host has written this entry: what it says is settled now, on both sides. */
export function saveNews(state: Follows, id: number): Follows {
  const entry = state.news[0];
  if (entry?.id !== id) return state;
  const changes = new Map<string, PendingChange>();
  for (const [topic, word] of state.changes) {
    const { until } = word;
    const left = wordsAfter(chain(word), topic, entry.news);
    const last = left.at(-1);
    if (last === undefined) continue;
    const before = left.slice(0, -1);
    changes.set(topic, { ...last, topic, before, ...(until === undefined ? {} : { until }) });
  }
  const saved = new Set(state.saved);
  for (const topic of removedBy(entry.news))
    if (state.told.get(topic)?.notice === id) saved.add(topic);
  for (const word of entry.news.takenOn) if (word.reason === "move") saved.add(word.topic);
  const { listAsk, ...rest } = state;
  const savedList = afterSave(state.savedList, entry.news);
  return closeQuestion({
    ...rest,
    changes,
    saved,
    ...(savedList === undefined ? {} : { savedList }),
    ...(entry.news.pathChangeSaved === undefined
      ? {}
      : { pathChangeSaved: entry.news.pathChangeSaved }),
    news: state.news.slice(1),
    savedNews: id,
    ...(listAsk === undefined || entry.endsAsk === listAsk ? {} : { listAsk }),
    ...(entry.news.listWasAsked ? { listWasAsked: true } : {}),
    ...(entry.news.listAskIsOver ? { listWasAsked: false } : {}),
  });
}

/** A list that asked for the host's only because of the mark is taken in without it once the mark has ended. */
function closeQuestion(state: Follows): Follows {
  const { hostQuestion, ...rest } = state;
  return hostQuestion?.taken === undefined || !hostQuestion.isByMark || state.listWasAsked
    ? state
    : afterList(rest, hostQuestion.taken, false);
}

export function pastGaps(state: Follows): Follows {
  return isRecoveryOpen(state) && !state.news.some(({ news }) => news.listAskIsOver)
    ? { ...state, isPastGaps: true }
    : state;
}

export function endAsk(state: Follows): Follows {
  if (!state.isPastGaps || state.hostQuestion !== undefined) return state;
  const { isPastGaps, ...rest } = state;
  return queueNews(
    rest,
    { listAskIsOver: true },
    { holds: "host", ...(state.listAsk === undefined ? {} : { endsAsk: state.listAsk }) }
  );
}

/** The write that ends the mark has failed. Where something needs the mark by now, it stands, and the end goes later. */
export function askEndFailed(state: Follows, id: number): Follows {
  const [first, ...later] = state.news;
  if (first?.id !== id || !first.news.listAskIsOver) return state;
  if (state.hostQuestion?.taken !== undefined) return { ...state, isPastGaps: true, news: later };
  if (!later.some(({ news }) => news.listWasAsked)) return state;
  const news = later.filter(({ news }) => !news.listWasAsked);
  return { ...state, listWasAsked: true, news };
}
