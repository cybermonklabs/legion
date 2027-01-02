import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import type { NativeHeaders } from "./envoy-native-frames";
import * as mail from "./envoy-native-session-mail";
import { textBytes } from "./envoy-native-text";
import { refusalOf } from "./envoy-native-vectors.test-support";

interface Vector {
  name: string;
  session?: string;
  headers?: NativeHeaders;
  body: string;
  decoded?: unknown;
  encoded?: string;
  written?: { headers: NativeHeaders; body: string };
  faults?: string[];
  read_only?: true;
  refused?: true;
  reason?: string;
}

const {
  description: _,
  live_copies: liveCopies = [],
  ...tables
} = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/session-mail.json"), "utf8")
) as Record<string, Vector[]>;

const codecs: Record<
  string,
  readonly [decode: (body: string | Uint8Array) => object, encode: (value: never) => string]
> = {
  mail_requests: [mail.decodeSessionMailRequest, mail.encodeSessionMailRequest],
  mail_answers: [mail.decodeSessionMailAnswer, mail.encodeSessionMailAnswer],
  receipt_requests: [mail.decodeSessionReceiptRequest, mail.encodeSessionReceiptRequest],
  receipt_answers: [mail.decodeSessionReceiptAnswer, mail.encodeSessionReceiptAnswer],
  refuse_requests: [mail.decodeSessionRefuseRequest, mail.encodeSessionRefuseRequest],
  refuse_answers: [mail.decodeSessionRefuseAnswer, mail.encodeSessionRefuseAnswer],
};

function plain(value: unknown, faults: string[]): unknown {
  return JSON.parse(
    JSON.stringify(value, (key, field) => {
      if (key === "fault") {
        faults.push(field);
        return undefined;
      }
      if (field instanceof Map) return Object.fromEntries(field);
      return typeof field === "bigint" ? Number(field) : field;
    })
  );
}

function expectDecoded(vector: Vector, decoded: unknown): void {
  const faults: string[] = [];
  expect(plain(decoded, faults)).toEqual(vector.decoded);
  expect(faults).toHaveLength(vector.faults?.length ?? 0);
  faults.forEach((fault, i) => {
    expect(fault).toEndWith(vector.faults?.[i] ?? "");
  });
}

test("every table of the vectors has its codec", () => {
  expect(Object.keys(tables).sort()).toEqual(Object.keys(codecs).sort());
});

for (const [table, [decode, encode]] of Object.entries(codecs)) {
  describe(table, () => {
    const vectors = tables[table] ?? [];
    test("holds a body that is read and one that is refused", () => {
      expect(new Set(vectors.map((vector) => vector.refused === true))).toEqual(
        new Set([true, false])
      );
    });
    for (const vector of vectors) {
      test(`${vector.name} is ${vector.refused ? "refused" : "read"}`, () => {
        if (vector.refused) {
          const refusal = refusalOf(() => decode(vector.body));
          expect(refusal).toBeDefined();
          expect(refusal).toEndWith(vector.reason ?? "");
          return;
        }
        const decoded = decode(vector.body);
        expectDecoded(vector, decoded);
        expect(decode(textBytes(vector.body))).toEqual(decoded);
        if (vector.read_only) {
          expect(() => encode(decoded as never)).toThrow();
          return;
        }
        expect(encode(decoded as never)).toBe(vector.encoded ?? vector.body);
      });
    }
  });
}

describe("live_copies", () => {
  for (const vector of liveCopies) {
    const { session = "", headers = [], body } = vector;
    test(`${vector.name} is ${vector.refused ? "refused" : "read"}`, () => {
      if (vector.refused) {
        const refusal = refusalOf(() => mail.decodeSessionLiveCopy(session, headers, body));
        expect(refusal).toBeDefined();
        expect(refusal).toEndWith(vector.reason ?? "");
        return;
      }
      const decoded = mail.decodeSessionLiveCopy(session, headers, body);
      expectDecoded(vector, decoded);
      expect(mail.decodeSessionLiveCopy(session, headers, textBytes(body))).toEqual(decoded);
      if (vector.read_only) return;
      const { seq: _seq, ...sent } = decoded.copy as mail.SessionMessageCopy;
      expect(mail.encodeSessionLiveCopy(decoded.mailbox_id, sent)).toEqual(vector.written as never);
    });
  }
  test("the headers for fan-out and the read service are passed over", () => {
    const read = liveCopies.filter((vector) => !vector.refused);
    expect(read.length).toBeGreaterThan(0);
    for (const { name, session = "", headers = [], body } of read) {
      const more: typeof headers = [
        ...headers,
        ["Envoy-Log-Time", "1"],
        ["Envoy-Change", "2"],
        ["Envoy-First-Subject", "notifications.agent.ses_b"],
      ];
      expect(mail.decodeSessionLiveCopy(session, more, body), name).toEqual(
        mail.decodeSessionLiveCopy(session, headers, body)
      );
    }
  });
});

