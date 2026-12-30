import { expect, test } from "bun:test";
import {
  ROLE_AUTHORITY_HEADER,
  encodeSessionMailRequest,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { Bench } from "../../test/native/session-judge/cases";
import { rightsAt, SESSION } from "../../test/native/session-judge/context";

test("malformed: a service-unreadable call is blamed independently of missing rights", () => {
  const b = new Bench();
  b.judge.wire(
    "mail",
    {
      subject: sessionServiceSubject("mail", SESSION, rightsAt(1).context),
      headers: [[ROLE_AUTHORITY_HEADER, rightsAt(1).authority]],
      body: new TextEncoder().encode("{"),
    },
    b.seen
  );
  expect(b.judge.faults).toEqual(["calls: malformed (mail)"]);
});

test("authority: a lost request is judged without requiring a service arrival", () => {
  const b = new Bench();
  b.judge.wire(
    "mail",
    {
      subject: sessionServiceSubject("mail", SESSION, rightsAt(1).context),
      headers: [],
      body: new TextEncoder().encode(
        encodeSessionMailRequest({ request_id: "a".repeat(32), after: new Map() })
      ),
    },
    b.seen
  );
  expect(b.judge.faults).toEqual(["calls: authority (mail)"]);
});
