import { expect, test } from "bun:test";
import {
  CHECK_STATES_UNSETTLED,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  isIssueCloseRefusal,
  MERGE_BOT_STOP_UNCONFIRMED,
  retriesUnderKey,
} from "./dispatch-api-constants";
import { IDEMPOTENCY_KEY_REUSED } from "./dispatch-api-limits";
import { isAttachment, mayHaveReachedServer, outage, retryAfterMs } from "./http-status";

const STATUSES = Array.from({ length: 500 }, (_, index) => 100 + index);

const SERVER_ERRORS = Array.from({ length: 100 }, (_, index) => 500 + index);

test("an outage is a 408, a 429 and every 5xx, and no other status from 100 to 599", () => {
  expect(STATUSES.filter(outage)).toEqual([408, 429, ...SERVER_ERRORS]);
});

test("a failed request may have reached the server after every 5xx and a 408, and after no other status from 100 to 599", () => {
  expect(STATUSES.filter(mayHaveReachedServer)).toEqual([408, ...SERVER_ERRORS]);
  expect(STATUSES.filter((status) => mayHaveReachedServer(status) && !outage(status))).toEqual([]);
  expect(STATUSES.filter((status) => outage(status) && !mayHaveReachedServer(status))).toEqual([
    429,
  ]);
});

test("retriesUnderKey parts from outage on 409 KEY_IN_FLIGHT, 503 CHECK_STATES_UNSETTLED and 503 MERGE_BOT_STOP_UNCONFIRMED", () => {
  const codes = [
    undefined,
    IDEMPOTENCY_KEY_IN_FLIGHT,
    IDEMPOTENCY_KEY_COMMITTED,
    IDEMPOTENCY_KEY_REUSED,
    CHECK_STATES_UNSETTLED,
    MERGE_BOT_STOP_UNCONFIRMED,
    "UNAVAILABLE",
  ];
  const parts = STATUSES.flatMap((status) =>
    codes
      .filter((code) => retriesUnderKey(status, code) !== outage(status))
      .map((code) => `${status} ${code}`)
  );
  expect(parts).toEqual([
    `409 ${IDEMPOTENCY_KEY_IN_FLIGHT}`,
    `503 ${CHECK_STATES_UNSETTLED}`,
    `503 ${MERGE_BOT_STOP_UNCONFIRMED}`,
  ]);
});

test("issue close refusals require the corresponding HTTP status and code", () => {
  const codes = [
    "ISSUE_CHECKS_NOT_PASSING",
    "ISSUE_CLOSE_BASIS_CHANGED",
    "ISSUE_CHECKS_UNREADABLE",
    "ISSUE_CHECKS_CHANGED",
    IDEMPOTENCY_KEY_IN_FLIGHT,
    "UNAVAILABLE",
    undefined,
  ];
  const refusals = STATUSES.flatMap((status) =>
    codes.filter((code) => isIssueCloseRefusal(status, code)).map((code) => `${status} ${code}`)
  );
  expect(refusals).toEqual([
    "409 ISSUE_CHECKS_NOT_PASSING",
    "409 ISSUE_CLOSE_BASIS_CHANGED",
    "503 ISSUE_CHECKS_UNREADABLE",
    "503 ISSUE_CHECKS_CHANGED",
  ]);
});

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