const request_id = "0123456789abcdef0123456789abcdef";
const place = { seq: 1n, log_id: "l", log_seq: 1n };
const message: mail.SessionMessageCopy = {
  session: "ses_a",
  seq: 1n,
  before: 0n,
  log_id: "l",
  log_seq: 1n,
  list_seq: 1n,
  message_id: "a".repeat(64),
  kind: "message",
  handled_elsewhere: "no",
  first_at: 1,
  publication_digest: "b".repeat(64),
  publisher: "dispatch",
  mention_dedupe_keys: new Map(),
  origin_subject: "notifications.dispatch",
  origin_project: "",
  body: "{}",
};
const receipt: mail.SessionReceiptRequest = {
  request_id,
  mailbox_id: "m",
  log_id: "l",
  places: new Map([["ses_a", place]]),
  handled: null,
  gaps: [],
  given_again: [],
};

test("an encoder refuses what its decoder refuses", () => {
  const refused = (change: Partial<mail.SessionReceiptRequest>) =>
    refusalOf(() => mail.encodeSessionReceiptRequest({ ...receipt, ...change }));
  expect(refused({})).toBeUndefined();
  expect(refused({ request_id: "x" })).toContain("request_id");
  expect(refused({ log_id: "" })).toContain("log_id");
  expect(refused({ places: new Map([["a.b", place]]) })).toContain("session id");
  expect(refused({ places: new Map([["ses_\ud800", place]]) })).toContain("lone surrogate");
  expect(refused({ places: new Map([["ses_a", { ...place, log_seq: 0n }]]) })).toBeUndefined();
  expect(refused({ places: new Map([["ses_a", { ...place, seq: 0n }]]) })).toContain("seq of 0");
  expect(refused({ places: new Map([["ses_a", { ...place, seq: 2n ** 53n }]]) })).toBeDefined();
  expect(refused({ places: new Map([["ses_a", { ...place, log_id: "" }]]) })).toContain("log_id");
  const again = { given_at: 1, session: "ses_a", seq: 1n };
  expect(refused({ given_again: [again] })).toBeUndefined();
  expect(refused({ given_again: [{ ...again, given_at: 0 }] })).toContain("given_at");
  expect(refused({ given_again: [{ ...again, session: "a.b" }] })).toContain("session id");
  expect(refused({ given_again: [{ ...again, session: "\ud800" }] })).toBeDefined();
  expect(refused({ given_again: [{ ...again, seq: 0n }] })).toContain("seq");
});

test("a gap carries the fields of its own kind alone", () => {
  const gap = {
    gap_id: "7c".repeat(16),
    kind: "went_to",
    session: "ses_a",
    mailbox_id: "m",
    since: 1,
  };
  const page: mail.SessionMailPage = {
    ...{ mailbox_id: "m", log_id: "l", through: new Map([["ses_a", place]]), more: false },
    ...{ gaps: [], given_again: [], copies: [] },
  };
  const refused = (change: Partial<mail.SessionMailPageGap>) =>
    refusalOf(() =>
      mail.encodeSessionMailAnswer({
        request_id,
        result: { ...page, gaps: [{ ...gap, ...change }] },
      })
    );
  expect(refused({ to: "ses_b" })).toBeUndefined();
  expect(refused({})).toContain("to is not a session id");
  expect(refused({ gap_id: "", to: "ses_b" })).toContain("gap_id");
  expect(refused({ kind: "lost", to: "ses_b" })).toContain("to beside a gap of the kind lost");
  for (const lossless of [{ kind: "went_to", to: "ses_b" }, { kind: "went_back" }]) {
    expect(refused(lossless)).toBeUndefined();
    expect(refused({ ...lossless, last_lost: 1n })).toContain(
      `last_lost beside a gap of the kind ${lossless.kind}`
    );
  }
  expect(refused({ kind: "lost", last_lost: 1n })).toBeUndefined();
  expect(refused({ kind: "moved_2", last_lost: 1n })).toBeUndefined();
  const named: mail.SessionMailPageGap = { ...gap, kind: "lost", open_start: true };
  const opened = (change: Partial<mail.SessionMailPageGap>) =>
    refusalOf(() =>
      mail.encodeSessionMailAnswer({
        request_id,
        result: { ...page, gaps: [{ ...named, ...change }] },
      })
    );
  expect(opened({})).toBeUndefined();
  expect(opened({ kind: "moved_2" })).toBeUndefined();
  for (const lossless of [{ kind: "went_to", to: "ses_b" }, { kind: "went_back" }]) {
    expect(opened(lossless)).toContain(`open_start beside a gap of the kind ${lossless.kind}`);
  }
});

