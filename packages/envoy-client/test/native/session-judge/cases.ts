import type {
  SessionList,
  SessionMailCopy,
  SessionMailPage,
  SessionReceiptRequest,
} from "@legion/contracts/envoy-native";
import { sessionMailboxSubject } from "@legion/contracts/envoy-native";
import { rightsAt, SESSION } from "./context";
import { EMPTY_HOST, type Host } from "./host";
import { Judge, type Seen } from "./judge";
import type { SessionAnswer, SessionRequest } from "./types";

export const NOW = 1_800_000_000_000;
export const ID = (n: number): string => n.toString(16).padStart(64, "0");
export const list: SessionList = {
  log_id: "log-1",
  list_seq: 1n,
  write: "1".padStart(32, "0"),
  list_id: "list-1",
  topics: [],
  leaves_out: [],
  taken_off: new Map(),
  left_out: 0n,
};
export const read: SessionRequest = { verb: "mail", request: { after: new Map() } };
export const start: SessionRequest = {
  verb: "list",
  request: {
    start: true,
    base: null,
    add: [],
    remove: [],
    saved: [],
    whole: false,
    new_session: false,
  },
};

export function copy(n: number): SessionMailCopy {
  return {
    kind: "unreadable",
    session: SESSION,
    seq: BigInt(n),
    log_id: "log-1",
    log_seq: BigInt(n + 1),
    message_id: ID(n),
    word: "future",
    fault: "future kind",
    before: BigInt(n - 1),
    list_seq: 1n,
  };
}

export function page(
  copies: readonly SessionMailCopy[] = [],
  store = "mailbox-1",
  retry_after_ms?: number
): SessionMailPage {
  const last = copies.at(-1);
  return {
    mailbox_id: store,
    log_id: "log-1",
    copies,
    through: new Map([
      [SESSION, { seq: last?.seq ?? 0n, log_id: "log-1", log_seq: last?.log_seq ?? 0n }],
    ]),
    gaps: [],
    given_again: [],
    more: false,
    ...(retry_after_ms === undefined ? {} : { retry_after_ms }),
  };
}

export function receipt(
  place = 0,
  handled: SessionReceiptRequest["handled"] = null,
  store = "mailbox-1"
): SessionRequest {
  return {
    verb: "receipt",
    request: {
      mailbox_id: store,
      log_id: "log-1",
      places: new Map(
        place === 0
          ? []
          : [[SESSION, { seq: BigInt(place), log_id: "log-1", log_seq: BigInt(place + 1) }]]
      ),
      handled,
      gaps: [],
      given_again: [],
    },
  };
}

export class Bench {
  readonly judge = new Judge(2);
  now = NOW;
  host: Host = EMPTY_HOST;
  store = "mailbox-1";
  copies: readonly SessionMailCopy[] = [];
  isSaving = false;
  call = 0;
  readonly requests = new Map<number, SessionRequest>();

  get seen(): Seen {
    return {
      now: this.now,
      level: 1,
      host: this.host,
      store: this.store,
      last: this.copies.at(-1)?.seq ?? 0n,
      isSaving: this.isSaving,
      copies: this.copies.map((one) => ({
        store: this.store,
        seq: one.seq,
        id: one.message_id,
        project: "ACME",
      })),
    };
  }

  send(request: SessionRequest): number {
    this.call += 1;
    this.requests.set(this.call, request);
    for (const id of this.host.handled) this.judge.said(id, "done", false, this.now);
    this.judge.sent(this.call, request, `request-${this.call}`, this.seen);
    return this.call;
  }

  answer(
    call: number,
    result: Extract<SessionAnswer, { readonly result: unknown }>["result"]
  ): void {
    const request = this.requests.get(call);
    if (request === undefined) throw new Error("no call to answer");
    this.judge.answered(
      call,
      { request_id: call.toString(16).padStart(32, "0"), result },
      request,
      [],
      this.seen
    );
  }

  refuse(call: number, code: string, ms?: number): void {
    const request = this.requests.get(call);
    if (request === undefined) throw new Error("no call to refuse");
    this.judge.answered(
      call,
      {
        request_id: call.toString(16).padStart(32, "0"),
        refusal: { code, ...(ms === undefined ? {} : { retry_after_ms: ms }) },
      },
      request,
      [],
      this.seen
    );
  }

  signed(): void {
    this.judge.connects();
    this.answer(this.send(start), { status: "stored", list, added: [], refused: [] });
  }

  read(copies: readonly SessionMailCopy[] = []): void {
    this.copies = copies;
    this.answer(this.send(read), page(copies, this.store));
  }
}

export function liveFrame(n: number) {
  return {
    subject: "live",
    headers: [
      ["Nats-Stream", "mail"],
      ["Nats-Subject", sessionMailboxSubject(SESSION, rightsAt(1).context)],
      ["Nats-Sequence", `${n}`],
      ["Envoy-Mailbox-Id", "mailbox-1"],
      ["Envoy-Mailbox-Before", `${n - 1}`],
      ["Envoy-Log-Id", "log-1"],
      ["Envoy-Log-Seq", `${n + 1}`],
      ["Envoy-List-Seq", "1"],
      ["Envoy-Message-Id", ID(n)],
      ["Envoy-Kind", "future"],
    ] as const,
    body: new TextEncoder().encode("{}"),
  };
}
