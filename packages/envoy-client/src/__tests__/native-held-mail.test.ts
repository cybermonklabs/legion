import { expect } from "bun:test";
import { agentSubject, dispatchIssueSubject, legacyAgentSubject } from "@legion/contracts";
import {
  brokerWakeSubject,
  dispatchAgentSubject,
  mergeStateSubject,
  noticeSubject,
  sessionMailboxSubject,
  type TokenAnswer,
} from "@legion/contracts/envoy-native";
import { otherDescribe as describe, otherTest as test } from "../../test/native/row-kinds";
import type { AcceptedCopy } from "../native/frame-acceptance";
import { type HeldView, viewAdmits } from "../native/held-mail";

// Which items a context's view admits of those it, or the context it replaced, still held, by the
// rule catch-up reads their stored twins with (`directTo` and `eligible` in
// packages/envoy/internal/catchup/merged.go).

const SID = "sess-held";
const ENDED = "sess-held-ended";
const OTHER = "sess-held-other";
const PROJECT = "ALPHA";
const NOW = "1".repeat(64);
const BEFORE = "2".repeat(64);
const token: TokenAnswer = {
  admission_profile: "native",
  admission_profile_version: "1",
  scope: "named",
  projects: [PROJECT],
  read_only: false,
  approve_only: false,
};
const view: HeldView = {
  session: SID,
  context: NOW,
  mailbox: sessionMailboxSubject(SID, NOW),
  tokenAnswer: token,
  acceptedTopics: ["notifications.dispatch.>", "notifications.envoy.>", "notifications.github.>"],
};

/** A copy with `origin` that `context` holds, from the mailbox `owner` had in an earlier context. */
function held(origin: string, context: string, owner = SID) {
  return {
    context,
    accepted: {
      replay: false,
      frame: {
        subject: sessionMailboxSubject(owner, BEFORE),
        ...(owner === SID ? {} : { mailbox_session: owner }),
        item: { type: "copy", copy: { origin_subject: origin, origin_project: PROJECT } },
      },
    } as unknown as AcceptedCopy,
  };
}

/** One session's own mail, by the subject that names it. */
const OWN: Record<string, (sid: string) => string> = {
  "its agent subject": (sid) => agentSubject(PROJECT, sid),
  "its legacy agent subject": legacyAgentSubject,
  "a listener's notice": (sid) => noticeSubject(PROJECT, sid),
  "the broker's wake": brokerWakeSubject,
  "Dispatch's copy for it": (sid) => dispatchAgentSubject(PROJECT, sid),
};

describe("a held copy another mailbox of the session gave", () => {
  for (const [what, subject] of Object.entries(OWN)) {
    test(`${what} is admitted after a change of access, and from an ended session's mailbox where it names that session`, () => {
      expect(viewAdmits(held(subject(SID), BEFORE), view)).toBe(true);
      expect(viewAdmits(held(subject(ENDED), NOW, ENDED), view)).toBe(true);
    });
  }

  test("a merge state of the session's own is admitted to the context that accepted it", () => {
    const own = mergeStateSubject("acme", "widgets", "7", SID);
    expect(viewAdmits(held(own, NOW), { ...view, acceptedTopics: [] })).toBe(true);
    expect(viewAdmits(held(own, BEFORE), view)).toBe(false);
  });

  for (const [what, subject] of Object.entries({
    "a listener's notice to another session": noticeSubject(PROJECT, OTHER),
    "the broker's wake of another session": brokerWakeSubject(OTHER),
    "Dispatch's copy for another session": dispatchAgentSubject(PROJECT, OTHER),
    "a subject under Dispatch's per-session prefix that names no session": `${dispatchAgentSubject(PROJECT, SID)}.x`,
    "another session's merge state": mergeStateSubject("acme", "widgets", "7", OTHER),
  })) {
    test(`${what} is not admitted, though a topic the registration accepts matches it`, () => {
      expect(viewAdmits(held(subject, NOW), view)).toBe(false);
    });
  }

  test("a copy of an event is admitted where a topic matches it", () => {
    const event = dispatchIssueSubject(PROJECT, "ALPHA-7", "comment.created");
    expect(viewAdmits(held(event, BEFORE), view)).toBe(true);
    expect(viewAdmits(held(event, BEFORE), { ...view, acceptedTopics: [] })).toBe(false);
  });
});
