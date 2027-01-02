import { describe, expect, test } from "bun:test";
import { decode } from "@toon-format/toon";

import { renderInbound } from "../delivery";
import {
  checksResult,
  createPullRequestMemory,
  namesPullRequestTopic,
  type PullRequestMemory,
} from "../pull-request-view";

const READER = "ses_reader";
const PR = "notifications.github.acme.widgets.pr.7";
const CHECKS = `${PR}.checks`;
const OLD_HEAD = "1111111111111111111111111111111111111111";
const NEW_HEAD = "2222222222222222222222222222222222222222";

type Card = { readonly envoy: Readonly<Record<string, unknown>> };

let eventCount = 0;
function nextId(prefix: string): string {
  eventCount += 1;
  return `${prefix}-${eventCount}`;
}

function frame(topic: string, payload: object, eventId = nextId("github")): string {
  return JSON.stringify({
    event_id: eventId,
    source: "github",
    source_event_id: `delivery-${eventId}`,
    topic,
    dedupe_key: `github.${eventId}`,
    issued_at: Date.parse("2026-12-20T09:00:00Z") + eventCount,
    payload_summary: "the summary",
    payload: JSON.stringify(payload),
  });
}

function pullRequest(action: string, headSha = NEW_HEAD, extra: object = {}): object {
  return {
    kind: "pr",
    action,
    repo: "acme/widgets",
    number: "7",
    head_sha: headSha,
    ...extra,
  };
}

type Run = { readonly name: string; readonly group: string; readonly disposition?: string };

function settlement(
  sha: string,
  runs: readonly Run[],
  extra: Readonly<Record<string, unknown>> = {}
): object {
  const failing = runs.filter((run) => run.group === "failed");
  return {
    kind: "checks",
    repo: "acme/widgets",
    number: "7",
    sha,
    generation: 1,
    check_runs: runs.map((run, index) => ({ name: run.name, id: index + 1 })),
    failed: { count: failing.length, checks: failing.map((run) => run.name) },
    passed: {
      count: runs.filter((run) => run.group === "passed").length,
      checks: runs.filter((run) => run.group === "passed").map((run) => run.name),
    },
    failing_checks: failing.map((run) => ({
      name: run.name,
      url: `https://example.invalid/runs/${run.name}`,
    })),
    check_run_details: runs.map((run, index) => ({
      name: run.name,
      id: index + 1,
      status: run.group === "running" ? "in_progress" : "completed",
      group: run.group,
      disposition: run.disposition ?? "current",
    })),
    run_counts: {
      passed: runs.filter((run) => run.group === "passed").length,
      failed: failing.length,
      cancelled: 0,
      skipped: 0,
      running: 0,
      queued: 0,
      unresolved: 0,
    },
    statuses: [{ context: "legacy", state: "success", created_at: "2026-12-20T09:00:00Z" }],
    superseded_run_ids: [99],
    ...extra,
  };
}

const FAILED = [
  { name: "lint", group: "passed" },
  { name: "test", group: "failed" },
];
const PASSED = [
  { name: "lint", group: "passed" },
  { name: "test", group: "passed" },
];

function topicOf(raw: string): string {
  const parsed: unknown = JSON.parse(raw);
  if (typeof parsed !== "object" || parsed === null || !("topic" in parsed)) return "";
  return typeof parsed.topic === "string" ? parsed.topic : "";
}

function render(
  raw: string,
  options: {
    readonly follows?: readonly string[];
    readonly memory?: PullRequestMemory;
    readonly skipNothing?: boolean;
    readonly subject?: string;
    readonly session?: string;
  } = {}
) {
  return renderInbound(raw, options.session ?? READER, options.subject ?? topicOf(raw), undefined, {
    ...(options.follows === undefined ? {} : { follows: options.follows }),
    pullRequests: options.memory ?? createPullRequestMemory(),
    ...(options.skipNothing === undefined ? {} : { skipNothing: options.skipNothing }),
  });
}

function messageOf(content: string): Readonly<Record<string, unknown>> {
  const card = decode(content) as Card;
  return card.envoy["message"] as Readonly<Record<string, unknown>>;
}

