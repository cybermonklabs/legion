import {
  Believer,
  Dropper,
  FirstWordKeeper,
  Hasty,
  hearing,
  Joiner,
  Keeper,
  Marker,
  MoveNamer,
  Mute,
  Nagger,
  Newcomer,
  NewFollower,
  NumberReader,
  OnceTeller,
  Parter,
  Presumer,
  Promiser,
  Repeater,
  Rusher,
  Splitter,
  saving,
  sending,
  Warner,
  waiting,
  withoutStay,
} from "./list-order-broken-clients";
import { SHORTER_WAIT_IN_NEXT_CALL, SHORTER_WAIT_IN_WHOLE_LIST } from "./list-order-calls-repaired";
import { BEAT, CALL, type Event, SAVE } from "./list-order-events";
import { BACK, MARK_ENDS } from "./list-order-known";
import type { ListLibrary } from "./list-order-library";
import { LOST_IN_ANOTHER_STAY, MADE_AND_ENDED } from "./list-order-told";

export interface BrokenList {
  readonly name: string;
  readonly statement: string;
  readonly Library: typeof ListLibrary;
  readonly order: readonly Event[];
}

export const BROKEN: readonly BrokenList[] = [
  {
    name: "saves the answer to a wish before the list that answers it",
    statement: "rule 7: a wish is told as answered before the list of its answer is saved",
    Library: Splitter,
    order: [...CALL, "the host follows u", ...CALL],
  },
  {
    name: "asks the host while the end of the mark is being saved",
    statement: "rule 9: the host is asked before the save that ends the mark has its result",
    Library: Hasty,
    order: [...MARK_ENDS, "the list is answered"],
  },
  {
    name: "tells a topic as back in each save until the first one is through",
    statement: "rule 10: a restored topic is told twice for one loss",
    Library: Repeater,
    order: [
      ...CALL,
      ...SAVE,
      "the log goes far back",
      ...BEAT,
      ...CALL,
      "the host gives its whole list",
      "another program follows u",
      "the service takes u off",
      ...BEAT,
    ],
  },
  {
    name: "keeps a save that the host has made",
    statement: "rule 10: a save stays behind by itself",
    Library: Keeper,
    order: CALL,
  },
  {
    name: "saves a topic that is back without a word",
    statement: "rule 10: a topic is back in the saved list without a word, or told without it",
    Library: Mute,
    order: [
      "the list is asked",
      "the service takes t off",
      ...BEAT,
      "the log gets another name, and the base still counts",
      ...BEAT,
      "t is open again, and another program follows it",
      "the list is judged",
      "the list is answered",
    ],
  },
  {
    name: "never says that the host has saved a removal, after a heartbeat from before that save",
    statement: 'rule 10: the next list after a save does not name its topic in "saved"',
    Library: sending((call) => ({ ...call, saved: [] })),
    order: [
      "the list is asked",
      "the list is judged",
      "the service takes t off",
      ...BEAT,
      BACK,
      "the save goes out",
      "a heartbeat goes out",
      "the heartbeat is judged",
      "the save succeeds",
      "the heartbeat is answered",
    ],
  },
  {
    name: "takes the answer to an older list for that to its sign-in",
    statement: "rule 13: an answer to a list that a sign-in has replaced is taken",
    Library: Believer,
    order: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the records of the session are restored",
      ...BEAT,
      "five seconds pass",
      "the list is asked once more",
      "the list is answered",
    ],
  },
  {
    name: "saves a list without the gap of its answer",
    statement: "rule 9: the gap of an answer is not saved with its list",
    Library: saving(({ gap, ...news }) => news),
    order: ["both stores come back under another name"],
  },
  {
    name: "saves the gap of an answer apart from its list",
    statement: "rule 9: the gap of an answer is saved apart from its list",
    Library: Parter,
    order: ["both stores come back under another name"],
  },
  {
    name: "tells the gap of an answer again with the next list",
    statement: "rule 9: a gap is told that no answer has named",
    Library: Warner,
    order: ["the host follows u", "both stores come back under another name"],
  },
  {
    name: "gives the gap of an answer another time",
    statement: "rule 9: the gap of an answer reaches the host in other words",
    Library: saving((news) =>
      news.gap === undefined ? news : { ...news, gap: { ...news.gap, since: 2 } }
    ),
    order: ["both stores come back under another name"],
  },
  {
    name: "does not say that the follows slept",
    statement: 'rule 9: "followsSlept" does not say whether a recovery is open',
    Library: saving((news) => {
      if (news.gap === undefined) return news;
      const { followsSlept: _slept, ...gap } = news.gap;
      return { ...news, gap };
    }),
    order: ["both stores come back under another name"],
  },
  {
    name: "says of each gap that the follows slept",
    statement: 'rule 9: "followsSlept" does not say whether a recovery is open',
    Library: saving((news) =>
      news.gap === undefined ? news : { ...news, gap: { ...news.gap, followsSlept: true } }
    ),
    order: [
      "the log goes back by one list and gives its number again",
      "another program follows t",
    ],
  },
  {
    name: "ends the mark beside the save of an answer's gap",
    statement: "rule 9: the mark is ended apart from the save of an answer's gap",
    Library: saving((news) => (news.gap?.followsSlept ? { ...news, listAskIsOver: true } : news)),
    order: ["both stores come back under another name"],
  },
  {
    name: "marks its record again after a further no_list",
    statement: "rule 9: the mark is written without no_list",
    Library: Marker,
    order: ["the list is lost", "the next whole list is refused"],
  },
  {
    name: "sends no last_write",
    statement: 'rule 7: a whole list goes without the words of its "no_list"',
    Library: sending((call) => (call.whole ? { ...call, last_write: null } : call)),
    order: ["both stores come back under another name"],
  },
  {
    name: "sends no came_by",
    statement: 'rule 7: a whole list goes without the words of its "no_list"',
    Library: sending((call) => (call.whole ? { ...call, came_by: null } : call)),
    order: ["the session comes back by a new move"],
  },
  {
    name: "keeps the words of the first no_list",
    statement: 'rule 7: a whole list goes without the words of its "no_list"',
    Library: FirstWordKeeper,
    order: [
      "the session comes back by a new move",
      "the list is asked",
      "the list is judged",
      "the session comes back by a new move",
    ],
  },
  {
    name: "saves a list without its write",
    statement: "rule 7: a list is saved under another number or write than its own",
    Library: saving((news) =>
      news.list === undefined
        ? news
        : { ...news, list: { ...news.list, at: { ...news.list.at, write: "" } } }
    ),
    order: [...CALL],
  },
  {
    name: "saves a list without its stay",
    statement: "rule 7: a list is saved under another stay than its own",
    Library: saving((news) => {
      if (news.list === undefined) return news;
      const { cameBy: _stay, ...at } = news.list.at;
      return { ...news, list: { ...news.list, at } };
    }),
    order: ["the session comes back by a new move"],
  },
  {
    name: "names a list by its number alone",
    statement: "rule 7: a list goes on another base than the last list taken in",
    Library: sending((call) => ({
      ...call,
      base: call.base === null ? null : { ...call.base, write: "" },
    })),
    order: [...CALL],
  },
  {
    name: "compares the lists of two stays",
    statement: "rule 10: a topic that another program ended is told without a cause",
    Library: hearing(withoutStay),
    order: ["the session comes back by a new move", "another program signs in"],
  },
  {
    name: "sends its saved list in another stay",
    statement: "rule 7: the host is not asked for its list",
    Library: hearing(withoutStay),
    order: ["the session comes back by a new move"],
  },
  {
    name: "reads the number alone in a heartbeat",
    statement: "rule 13: another number in a heartbeat starts no list",
    Library: NumberReader,
    order: [
      "the list is asked",
      "the list is judged",
      "the log goes back by one list and gives its number again",
      "another program follows u",
    ],
  },
  {
    name: "names a topic that the service added in saved",
    statement: 'rule 10: "saved" names a topic that the host has not saved',
    Library: MoveNamer,
    order: [
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      "t is open again, and another program follows it",
      "the program starts again",
      "the list is asked",
      "a move adds t",
      "the list is judged",
      "the list is answered",
      ...SAVE,
      "the list is asked",
      "the host ends u",
      "the list is judged",
      "the log comes back under another name",
    ],
  },
  {
    name: "tells an added topic that the saved list has",
    statement: "rule 25: a topic is told as added after a move without a cause",
    Library: Newcomer,
    order: ["the host ends t", "a move adds u"],
  },
  {
    name: "tells the same refusal again",
    statement: "rule 10: a topic is told as refused without a cause",
    Library: Nagger,
    order: [
      "the service takes t off",
      "a move adds t",
      ...CALL,
      ...SAVE,
      ...CALL,
      ...SAVE,
      "a move adds t",
    ],
  },
  {
    name: "never tells a second refusal of a topic",
    statement: "rule 10: a refused topic is not told",
    Library: OnceTeller,
    order: [
      "the service takes t off",
      "the list is lost",
      ...CALL,
      ...SAVE,
      "the list is asked",
      "the host follows t",
    ],
  },
  {
    name: "drops the waits of its follows with a remembered whole list",
    statement: "rule 11: a follow goes before the time that the service named for its topic",
    Library: Rusher,
    order: [
      "t cannot be judged",
      "the host ends t",
      ...CALL,
      ...SAVE,
      ...CALL,
      ...SAVE,
      "the host follows t",
      ...CALL,
      ...SAVE,
      "the list is lost",
      ...BEAT,
      ...CALL,
      ...SAVE,
      ...CALL,
    ],
  },
  {
    name: "waits for two times of a topic one after the other",
    statement: "rule 7: a wish of the host does not go",
    Library: waiting((older, newer) => older + newer),
    order: SHORTER_WAIT_IN_WHOLE_LIST,
  },
  {
    name: "waits for the older time of a topic also after its follow has gone",
    statement: "rule 7: a wish of the host does not go",
    Library: waiting(Math.max),
    order: SHORTER_WAIT_IN_NEXT_CALL,
  },
  {
    name: "leaves a topic that waits out of the next whole list",
    statement: "rule 7: a whole list lacks a topic whose follow still waits",
    Library: sending((call) => {
      const waiting = call.changes.map(({ topic }) => topic);
      const add = call.add.filter((topic) => !waiting.includes(topic));
      return call.whole ? { ...call, add, changes: [] } : call;
    }),
    order: [
      "t cannot be judged",
      "the list is lost",
      ...CALL,
      ...SAVE,
      ...CALL,
      ...SAVE,
      "the list is lost",
    ],
  },
  {
    name: "names a new follow in a whole list",
    statement: "rule 7: a whole list has a topic too many",
    Library: NewFollower,
    order: ["the host follows u", "the list is lost"],
  },
  {
    name: "joins the save that makes a follow with the one that answers it",
    statement: "rule 7: one save makes a wish and answers it",
    Library: Joiner,
    order: MADE_AND_ENDED,
  },
  {
    name: "drops each follow of a topic that the host has already",
    statement: "rule 7: a topic of the host is gone without a word after a heartbeat",
    Library: Dropper,
    order: [
      "the session comes back by a new move",
      "another program signs in",
      ...CALL,
      ...SAVE,
      "the host follows t",
    ],
  },
  {
    name: "takes a follow that never went out for the cause of a topic that another program added",
    statement: "rule 10: a topic that another program added is not told",
    Library: Presumer,
    order: ["the host follows u", "the host ends u", "another program follows u"],
  },
  {
    name: "keeps silent on a topic that is gone while the save waits that tells it as back",
    statement: "rule 10: a topic that another program ended is not told",
    Library: Promiser,
    order: LOST_IN_ANOTHER_STAY,
  },
];
