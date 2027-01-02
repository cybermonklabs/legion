import { expect, test } from "bun:test";
import { uncapturedTopicWarning } from "@legion/contracts";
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

test("a literal topic of one pull request also follows the pull request, so the follow ends at its close", () => {
  const pullRequest = "notifications.github.acme.widgets.pr.7";
  expect(expandSubscriptionTopics(["github.acme.widgets.pr.7.checks"])).toEqual([
    pullRequest,
    `${pullRequest}.checks`,
  ]);
  expect(
    expandSubscriptionTopics(["notifications.github.acme.widgets.pr_workflow.7.ci_yml.completed"])
  ).toEqual([pullRequest, "notifications.github.acme.widgets.pr_workflow.7.ci_yml.completed"]);
  expect(expandSubscriptionTopics(["github.acme.widgets.pr_workflow.7.ci_yml.>"])).toEqual([
    pullRequest,
    "notifications.github.acme.widgets.pr_workflow.7.ci_yml",
    "notifications.github.acme.widgets.pr_workflow.7.ci_yml.>",
  ]);
  expect(expandSubscriptionTopics([`${pullRequest}.*`, `${pullRequest}.comment`])).toEqual([
    pullRequest,
    `${pullRequest}.*`,
    `${pullRequest}.comment`,
  ]);
  expect(expandSubscriptionTopics(["github.acme.widgets.stream.7.message"])).toEqual([
    pullRequest,
    "notifications.github.acme.widgets.stream.7.message",
  ]);
  expect(
    expandSubscriptionTopics(["github.acme.widgets.pr.7.>"], { preserveSpelling: true })
  ).toEqual(["github.acme.widgets.pr.7", "github.acme.widgets.pr.7.>"]);
});

test.each([
  ["the pull request itself", "notifications.github.acme.widgets.pr.7"],
  ["a wildcard owner", "notifications.github.*.widgets.pr.7.checks"],
  ["a wildcard repository", "notifications.github.acme.*.pr.7.checks"],
  ["a wildcard number", "notifications.github.acme.widgets.pr.*.checks"],
  ["a number that is no number", "notifications.github.acme.widgets.pr.seven.checks"],
  ["an issue", "notifications.github.acme.widgets.issue.7.comment"],
])("%s follows nothing more", (_, topic) => {
  expect(expandSubscriptionTopics([topic])).toEqual([topic]);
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
