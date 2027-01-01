import { expect, test } from "bun:test";
import { envoyFilter, keptTopicReadings } from "./envoy-publishers";
import facts from "./testdata/envoy-publisher-facts.json";

const dependencyKey =
  "notifications.dispatch.issue.{project}.{issue}.workflow.task.dependency_changed";
const dependencySince = Date.parse(
  facts.rows.find((row) => row.key === dependencyKey)?.since ?? "no start"
);
const dependency =
  "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.workflow.task.dependency_changed";

test("a topic's filter goes by each call's time, repository and packing, whatever an earlier call of the topic gave", () => {
  expect(Number.isFinite(dependencySince)).toBe(true);
  const repository = "acme/exp-a";
  expect(envoyFilter(dependency, repository, dependencySince)).toBe("dispatch");
  expect(envoyFilter(dependency, repository, dependencySince - 1)).toBeUndefined();
  expect(envoyFilter(dependency, repository, undefined)).toBeUndefined();
  expect(envoyFilter(dependency, repository, dependencySince + 1)).toBe("dispatch");
  expect(envoyFilter(dependency, repository, dependencySince - 1, true)).toBeUndefined();

  const mergeState = "notifications.github.example.Project.pr.7.merge_state";
  expect(envoyFilter(mergeState, "example/Project", 0)).toBe(7);
  expect(envoyFilter(mergeState, "example/project", 0)).toBe("absent");
  expect(envoyFilter(mergeState, "example/Project", 0)).toBe(7);

  const checks = "notifications.github.example.project.pr.7.checks.>";
  expect(envoyFilter(checks, "example/project", 0)).toBeUndefined();
  expect(envoyFilter(checks, "example/project", 0, true)).toBe("corrupt");
  expect(envoyFilter(checks, "example/project", 0)).toBeUndefined();

  expect(envoyFilter("weather.today", "example/project", 0)).toBeUndefined();
  expect(envoyFilter("weather.today", "example/project", 0, true)).toBe("corrupt");
  expect(envoyFilter("weather..today", "example/project", 0)).toBe("corrupt");
});

test("the filter keeps at most 4,096 topics' readings, and a topic read again after the table empties gives the same filter", () => {
  let most = 0;
  let emptied = false;
  // A topic with an empty token reads as corrupt before it is matched against any publisher's
  // shapes, and its reading is kept like any other, so these fill the table at little cost.
  for (let n = 0; n < 5_000; n++) {
    const before = keptTopicReadings();
    expect(envoyFilter(`weather..day${n}`, "example/project", 0)).toBe("corrupt");
    most = Math.max(most, keptTopicReadings());
    emptied ||= keptTopicReadings() < before;
  }
  expect(most).toBe(4_096);
  expect(emptied).toBe(true);
  expect(envoyFilter(dependency, "acme/exp-a", dependencySince)).toBe("dispatch");
  expect(envoyFilter(dependency, "acme/exp-a", dependencySince - 1)).toBeUndefined();
});