describe("a check settlement of a pull request", () => {
  test("shows a session that follows the pull request with a wildcard a short card", () => {
    const rendered = render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), {
      follows: [`${PR}.>`],
    });
    expect(rendered.skip).toBe(false);
    const message = messageOf(rendered.content);
    expect(message).toEqual({
      repo: "acme/widgets",
      number: "7",
      sha: NEW_HEAD,
      result: "failed",
      counts: {
        passed: 1,
        failed: 1,
        cancelled: 0,
        skipped: 0,
        running: 0,
        queued: 0,
        unresolved: 0,
      },
      failing_checks: [{ name: "test", url: "https://example.invalid/runs/test" }],
      every_run: `to see each run of every settlement, envoy_subscribe ${CHECKS}`,
    });
    for (const hidden of ["check_run_details", "check_runs", "statuses", "superseded_run_ids"]) {
      expect(rendered.content).not.toContain(hidden);
    }
  });

  test("shows a session that names the checks topic the full settlement", () => {
    for (const named of [CHECKS, "github.acme.widgets.pr.7.checks"]) {
      const raw = frame(CHECKS, settlement(NEW_HEAD, FAILED));
      const rendered = render(raw, { follows: [`${PR}.>`, named] });
      const whole = render(raw, { skipNothing: true });
      expect(rendered.content).toBe(whole.content);
      expect(messageOf(rendered.content)["check_run_details"]).toBeDefined();
    }
  });

  test("shows the short card where the caller does not give the session's topics", () => {
    const rendered = render(frame(CHECKS, settlement(NEW_HEAD, PASSED)));
    expect(messageOf(rendered.content)["result"]).toBe("passed");
    expect(rendered.content).not.toContain("check_run_details");
  });

  test("keeps the full settlement where the session shows every event", () => {
    const memory = createPullRequestMemory();
    render(frame(PR, pullRequest("synchronize", NEW_HEAD)), { memory, skipNothing: true });
    const rendered = render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), {
      memory,
      skipNothing: true,
      follows: [`${PR}.>`],
    });
    expect(rendered.skip).toBe(false);
    expect(messageOf(rendered.content)["check_run_details"]).toBeDefined();
  });

  test("passes over a settlement of an older head once a later event names a newer head", () => {
    const memory = createPullRequestMemory();
    expect(render(frame(PR, pullRequest("synchronize", NEW_HEAD)), { memory }).skip).toBe(true);
    expect(render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), { memory }).skip).toBe(true);
    const newest = render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    expect(newest.skip).toBe(false);
    expect(messageOf(newest.content)["sha"]).toBe(NEW_HEAD);
  });

  test("keeps the newest head where an older pull request event comes late", () => {
    const memory = createPullRequestMemory();
    const later = JSON.parse(frame(PR, pullRequest("synchronize", NEW_HEAD))) as {
      issued_at: number;
    };
    render(JSON.stringify(later), { memory });
    const earlier = {
      ...(JSON.parse(frame(PR, pullRequest("labeled", OLD_HEAD))) as object),
      issued_at: later.issued_at - 60_000,
    };
    render(JSON.stringify(earlier), { memory });
    expect(render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), { memory }).skip).toBe(true);
    expect(render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory }).skip).toBe(false);
  });

  test("shows a settlement where no event of the pull request named its head", () => {
    const memory = createPullRequestMemory();
    expect(render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), { memory }).skip).toBe(false);
  });

  test("passes over a re-settlement whose result and failing checks did not change", () => {
    const memory = createPullRequestMemory();
    expect(render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory }).skip).toBe(false);
    const again = settlement(NEW_HEAD, FAILED, { superseded_settlement: "true", generation: 2 });
    expect(render(frame(CHECKS, again), { memory }).skip).toBe(true);
  });

  test("shows a re-settlement whose result changed, with a line that it replaces the earlier one", () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    const passed = render(
      frame(CHECKS, settlement(NEW_HEAD, PASSED, { superseded_settlement: "true" })),
      { memory }
    );
    expect(passed.skip).toBe(false);
    const message = messageOf(passed.content);
    expect(message["result"]).toBe("passed");
    expect(message["replaces"]).toBe("the earlier result of this commit, failed");
  });

  test("shows a re-settlement whose failing checks changed", () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    const other = [
      { name: "lint", group: "failed" },
      { name: "test", group: "passed" },
    ];
    const rendered = render(
      frame(CHECKS, settlement(NEW_HEAD, other, { superseded_settlement: "true" })),
      { memory }
    );
    expect(rendered.skip).toBe(false);
  });

  test("gives the same answer when the same message renders again", () => {
    const memory = createPullRequestMemory();
    const first = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    const shown = render(first, { memory });
    const again = frame(CHECKS, settlement(NEW_HEAD, FAILED, { superseded_settlement: "true" }));
    expect(render(again, { memory }).skip).toBe(true);
    expect(render(first, { memory })).toEqual(shown);
    expect(render(again, { memory }).skip).toBe(true);
    const push = frame(PR, pullRequest("synchronize", OLD_HEAD));
    render(push, { memory });
    expect(render(first, { memory })).toEqual(shown);
  });

  test("keeps what one session knows apart from another session", () => {
    const memory = createPullRequestMemory();
    const other = createPullRequestMemory();
    render(frame(PR, pullRequest("synchronize", NEW_HEAD)), { memory });
    const raw = frame(CHECKS, settlement(OLD_HEAD, FAILED));
    expect(render(raw, { memory }).skip).toBe(true);
    expect(render(raw, { memory: other, session: "ses_other" }).skip).toBe(false);
  });

  test("shows a session that waits for its own pull request the failure and then the pass", () => {
    const memory = createPullRequestMemory();
    const follows = [`${PR}.>`];
    render(frame(PR, pullRequest("synchronize", NEW_HEAD)), { memory, follows });
    const failed = render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory, follows });
    expect(messageOf(failed.content)["result"]).toBe("failed");
    render(frame(PR, pullRequest("synchronize", OLD_HEAD)), { memory, follows });
    const passed = render(frame(CHECKS, settlement(OLD_HEAD, PASSED)), { memory, follows });
    expect(messageOf(passed.content)["result"]).toBe("passed");
  });
});

