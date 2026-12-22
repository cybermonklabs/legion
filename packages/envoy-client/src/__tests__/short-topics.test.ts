import { expect, test } from "bun:test";
import { uncapturedTopicWarning } from "@legion/contracts/subject";
import { warningsForNamedTopics } from "../stream-topics";
import { expandSubscriptionTopics } from "../transport";

test("short documented namespaces expand to canonical registration topics", () => {
  for (const namespace of [
    "github",
    "dispatch",
    "agent",
    "role",
    "team",
    "slack",
    "legion",
    "ghostwispr",
    "whatsapp",
    "envoy",
  ]) {
    expect(expandSubscriptionTopics([`${namespace}.example`])).toEqual([
      `notifications.${namespace}.example`,
    ]);
  }
  expect(expandSubscriptionTopics(["github.acme.widgets.pr.7.>"])).toEqual([
    "notifications.github.acme.widgets.pr.7",
    "notifications.github.acme.widgets.pr.7.>",
  ]);
  expect(
    expandSubscriptionTopics(["github.acme.widgets.pr.7", "notifications.github.acme.widgets.pr.7"])
  ).toEqual(["notifications.github.acme.widgets.pr.7"]);
});

test("wildcard-first and unknown namespaces are not normalized", () => {
  expect(expandSubscriptionTopics(["*.acme.pr.7", ">", "other.example"])).toEqual([
    "*.acme.pr.7",
    ">",
    "other.example",
  ]);
});

test("the caller sees an uncaptured warning for the short topic it named", () => {
  const topic = "notifications.github.acme.widgets.new_kind";
  const warning = uncapturedTopicWarning(topic, "ses_a");
  expect(
    warningsForNamedTopics({ session_id: "ses_a", warnings: [warning] }, [
      "github.acme.widgets.new_kind",
    ])
  ).toEqual([warning]);
});