test("a receipt names each gap by its session and id alone", () => {
  const gap = {
    session: "ses_a",
    gap_id: "7c".repeat(16),
    kind: "lost",
    mailbox_id: "m",
    since: 1,
    open_start: true,
  } as const;
  expect(mail.encodeSessionReceiptRequest({ ...receipt, places: new Map(), gaps: [gap] })).toBe(
    `{"request_id":"${request_id}","mailbox_id":"m","log_id":"l","places":{},"handled":null,"gaps":[{"session":"ses_a","gap_id":"${"7c".repeat(16)}"}],"given_again":[]}`
  );
  for (const change of [{ session: "" }, { gap_id: "" }, { gap_id: "7C".repeat(16) }]) {
    expect(() =>
      mail.encodeSessionReceiptRequest({ ...receipt, gaps: [{ ...gap, ...change }] })
    ).toThrow();
  }
});

test("an encoder writes the names of a map in the order of their bytes", () => {
  const text = mail.encodeSessionReceiptRequest({
    ...receipt,
    places: new Map([
      ["b", place],
      ["9", place],
      ["10", place],
    ]),
  });
  expect(text.indexOf('"10":')).toBeLessThan(text.indexOf('"9":'));
  expect(text.indexOf('"9":')).toBeLessThan(text.indexOf('"b":'));
});

test("a read without a number names no mailbox", () => {
  const read = { request_id, mailbox_id: "m", after: new Map<string, bigint>() };
  expect(mail.encodeSessionMailRequest(read)).not.toContain("mailbox_id");
  expect(mail.encodeSessionMailRequest({ ...read, reach: 0n })).not.toContain("reach");
  expect(mail.encodeSessionMailRequest({ ...read, reach: 1n })).toContain('"mailbox_id":"m"');
});

