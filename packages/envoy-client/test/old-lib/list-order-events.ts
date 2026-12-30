import { T, U } from "./list-order-service";
import type { ListOrder } from "./list-orders";

export const EVENTS = {
  "the program is the first of a new session": (one) => one.startsNew(),
  "the program starts with the mark of an open recovery": (one) => one.startsMarked(),
  "the host follows t": (one) => one.wants(T, "follow"),
  "the host ends t": (one) => one.wants(T, "unfollow"),
  "the host follows u": (one) => one.wants(U, "follow"),
  "the host ends u": (one) => one.wants(U, "unfollow"),
  "the list is asked": (one) => one.asks(false),
  "the list is asked once more": (one) => one.asks(true),
  "the list is judged": (one) => one.judges("oldest"),
  "the newest try is judged": (one) => one.judges("newest"),
  "the list is answered": (one) => one.isAnswered("oldest"),
  "the newest try is answered": (one) => one.isAnswered("second"),
  "a second answer to the same request arrives": (one) => one.isAnsweredAgain(),
  "an answer is lost": (one) => one.loses(),
  "the save goes out": (one) => one.saves(),
  "the save succeeds": (one) => one.hasSaved(),
  "the save fails": (one) => one.hasNotSaved(),
  "the host gives its whole list": (one) => one.gives(true),
  "the host does not know its list": (one) => one.gives(false),
  "the host puts off its whole list": (one) => one.putsOff(),
  "another program signs in": (one) => one.service.anotherSignsIn(),
  "another program follows t": (one) => one.service.anotherChanges(T, true),
  "another program ends t": (one) => one.service.anotherChanges(T, false),
  "another program follows u": (one) => one.service.anotherChanges(U, true),
  "another program ends u": (one) => one.service.anotherChanges(U, false),
  "the service takes t off": (one) => one.service.takesOff(T),
  "t is open again": (one) => one.service.opens(T),
  "t is open again, and another program follows it": (one) =>
    one.service.opens(T) && one.service.anotherChanges(T, true),
  "the service takes u off": (one) => one.service.takesOff(U),
  "u is open again": (one) => one.service.opens(U),
  "t cannot be judged": (one) => one.service.canJudge(T, false),
  "t can be judged": (one) => one.service.canJudge(T, true),
  "u cannot be judged": (one) => one.service.canJudge(U, false),
  "u can be judged": (one) => one.service.canJudge(U, true),
  "a list has room for one topic": (one) => one.service.hasRoomForOne(true),
  "a list has room for all": (one) => one.service.hasRoomForOne(false),
  "the list is lost": (one) => one.service.forgets(),
  "the log goes back by one list": (one) => one.service.goesBack(),
  "the log goes far back": (one) => one.service.goesFarBack(),
  "the log comes back under another name": (one) => one.service.isRenamed(false),
  "both stores come back under another name": (one) => one.service.isRenamed(true),
  "the records of the session are restored": (one) => one.service.restoresRecords(),
  "a heartbeat goes out": (one) => one.beats(),
  "the heartbeat is answered": (one) => one.isBeaten(),
  "a live copy names another log": (one) => one.hearsOtherLog(),
  "the rights change": (one) => one.connects("rights"),
  "the connection breaks": (one) => one.connects("breaks"),
  "the program starts again": (one) => one.startsAgain(true),
  "the program starts again without its saved list": (one) => one.startsAgain(false),
  "a page shows a gap": (one) => one.hasGap(true),
  "the gap is saved": (one) => one.hasGap(false),
  "a page is past the gaps": (one) => one.isPastGaps(),
} satisfies Record<string, (one: ListOrder) => boolean>;

export type Event = keyof typeof EVENTS;

export const CALL: readonly Event[] = [
  "the list is asked",
  "the list is judged",
  "the list is answered",
];
export const BEAT: readonly Event[] = ["a heartbeat goes out", "the heartbeat is answered"];
export const SAVE: readonly Event[] = ["the save goes out", "the save succeeds"];