describe("a lifecycle event of a pull request", () => {
  test("shows closed, reopened and dequeued, and passes over every other action", () => {
    for (const action of ["closed", "reopened", "dequeued"]) {
      expect(render(frame(PR, pullRequest(action))).skip).toBe(false);
    }
    for (const action of [
      "opened",
      "synchronize",
      "labeled",
      "edited",
      "review_requested",
      "enqueued",
      "auto_merge_enabled",
      "ready_for_review",
    ]) {
      expect(render(frame(PR, pullRequest(action))).skip).toBe(true);
    }
  });

  test("shows every action where the session shows every event", () => {
    expect(render(frame(PR, pullRequest("synchronize")), { skipNothing: true }).skip).toBe(false);
  });

  test("ends on closed each follow that names the pull request, and tells how to follow it again", () => {
    const naming = [
      PR,
      `${PR}.>`,
      "github.acme.widgets.pr.7.checks",
      `${PR}.comment`,
      "notifications.github.acme.widgets.pr_workflow.7.ci_yaml.completed",
      "notifications.github.acme.widgets.stream.7.>",
    ];
    const others = [
      "notifications.github.acme.widgets.pr.8.>",
      "notifications.github.acme.widgets.pr.70.>",
      "notifications.github.acme.gadgets.pr.7.>",
      "notifications.github.acme.widgets.>",
      "notifications.github.acme.widgets.pr.*.checks",
      "notifications.dispatch.issue.ACME.ACME-7.>",
    ];
    const rendered = render(frame(PR, pullRequest("closed", NEW_HEAD, { merged: true })), {
      follows: [...naming, ...others],
    });
    expect(rendered.skip).toBe(false);
    expect(rendered.endsFollows).toEqual(naming);
    const card = decode(rendered.content) as Card;
    expect(card.envoy["ended"]).toBe(
      `this session no longer follows pull request acme/widgets#7; to follow it again: envoy_subscribe ${naming
        .map((topic) => (topic.startsWith("notifications.") ? topic : `notifications.${topic}`))
        .join(" ")}`
    );
    expect((card.envoy["message"] as Record<string, unknown>)["merged"]).toBe(true);
  });

  test("ends nothing on closed where no follow names the pull request", () => {
    const rendered = render(frame(PR, pullRequest("closed")), {
      follows: ["notifications.github.acme.widgets.>"],
    });
    expect(rendered.endsFollows).toBeUndefined();
    expect(rendered.content).not.toContain("ended");
  });

  test("keeps its end when the closed message renders again after the follows ended", () => {
    const memory = createPullRequestMemory();
    const raw = frame(PR, pullRequest("closed"));
    const first = render(raw, { memory, follows: [`${PR}.>`] });
    expect(render(raw, { memory, follows: [] })).toEqual(first);
  });
});