test("an encoder refuses a copy that its decoder could not read", () => {
  const answer = (part: Partial<mail.SessionMailPage>) => {
    const result: mail.SessionMailPage = {
      mailbox_id: "m",
      log_id: "l",
      through: new Map([["ses_a", place]]),
      more: false,
      gaps: [],
      given_again: [],
      copies: [],
      ...part,
    };
    return refusalOf(() => mail.encodeSessionMailAnswer({ request_id, result }));
  };
  const page = (copy: Partial<mail.SessionMessageCopy>) =>
    answer({ copies: [{ ...message, ...copy }] });
  const again = (copy: Partial<mail.SessionMessageCopy> & { readonly given_at?: number }) =>
    answer({ given_again: [{ given_at: 1, ...message, ...copy }] });
  const live = (copy: Partial<mail.SessionMessageCopy>) => {
    const { seq: _seq, handled_elsewhere: _handled, ...sent } = message;
    return refusalOf(() => mail.encodeSessionLiveCopy("m", { ...sent, ...copy }));
  };
  const later = (copy: Partial<mail.SessionNewerCopy>) => {
    const { session, seq, before, log_id, log_seq, list_seq, message_id } = message;
    const newer: mail.SessionNewerCopy = {
      ...{ session, seq, before, log_id, log_seq, list_seq, message_id },
      kind: "newer_format",
      word: "digest-2",
      ...copy,
    };
    return answer({ copies: [newer] });
  };
  expect(page({})).toBeUndefined();
  expect(again({})).toBeUndefined();
  expect(live({})).toBeUndefined();
  expect(answer({ more_mailboxes: 1n })).toBeUndefined();
  expect(answer({ gaps_full: true })).toBeUndefined();
  expect(answer({ more_mailboxes: 0n })).toContain("more_mailboxes is not a whole number");
  expect(page({ publication_digest: "4" })).toEndWith("64 lowercase hexadecimal characters");
  expect(again({ publication_digest: "4" })).toEndWith("64 lowercase hexadecimal characters");
  expect(again({ given_at: 0 })).toContain("given_at is not a whole number");
  expect(again({ seq: 0n })).toContain("seq is not a whole number");
  expect(live({ publication_digest: "4" })).toEndWith("64 lowercase hexadecimal characters");
  expect(live({ before: 2n ** 53n - 1n })).toContain("9007199254740992 is not a whole number");
  expect(live({ message_id: "4" })).toEndWith("64 lowercase hexadecimal characters");
  expect(live({ handled_elsewhere: "no" })).toContain("handled_elsewhere");
  expect(page({ kind: "digest" as "message" })).toContain("which this release does not know");
  expect(live({ kind: "digest" as "message" })).toContain("which this release does not know");
  expect(live({ kind: "gap" as "message" })).toContain("a gap is no copy");
  expect(later({})).toBeUndefined();
  expect(later({ list_seq: 0n })).toContain("list_seq is not a whole number");
  expect(later({ word: "Later" })).toContain("kind is not one lowercase word");
});

test("a refusal carries the fields of its own code alone", () => {
  const refused = (refusal: mail.SessionCallRefusal) =>
    refusalOf(() => mail.encodeSessionRefuseAnswer({ request_id, refusal }));
  expect(refused({ code: "unavailable", retry_after_ms: 1 })).toBeUndefined();
  expect(refused({ code: "unavailable", retry_after_ms: 1, gaps_full: true })).toBeUndefined();
  expect(refused({ code: "bad_request", gaps_full: true })).toContain("gaps_full beside");
  expect(refused({ code: "no_list", retry_after_ms: 1 })).toContain("retry_after_ms beside");
  expect(refused({ code: "no_list", mailbox_id: "m" })).toContain("mailbox_id beside");
  expect(refused({ code: "other_mailbox" })).toContain("mailbox_id");
  const both = { request_id, refusal: { code: "no_list" }, result: { status: "refused" } } as const;
  expect(refusalOf(() => mail.encodeSessionRefuseAnswer(both))).toContain("beside a refusal");
});

test("the reason of a refusal carries the fields of its own kind alone", () => {
  const refused = (reason: mail.SessionRefuseReason) =>
    refusalOf(() =>
      mail.encodeSessionRefuseRequest({
        request_id,
        mailbox_id: "m",
        session: "ses_a",
        seq: 1n,
        reason,
      })
    );
  expect(refused({ kind: "newer_format", format: 3 })).toBeUndefined();
  expect(refused({ kind: "agent_input_refused", case: "a_later_one" })).toBeUndefined();
  expect(refused({ kind: "host_refused", case: "a_later_one" })).toContain("of another one");
  expect(refused({ kind: "newer_format", case: "a_later_one" })).toContain("of another one");
  expect(refused({ kind: "host_refused", format: 3 })).toContain("of another one");
  expect(refused({ kind: "agent_input_refused" })).toContain("case is not one lowercase word");
});

test("a page holds at most 100 copies", () => {
  const page = (count: number): mail.SessionMailPage => ({
    mailbox_id: "m",
    log_id: "l",
    through: new Map([["ses_a", { ...place, seq: BigInt(count) }]]),
    more: false,
    gaps: [],
    given_again: [],
    copies: Array.from({ length: count }, (_, i) => ({
      ...message,
      seq: BigInt(i + 1),
      before: BigInt(i),
    })),
  });
  const most = { request_id, result: page(100) };
  expect(mail.decodeSessionMailAnswer(mail.encodeSessionMailAnswer(most))).toEqual(most);
  expect(
    refusalOf(() => mail.encodeSessionMailAnswer({ request_id, result: page(101) }))
  ).toEndWith("101 copies, more than 100");
});
