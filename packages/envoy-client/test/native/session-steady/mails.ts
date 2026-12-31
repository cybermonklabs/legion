import type {
  SessionMailCopy,
  SessionMailPage,
  SessionMailRequest,
} from "@legion/contracts/envoy-native";
import { copy, gap, page, session } from "../session-bench";
import { hex } from "../session-orders/wire";
import { type Answer, type Answers, elsewhere, LONG_MS, OTHER_STORE, REFUSALS } from "./service";

type Read = Omit<SessionMailRequest, "request_id">;
type MailAnswer = Answer<Read, SessionMailPage>;

const NEWEST = 3n;

const copyOf = (seq: number, change: Partial<SessionMailCopy> = {}): SessionMailCopy =>
  copy(seq, {
    message_id: hex(seq, 64),
    first_at: 1,
    handled_elsewhere: "no",
    ...change,
  });

const after = ({ after: places }: Read): bigint => places.get(session) ?? 0n;

/** @internal A page up to `through` in the mailbox that the read names. */
const pageOf = (
  { mailbox_id = "m1" }: Read,
  copies: readonly SessionMailCopy[],
  through: bigint,
  rest: Partial<SessionMailPage> = {}
): { readonly result: SessionMailPage } => ({
  result: page(copies, through, { mailbox_id, ...rest }),
});

const ofStore = (store: string, copies = [copyOf(1), copyOf(2)]): MailAnswer => {
  return () => ({ result: page(copies, undefined, { mailbox_id: store }) });
};

const ofLog = (log_id: string): MailAnswer => {
  return (read) =>
    pageOf(read, [], 0n, {
      log_id,
      through: new Map([[session, { seq: 0n, log_seq: 0n, log_id }]]),
    });
};

/** @internal What the service can answer to a read, the right answer first. */
export const MAILS: Answers<Read, SessionMailPage> = {
  right: (read, { place }) => {
    if (read.mailbox_id !== undefined && read.mailbox_id !== "m1")
      return { refusal: { code: "other_mailbox", mailbox_id: "m1" } };
    const from = read.after.get(session) ?? place;
    const next = [1, 2, 3].filter((seq) => BigInt(seq) > from);
    return pageOf(
      read,
      next.map((seq) => copyOf(seq)),
      NEWEST
    );
  },
  ...REFUSALS,
  ...elsewhere("read"),
  "the same three copies": (read) => pageOf(read, [copyOf(1), copyOf(2), copyOf(3)], NEWEST),
  "an empty page up to its start": (read) => pageOf(read, [], after(read)),
  "an empty page up to the newest": (read) => pageOf(read, [], NEWEST),
  "an empty page up to its reach": (read) => pageOf(read, [], read.reach ?? NEWEST),
  "an empty page below its start": (read) => {
    const from = after(read);
    return pageOf(read, [], from > 0n ? from - 1n : 0n);
  },
  "more, and nothing further": (read) => pageOf(read, [], after(read), { more: true }),
  "more, and the first copy each time": (read) => pageOf(read, [copyOf(1)], 1n, { more: true }),
  "a wait": (read) => pageOf(read, [], after(read), { retry_after_ms: LONG_MS }),
  "two copies and a wait": (read) =>
    pageOf(read, [copyOf(1), copyOf(2)], 2n, { retry_after_ms: LONG_MS }),
  "a page that names no mailbox, and a wait": (read) =>
    pageOf(read, [], 0n, { through: new Map(), retry_after_ms: LONG_MS }),
  "a page of another mailbox": ofStore(OTHER_STORE),
  "a page of two mailboxes in turn": (read, service, turn) =>
    ofStore(turn % 2 === 1 ? OTHER_STORE : "m1")(read, service, turn),
  "an empty page of two mailboxes in turn": (_read, _service, turn) => ({
    result: page([], 0n, { mailbox_id: turn % 2 === 1 ? OTHER_STORE : "m1" }),
  }),
  "a page of a new mailbox each time": (read, service, turn) =>
    ofStore(`page-${turn}`, [copyOf(1)])(read, service, turn),
  "a page of another mailbox, and to a read that names one the other of two": (
    read,
    service,
    turn
  ) =>
    read.mailbox_id === undefined
      ? ofStore(OTHER_STORE)(read, service, turn)
      : {
          refusal: {
            code: "other_mailbox",
            mailbox_id: read.mailbox_id === OTHER_STORE ? "m1" : OTHER_STORE,
          },
        },
  "a new mailbox to each read, as a page or as a refusal": (read, service, turn) =>
    read.mailbox_id === undefined
      ? ofStore(`page-${turn}`, [copyOf(1)])(read, service, turn)
      : { refusal: { code: "other_mailbox", mailbox_id: `page-${turn}` } },
  "a page of another log": ofLog("l2"),
  "a page of a new log each time": (read, service, turn) =>
    ofLog(`log-${turn}`)(read, service, turn),
  "the same gap each time": (read) =>
    pageOf(read, [], after(read), { gaps: [{ ...gap(), mailbox_id: read.mailbox_id ?? "m1" }] }),
  "a new gap each time": (read, _service, turn) =>
    pageOf(read, [], after(read), {
      gaps: [{ ...gap(10 + turn), mailbox_id: read.mailbox_id ?? "m1" }],
    }),
  "the same copy given again each time": (read) =>
    pageOf(read, [], after(read), { given_again: [{ ...copyOf(1), given_at: 1 }] }),
  "a copy given again at a new time": (read, _service, turn) =>
    pageOf(read, [], after(read), { given_again: [{ ...copyOf(1), given_at: turn }] }),
  "a copy that cannot be read": (read) => pageOf(read, [copyOf(1, { body: "x" }), copyOf(2)], 2n),
};