describe("the other events of a pull request", () => {
  test("show as before", () => {
    const merge = { kind: "merge_state", repo: "acme/widgets", number: "7", head_sha: NEW_HEAD };
    for (const [topic, payload] of [
      [`${PR}.comment`, { kind: "comment", number: "7", body: "Ship it." }],
      [`${PR}.review`, { kind: "review", number: "7", state: "approved" }],
      [`${PR}.merge_state`, merge],
      [`notifications.github._._.merge_state.acme.widgets.7.${READER}`, merge],
    ] as const) {
      const memory = createPullRequestMemory();
      render(frame(PR, pullRequest("synchronize", OLD_HEAD)), { memory });
      const raw = frame(topic, payload);
      const rendered = render(raw, { memory });
      expect(rendered.skip).toBe(false);
      expect(rendered.content).toBe(render(raw, { skipNothing: true }).content);
    }
  });
});

describe("the result of a settlement", () => {
  const run = (group: string, disposition = "current") => ({
    name: `run-${group}`,
    id: 1,
    status: "completed",
    group,
    disposition,
  });
  test.each([
    ["missing", undefined, "unknown"],
    ["not a list", { passed: 1 }, "unknown"],
    ["empty", [], "unknown"],
    ["an entry without an id", [{ name: "x", group: "passed", disposition: "current" }], "unknown"],
    ["an entry of an unknown disposition", [run("passed", "replaced")], "unknown"],
    ["a failed run", [run("passed"), run("failed")], "failed"],
    ["a cancelled run", [run("passed"), run("cancelled")], "failed"],
    ["a failed and an unresolved run", [run("failed"), run("passed", "unresolved")], "failed"],
    ["an unresolved run", [run("passed"), run("passed", "unresolved")], "incomplete"],
    ["a running run", [run("passed"), run("running")], "incomplete"],
    ["a queued run", [run("queued")], "incomplete"],
    ["passed runs", [run("passed"), run("passed")], "passed"],
    ["passed and skipped runs", [run("passed"), run("skipped")], "passed"],
    ["skipped runs alone", [run("skipped")], "unknown"],
  ] as const)("is read from %s", (_name, details, expected) => {
    expect(checksResult(details)).toBe(expected);
  });
});

describe("a topic that names a pull request", () => {
  test.each([
    [PR, true],
    [`${PR}.>`, true],
    ["github.acme.widgets.pr.7.checks", true],
    ["notifications.github.acme.widgets.pr_workflow.7.ci_yaml.completed", true],
    ["notifications.github.acme.widgets.stream.7.>", true],
    ["notifications.github.acme.widgets.pr.*.checks", false],
    ["notifications.github.acme.*.pr.7.>", false],
    ["notifications.github.acme.widgets.>", false],
    ["notifications.github.acme.widgets.issue.7.>", false],
    ["notifications.github.acme.widgets.pr.seven", false],
    ["notifications.agent.ses_reader", false],
  ] as const)("%s: %p", (topic, expected) => {
    expect(namesPullRequestTopic(topic)).toBe(expected);
  });
});
