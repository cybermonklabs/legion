import { expect, test } from "bun:test";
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
