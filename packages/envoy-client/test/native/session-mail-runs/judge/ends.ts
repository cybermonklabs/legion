import type { Call } from "../events";
import type { Due } from "./dues";
import type { Known } from "./known";
import { placeOwed } from "./known-mail";
import type { MakeRules } from "./rules";

const ANSWER_MS = 5_000;
const LEAST_AGAIN_MS = 250;
const SHARE_MS = 1_500;

interface End {
  lastAt: number;
  isAnswered: boolean;
}

function isSurelyBusy(known: Known): boolean {
  const { mail, lanes } = known;
  const place = placeOwed(known);
  const isPlaceOwed = mail.hasPage && place !== undefined && place.seq > (mail.answered?.seq ?? -1);
  return (
    mail.open.size > 0 ||
    lanes.receipt.open !== undefined ||
    mail.gapsOwed.size > 0 ||
    [...mail.refusalsOwed.values()].some(({ mayBeOver }) => !mayBeOver) ||
    (mail.newest !== undefined && !mail.newest.isConfirmed) ||
    isPlaceOwed
  );
}

function mayBeBusy(known: Known): boolean {
  const lanes = [known.lanes.receipt, ...known.refusals.values()];
  return isSurelyBusy(known) || lanes.some(({ step }) => step > 0);
}

/** What a program does once its host has told it to stop, or that the session is over for good. */
export const endRules: MakeRules = (facts, report, dues) => {
  const ends = new Map<"presence" | "list", End>();
  const signIns = new Set<number>();
  const isSigningIn = ({ list, heard }: Known) =>
    [...signIns].some((id) => list.tries.has(id) && !heard.has(id));

  const owed = (what: "presence" | "list"): Due | undefined => {
    const { known } = facts;
    if (known?.closing === undefined || known.connection === undefined) return undefined;
    const { kind, bound } = known.closing;
    if (what === "list" && (kind === "stop" || known.list.listId === undefined)) return undefined;
    const end = ends.get(what);
    if (end?.isAnswered) return undefined;
    const isRepeat = end !== undefined;
    const isWaiting =
      !isRepeat && (mayBeBusy(known) || (kind === "end" && known.list.tries.size > 0));
    return {
      statement: what === "list" || isRepeat ? "end for good" : "stop",
      key: `${what} ${end?.lastAt} ${isWaiting}`,
      after: isWaiting ? bound - SHARE_MS : 0,
      text: `the end of the ${what} does not go`,
    };
  };
  dues.watch(() => owed("presence"));
  dues.watch(() => owed("list"));

  const checkCall = (known: Known, call: Call): void => {
    const { closing, list } = known;
    const now = facts.now();
    const isEnd = "end" in call.request;
    if (closing === undefined) {
      if (isEnd)
        report("stop", "must not", `an end of ${call.verb} goes without a word of the host`);
      return;
    }
    const isForGood = closing.kind === "end";
    if (!isEnd) {
      if (call.verb === "list" && isForGood) {
        report("end for good", "must not", "a list goes after the word that the session is over");
      } else if (known.hasEnded) {
        const statement = isForGood ? "end for good" : "stop";
        report(statement, "must not", `a ${call.verb} goes after the end`);
      }
      return;
    }
    const what = call.verb === "list" ? "list" : "presence";
    if (call.verb === "list" && "end" in call.request) {
      if (!isForGood) report("stop", "must not", "the list ends although the program only stops");
      const { list_id: id } = call.request;
      if (id !== list.listId) {
        report(
          "end for good",
          "must not",
          `the end names the list ${id}, and ${list.listId} is its own`
        );
      }
    }
    const end = ends.get(what);
    if (end !== undefined && now - end.lastAt < LEAST_AGAIN_MS) {
      report(
        "end for good",
        "must not",
        `the end of the ${what} goes again after ${now - end.lastAt} ms`
      );
    }
    const isBusy = isSurelyBusy(known) || (isForGood && isSigningIn(known));
    if (end === undefined && isBusy && now < closing.bound - ANSWER_MS) {
      report("stop", "must not", `the end of the ${what} goes while the program still waits`);
    }
    ends.set(what, { lastAt: now, isAnswered: end?.isAnswered ?? false });
  };

  return (event) => {
    if (event.kind === "start") {
      ends.clear();
      signIns.clear();
    }
    const { known } = facts;
    if (known === undefined) return;
    if (event.kind === "give" && known.closing !== undefined) {
      report("stop", "must not", "a copy starts after the word of the host");
    }
    if (event.kind === "call") {
      const { request, id } = event.call;
      if ("start" in request && request.start) signIns.add(id);
      checkCall(known, event.call);
    }
    if (event.kind === "answer" && event.answered !== undefined && "end" in event.call.request) {
      const end = ends.get(event.call.verb === "list" ? "list" : "presence");
      if (end !== undefined && "result" in event.answered.answer) end.isAnswered = true;
    }
    if (event.kind !== "gone" || event.isCrash || known.connection === undefined) return;
    const hadTime = facts.now() - known.connectedAt >= LEAST_AGAIN_MS;
    if (!ends.has("presence") && hadTime) {
      report("stop", "must not", "the program is gone before the end of its presence");
    }
  };
};
