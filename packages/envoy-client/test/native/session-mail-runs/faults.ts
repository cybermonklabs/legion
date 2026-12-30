import { decodeSessionMailRequest, encodeSessionMailAnswer } from "@legion/contracts/envoy-native";
import { ms, type Times } from "./clock";
import type { FaultAt, FaultTarget, Reached, RunWorld } from "./data";
import type { RunEvent } from "./events";
import { SESSION } from "./messages";
import { type Request, refusedText, requestIdOf } from "./service";
import { placeText } from "./service-page";
import type { Stores } from "./stores";

/** Counts the places at which a fault can be, and names the one that is due at the place just reached. */
export class FaultCounter {
  readonly #counts: Record<FaultTarget, number> = {
    heartbeat: 0,
    list: 0,
    mail: 0,
    receipt: 0,
    refuse: 0,
    live: 0,
    save: 0,
    whole: 0,
    give: 0,
  };
  readonly #due: FaultAt | undefined;

  constructor(due: FaultAt | undefined) {
    this.#due = due;
  }

  reach(target: FaultTarget): string | undefined {
    this.#counts[target] += 1;
    const due = this.#due;
    return due?.target === target && due.nth === this.#counts[target] ? due.fault : undefined;
  }

  get reached(): Reached {
    return { ...this.#counts };
  }
}

/** Finds the heartbeats with nothing but heartbeats around them. The first two and the last of each row are not named. */
export class QuietHeartbeats {
  readonly found = new Set<number>();
  #count = 0;
  #row = 0;
  #isQuiet = false;

  take(event: RunEvent): void {
    if (!("call" in event) || event.call.verb !== "heartbeat") {
      this.#isQuiet = false;
      return;
    }
    if (event.kind !== "call") return;
    this.#count += 1;
    this.#row = this.#isQuiet ? this.#row + 1 : 0;
    this.#isQuiet = true;
    if (this.#row >= 3) this.found.add(this.#count - 1);
  }
}

/**
 * What becomes of one request. Every time counts from the sending. `served` are the times at which the service takes it
 * in, each with the time of its answer, and `others` are texts that the service did not make from its stores.
 */
export interface Way {
  readonly served: readonly { readonly at: number; readonly answerAt: number | undefined }[];
  readonly others: readonly { readonly at: number; readonly text: string }[];
  readonly breaksAt?: number;
  readonly crashesAt?: number;
  readonly change?: (text: string) => string;
}

const UNREADABLE = '{"form":"later"}';
const SHORT_WAIT_MS = 10;
const TWICE_MS = 1_000;
const SLOW_MS = 3_000;

export function wayOf(
  fault: string | undefined,
  world: RunWorld,
  times: Times,
  request: Request,
  stores: () => Stores,
  answerAfter: number
): Way {
  const at = times.serveAfter;
  const answerAt = Math.max(answerAfter, at);
  const late = ms(world.late);
  const twice = ms(world.twice_after);
  const wait = ms(world.unavailable);
  const once = { served: [{ at, answerAt }], others: [] };
  const unserved = { served: [], others: [] };
  const silent = { served: [{ at, answerAt: undefined }], others: [] };
  switch (fault) {
    case "request_lost":
      return unserved;
    case "request_late":
      return { served: [{ at: late, answerAt: late + answerAt - at }], others: [] };
    case "request_twice":
      return {
        served: [
          { at, answerAt },
          { at: at + TWICE_MS, answerAt: answerAt + TWICE_MS },
        ],
        others: [],
      };
    case "answer_lost":
      return silent;
    case "answer_late":
      return { served: [{ at, answerAt: at + late }], others: [] };
    case "answer_slow":
      return { served: [{ at, answerAt: SLOW_MS }], others: [] };
    case "answer_unreadable":
      return { ...once, change: () => UNREADABLE };
    case "answer_unavailable":
      return { served: [], others: [{ at: answerAt, text: refusedText(request, wait) }] };
    case "answer_unavailable_short":
      return { served: [], others: [{ at: answerAt, text: refusedText(request, SHORT_WAIT_MS) }] };
    case "answer_malformed":
      return { served: [], others: [{ at: answerAt, text: refusedText(request, undefined) }] };
    case "two_answers":
      return { ...once, others: [{ at: answerAt + twice, text: refusedText(request, wait) }] };
    case "two_answers_other_first":
      return {
        served: [{ at, answerAt: answerAt + twice }],
        others: [{ at: answerAt, text: refusedText(request, wait) }],
      };
    case "connection_breaks":
      return { ...silent, breaksAt: at };
    case "crash_before_answer":
      return { ...silent, crashesAt: at };
    case "crash_after_answer":
      return { ...once, crashesAt: answerAt };
    case "mail_part_unreadable":
      return { ...once, change: mailPartUnreadable };
    case "page_says_more":
      return { ...once, change: () => emptyPage(request, stores(), true) };
    case "page_without_own":
      return { ...once, change: () => pageWithoutOwn(request, stores()) };
    default:
      return once;
  }
}

function mailPartUnreadable(text: string): string {
  return text.replace(/"newest":\{("[^"]+"):(\d+)/, '"newest":{$1:"$2"');
}

function emptyPage(request: Request, stores: Stores, more: boolean): string {
  const { after } = decodeSessionMailRequest(request.body);
  const { place } = stores.records;
  const seq = after.get(SESSION);
  const through = placeText(seq === undefined ? place : { ...place, seq: Number(seq) });
  return encodeSessionMailAnswer({
    request_id: requestIdOf(request),
    result: {
      mailbox_id: stores.mailboxes.id,
      log_id: stores.log.id,
      through: new Map([[SESSION, through]]),
      more,
      gaps: [],
      given_again: [],
      copies: [],
    },
  });
}

function pageWithoutOwn(request: Request, stores: Stores): string {
  return emptyPage(request, stores, false).replace(/"through":\{.*?\}\}/, '"through":{}');
}
