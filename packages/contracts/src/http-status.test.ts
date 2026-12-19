import { expect, test } from "bun:test";
import {
  CHECK_STATES_UNSETTLED,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  retriesUnderKey,
} from "./dispatch-api-constants";
import {
  DISPATCH_BODY_TOO_SLOW,
  IDEMPOTENCY_KEY_REUSED,
  pageRetriesUnderKey,
  statusChangeHasUnwritten,
  unwrittenPartsText,
} from "./dispatch-api-limits";
import { isAttachment, mayHaveReachedServer, outage, retryAfterMs } from "./http-status";

/** Every status from 100 to 599. */
const STATUSES = Array.from({ length: 500 }, (_, index) => 100 + index);

/** Every 5xx, written out rather than read through the rule under test. */
const SERVER_ERRORS = Array.from({ length: 100 }, (_, index) => 500 + index);

test("an outage is a 408, a 429 and every 5xx, and no other status from 100 to 599", () => {
  expect(STATUSES.filter(outage)).toEqual([408, 429, ...SERVER_ERRORS]);
});

// A failed request may have reached the server and taken effect after a 5xx or a 408: a hop can
// send a 408 once it forwarded the whole request. So of the statuses from 100 to 599 the rule holds
// of exactly those, each of them an outage, and the one outage it does not hold of is the 429,
// which turns the request away before it runs.
test("a failed request may have reached the server after every 5xx and a 408, and after no other status from 100 to 599", () => {
  expect(STATUSES.filter(mayHaveReachedServer)).toEqual([408, ...SERVER_ERRORS]);
  expect(STATUSES.filter((status) => mayHaveReachedServer(status) && !outage(status))).toEqual([]);
  expect(STATUSES.filter((status) => outage(status) && !mayHaveReachedServer(status))).toEqual([
    429,
  ]);
});

// A keyed write asks again after exactly the outages, and after `409 KEY_IN_FLIGHT` besides,
// which is Dispatch's keyed-write layer rather than an outage, but not after
// `503 CHECK_STATES_UNSETTLED`, a test handoff's wait that ran out, which Dispatch stores under the
// key as its verdict: so those two answers under those codes are the only places, at any status
// and any code, where the two rules part.
test("retriesUnderKey parts from outage on 409 KEY_IN_FLIGHT and 503 CHECK_STATES_UNSETTLED", () => {
  const codes = [
    undefined,
    IDEMPOTENCY_KEY_IN_FLIGHT,
    IDEMPOTENCY_KEY_COMMITTED,
    IDEMPOTENCY_KEY_REUSED,
    CHECK_STATES_UNSETTLED,
    "UNAVAILABLE",
  ];
  const parts = STATUSES.flatMap((status) =>
    codes
      .filter((code) => retriesUnderKey(status, code) !== outage(status))
      .map((code) => `${status} ${code}`)
  );
  expect(parts).toEqual([`409 ${IDEMPOTENCY_KEY_IN_FLIGHT}`, `503 ${CHECK_STATES_UNSETTLED}`]);
});

// The page asks again after exactly what the `dispatch` command asks again after, but for a
// `503 BODY_TOO_SLOW`, which ends the page's write: so that answer under that code is the one
// place, at any status and any code, where the two rules part, and there the page's reads false.
test("pageRetriesUnderKey reads every status from 100 to 599 as retriesUnderKey does, but a 503 BODY_TOO_SLOW", () => {
  const codes = [
    undefined,
    DISPATCH_BODY_TOO_SLOW,
    "BODY_STALLED",
    IDEMPOTENCY_KEY_IN_FLIGHT,
    IDEMPOTENCY_KEY_COMMITTED,
    "UNAVAILABLE",
  ];
  const parts = STATUSES.flatMap((status) =>
    codes
      .filter((code) => pageRetriesUnderKey(status, code) !== retriesUnderKey(status, code))
      .map((code) => `${status} ${code}`)
  );
  expect(parts).toEqual([`503 ${DISPATCH_BODY_TOO_SLOW}`]);
  expect(pageRetriesUnderKey(503, DISPATCH_BODY_TOO_SLOW)).toBe(false);
});

// `Retry-After` is delay-seconds or an HTTP-date (RFC 9110 section 10.2.3); anything else, or no
// header, asks for no wait.
test("Retry-After is read as delay-seconds or as the time left until its date", () => {
  const now = Date.parse("Mon, 23 Nov 2026 18:00:00 GMT");
  const asked = (value?: string) =>
    retryAfterMs(new Headers(value === undefined ? {} : { "Retry-After": value }), now);
  expect(asked("30")).toBe(30_000);
  expect(asked(" 7 ")).toBe(7_000);
  expect(asked("Mon, 23 Nov 2026 18:00:45 GMT")).toBe(45_000);
  expect(asked("Mon, 23 Nov 2026 17:59:00 GMT")).toBe(0);
  expect(asked("soon")).toBe(0);
  expect(asked("-5")).toBe(0);
  expect(asked()).toBe(0);
});

// `statusChangeHasUnwritten` triggers one repeat under the same key when Dispatch's 2xx answer
// names any unwritten finish part, and `unwrittenPartsText` names each part in plain words.
test("statusChangeHasUnwritten reads only an object whose unwritten list is non-empty", () => {
  expect(statusChangeHasUnwritten({ unwritten: ["comment"] })).toBe(true);
  expect(statusChangeHasUnwritten({ unwritten: ["comment", "recovery_mark"] })).toBe(true);
  expect(statusChangeHasUnwritten({ unwritten: [] })).toBe(false);
  expect(statusChangeHasUnwritten({ unwritten: undefined })).toBe(false);
  expect(statusChangeHasUnwritten({})).toBe(false);
  expect(statusChangeHasUnwritten(null)).toBe(false);
  expect(statusChangeHasUnwritten(undefined)).toBe(false);
  expect(statusChangeHasUnwritten("unwritten")).toBe(false);
});

test("unwrittenPartsText names each unwritten finish part in plain words", () => {
  expect(unwrittenPartsText("CORE-2", undefined)).toBeUndefined();
  expect(unwrittenPartsText("CORE-2", [])).toBeUndefined();
  expect(unwrittenPartsText("CORE-2", ["comment"])).toBe(
    "post its comment on CORE-2 that lists the issues the change moved"
  );
  expect(unwrittenPartsText("CORE-2", ["recovery_mark"])).toBe("record that the change finished");
  expect(unwrittenPartsText("CORE-2", ["comment", "recovery_mark"])).toBe(
    "post its comment on CORE-2 that lists the issues the change moved or record that the change finished"
  );
});

// The disposition type is the value's first token (RFC 6266 section 4.2), read in any case and
// with any parameters after it; `inline`, a type with `attachment` only in a parameter, and no
// header are each no attachment.
test("an attachment is the disposition type attachment, in any case and with any parameters", () => {
  const disposed = (value?: string) =>
    isAttachment(new Headers(value === undefined ? {} : { "content-disposition": value }));
  expect(disposed('attachment; filename="plan.json"')).toBe(true);
  expect(disposed("ATTACHMENT;filename=plan.png")).toBe(true);
  expect(disposed(" Attachment ")).toBe(true);
  expect(disposed("attachment")).toBe(true);
  expect(disposed('inline; filename="attachment"')).toBe(false);
  expect(disposed("attachments")).toBe(false);
  expect(disposed("")).toBe(false);
  expect(disposed()).toBe(false);
});
