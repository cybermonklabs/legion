import type { ListAt } from "../client";
import type { Statement } from "../judging";
import type { Due } from "./dues";
import { isSigningIn, isWaiting, type Known, newestWish } from "./known";
import { changeOf, type ListCall, type ListRequest } from "./known-list";
import type { MakeRules } from "./rules";
import type { SaveState } from "./save-state";

function sameAt(a: ListAt | undefined, b: ListAt | undefined): boolean {
  return a?.logId === b?.logId && a?.listSeq === b?.listSeq;
}

function textOf(at: ListAt | undefined): string {
  return at === undefined ? "no list" : `list ${at.listSeq} of ${at.logId}`;
}

function sameTopics(a: readonly string[], b: readonly string[]): boolean {
  const both = new Set([...a, ...b]);
  return both.size === new Set(a).size && both.size === new Set(b).size;
}

/** What each `list` asks for, and that it goes. */
export const listRules =
  (state: SaveState): MakeRules =>
  (facts, report, dues) => {
    let bases: (ListAt | undefined)[] = [];
    let wasChanged = false;

    const isHeld = (): boolean => state.isAsking || state.isHolding;

    dues.watch((): Due | undefined => {
      const { known } = facts;
      if (known === undefined || known.connection === undefined || known.closing) return undefined;
      const { list, lanes } = known;
      if (!isSigningIn(known) || isHeld()) return undefined;
      const { recovery } = list;
      const key = `${list.at?.listSeq} ${list.heardLog} ${known.connection}`;
      if (recovery === undefined) {
        const statement: Statement = state.hasRestored ? "add back" : "sign-in";
        return { statement, key, lane: lanes.list, text: "the sign-in does not go" };
      }
      const { host } = facts.truth;
      if (!host.listWasAsked && !list.isNew) {
        return {
          statement: "whole list",
          key,
          after: state.failedMost,
          text: "the mark is not saved",
        };
      }
      if (recovery.topics !== undefined) {
        return {
          statement: "whole list",
          key,
          lane: lanes.list,
          text: "the whole list does not go",
        };
      }
      const text = recovery.isGone
        ? "the host does not save that its follows are gone"
        : "the host is not asked";
      return { statement: "whole list", key: `${key} ask`, after: state.failedMost, text };
    });

    dues.watch((): Due | undefined => {
      const { known } = facts;
      if (known === undefined || known.connection === undefined || known.closing) return undefined;
      const { list, lanes, rights } = known;
      if (isSigningIn(known) || isHeld() || list.context !== rights.context) return undefined;
      const wish = list.wishes.find((one) => {
        const { topic, kind } = one.change;
        if (!isWaiting(one) || newestWish(known, topic) !== one) return false;
        return kind === "unfollow" || !state.isRemovalOpen(topic);
      });
      if (wish === undefined) return undefined;
      const { id, topic } = wish.change;
      const text = `no list asks for ${topic}`;
      return {
        statement: "wish",
        key: id,
        after: list.later.get(topic)?.most ?? 0,
        lane: lanes.list,
        text,
      };
    });

    const checkWishes = (known: Known, request: ListRequest): void => {
      for (const topic of [...request.add, ...request.remove]) {
        const wish = newestWish(known, topic);
        const kind = request.add.includes(topic) ? "follow" : "unfollow";
        if (wish?.change.kind !== kind) {
          report("wish", "must not", `a list has ${kind} ${topic} without a word of the host`);
        } else if (facts.now() < (known.list.later.get(topic)?.least ?? 0)) {
          report("waits", "must not", `${topic} goes again before its time`);
        }
        if (kind === "follow" && state.isRemovalOpen(topic)) {
          report("told", "must not", `${topic} is followed before the host has saved its removal`);
        }
      }
    };

    const checkWhole = (known: Known, request: ListRequest): void => {
      const { recovery, isNew } = known.list;
      const { host } = facts.truth;
      if (recovery === undefined) {
        report("whole list", "must not", "a whole list goes without a word that there is none");
        return;
      }
      if (!host.listWasAsked && !isNew) {
        report("whole list", "must not", "a whole list goes before the mark is saved");
        return;
      }
      if (recovery.topics === undefined) {
        const what = recovery.isGone
          ? "has saved that its follows are gone"
          : "has named its topics";
        report("whole list", "must not", `a whole list goes before the host ${what}`);
      } else if (!sameTopics(recovery.topics, request.add)) {
        const text = `the whole list has ${request.add}, and ${recovery.topics} is right`;
        report("whole list", "has to", text);
      }
    };

    const checkBase = (known: Known, request: ListRequest, base: ListAt | undefined): boolean => {
      const { list } = known;
      const isRetry = list.tries.size > 0 && bases.some((one) => sameAt(one, base));
      const right = request.whole ? list.recovery?.base : list.at;
      if (isRetry || sameAt(right, base)) return true;
      const isAnew = list.heardLog !== undefined || right?.logId !== base?.logId;
      if (base === undefined && list.heardLog !== undefined) return true;
      if (base !== undefined && !isAnew && base.listSeq > (right?.listSeq ?? 0n)) {
        report(
          "list in the end",
          "must not",
          `a list goes over ${textOf(base)}, which was never read`
        );
        return false;
      }
      report(
        "sign-in",
        "must not",
        `a list goes on ${textOf(base)}, and ${textOf(right)} is its base`
      );
      return true;
    };

    const checkSignIn = (known: Known, request: ListRequest): void => {
      const { list } = known;
      const isOwed = list.owesStart || list.heardLog !== undefined || list.recovery !== undefined;
      const hasChange = request.add.length + request.remove.length + request.saved.length > 0;
      if ((isOwed || list.owesRights) && hasChange && !request.whole) {
        report("sign-in", "must not", "the sign-in carries a change");
      }
      if (request.start && !isOwed && list.tries.size === 0) {
        const statement = wasChanged ? "add back" : "sign-in";
        report(statement, "must not", "a sign-in goes although none is owed");
      }
      if (isOwed && !request.start) report("sign-in", "has to", "the sign-in has no `start`");
      if (request.start !== (request.presence !== undefined)) {
        report("sign-in", "has to", "a sign-in and a presence do not go together");
      }
      if (request.new_session !== list.isNew) {
        report("sign-in", "must not", `the list says new_session ${request.new_session}`);
      }
    };

    const checkList = (known: Known, call: ListCall): void => {
      const request = changeOf(call);
      if (request === undefined || known.closing !== undefined) return;
      const base =
        request.base === null
          ? undefined
          : { logId: request.base.log_id, listSeq: request.base.list_seq };
      const isOwnBase = checkBase(known, request, base);
      if (known.list.tries.size === 0) bases = [];
      bases.push(base);
      if (!isOwnBase) return;
      checkSignIn(known, request);
      if (request.whole) checkWhole(known, request);
      else checkWishes(known, request);
    };

    return (event) => {
      const { known } = facts;
      if (event.kind === "start") {
        bases = [];
        wasChanged = false;
      }
      if (known === undefined) return;
      if (event.kind === "answer" && event.answered?.verb === "list") {
        const { answer } = event.answered;
        if ("result" in answer) wasChanged = answer.result.status === "changed";
      }
      if (event.kind !== "call") return;
      const { call } = event;
      if (call.verb === "mail" && isSigningIn(known)) {
        report("sign-in", "must not", "a read goes before the sign-in is stored");
      }
      if (call.verb === "list") checkList(known, call);
    };
  };
