import {
  SESSION_CALL_REFUSALS,
  type SessionCallAnswer,
  type SessionCallRefusal,
  type SessionList,
} from "@legion/contracts/envoy-native";
import type { SessionAnswer } from "../../../src/native/session";
import { list } from "../session-bench";
import { hex } from "../session-orders/wire";

export const OTHER_STORE = "mailbox-2";
export const LONG_MS = 40_000;
export const SECOND_MS = 1_000;

/** @internal What the service keeps while it goes on answering in the same way. */
export class Service {
  list: SessionList = list;
  place = 0n;

  /** @internal The list in force once another one has been stored. */
  grows(change: Partial<SessionList> = {}): SessionList {
    this.list = { ...this.list, list_seq: this.list.list_seq + 1n, ...change };
    return this.list;
  }
}

/** @internal An answer as the library's caller hands it on, or that nothing readable comes, or nothing at all. */
export type Heard = SessionAnswer | "unreadable" | "silence";

export type Said<Result> =
  | { readonly result: Result }
  | { readonly refusal: SessionCallRefusal }
  | "unreadable"
  | "silence";

/** @internal `turn` counts how often this very answer has been given, from 1 on. */
export type Answer<Request, Result> = (
  request: Request,
  service: Service,
  turn: number
) => Said<Result>;

export type Answers<Request, Result> = Readonly<Record<string, Answer<Request, Result>>>;

const REFUSED: Readonly<Record<(typeof SESSION_CALL_REFUSALS)[number], SessionCallRefusal>> = {
  unavailable: { code: "unavailable", retry_after_ms: LONG_MS },
  bad_request: { code: "bad_request" },
  other_mailbox: { code: "other_mailbox", mailbox_id: OTHER_STORE },
  no_list: { code: "no_list" },
  list_too_large: { code: "list_too_large" },
};

const refusal = (refused: SessionCallRefusal) => (): Said<never> => ({ refusal: refused });

/** @internal What the service can say to each call instead of a result: every code that the decoders know, a code of a later release,
 * and what cannot be read. */
export const REFUSALS: Answers<unknown, never> = {
  ...Object.fromEntries(
    SESSION_CALL_REFUSALS.map((code) => [`refused, ${code}`, refusal(REFUSED[code])])
  ),
  "refused, unavailable for a second": refusal({ code: "unavailable", retry_after_ms: SECOND_MS }),
  "refused, unavailable for a millisecond": refusal({ code: "unavailable", retry_after_ms: 1 }),
  "refused, a code of a later release": refusal({ code: "later_word" }),
  unreadable: () => "unreadable",
  silence: () => "silence",
};

/** @internal Refusals of a call that names its mailbox. `of` keeps the new mailboxes of one kind of call apart from those of another. */
export const elsewhere = (of: string): Answers<{ readonly mailbox_id?: string }, never> => ({
  "refused, the other one of two mailboxes": ({ mailbox_id }) => ({
    refusal: { code: "other_mailbox", mailbox_id: otherOf(mailbox_id) },
  }),
  "refused, a new mailbox each time": (_request, _service, turn) => ({
    refusal: { code: "other_mailbox", mailbox_id: `${of}-${turn}` },
  }),
});

export const otherOf = (store: string | undefined): string =>
  store === OTHER_STORE ? "m1" : OTHER_STORE;

/** @internal Each answer goes through the text of the wire, so none is played that the decoder would not take. */
export const onTheWire =
  <Result extends Extract<SessionAnswer, { readonly result: unknown }>["result"]>(
    encode: (answer: SessionCallAnswer<Result>) => string,
    decode: (text: string) => SessionAnswer
  ) =>
  (said: Said<Result>, call: number): Heard => {
    if (typeof said === "string") return said;
    const request_id = hex(call, 32);
    return decode(
      "refusal" in said
        ? JSON.stringify({ request_id, refusal: said.refusal })
        : encode({ request_id, result: said.result })
    );
  };
