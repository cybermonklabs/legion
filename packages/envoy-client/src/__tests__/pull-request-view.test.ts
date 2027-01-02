import { describe, expect, test } from "bun:test";
import { decode } from "@toon-format/toon";

import { renderInbound } from "../delivery";
import {
  checksResult,
  createPullRequestMemory,
  namesPullRequestTopic,
  type PullRequestMemory,
  pullRequestFollowBase,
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
    updated_at: new Date(Date.parse("2026-12-20T08:00:00Z") + eventCount).toISOString(),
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
    readonly followedAfter?: (topic: string, at: number) => boolean;
    readonly subject?: string;
    readonly session?: string;
  } = {}
) {
  const rendered = renderInbound(
    raw,
    options.session ?? READER,
    options.subject ?? topicOf(raw),
    undefined,
    {
      ...(options.follows === undefined ? {} : { follows: options.follows }),
      pullRequests: options.memory ?? createPullRequestMemory(),
      followedAfter: options.followedAfter,
      ...(options.skipNothing === undefined ? {} : { skipNothing: options.skipNothing }),
    }
  );
  if (rendered.shouldShowPullRequestCard?.() === false) return { ...rendered, skip: true };
  rendered.afterPullRequestCardShown?.();
  return rendered;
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
      const whole = render(raw, { follows: [CHECKS], skipNothing: true });
      expect(rendered.content).toBe(whole.content);
      expect(messageOf(rendered.content)["check_run_details"]).toBeDefined();
    }
  });

  test("reads the current checks follow even if another caller rendered the same event first", () => {
    const memory = createPullRequestMemory();
    const raw = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    const prepared = renderInbound(raw, READER, CHECKS, undefined, { pullRequests: memory });
    expect(messageOf(prepared.content)["result"]).toBe("passed");
    expect(
      messageOf(render(raw, { memory, follows: [CHECKS] }).content)["check_run_details"]
    ).toBeDefined();
    expect(render(raw, { memory, skipNothing: true }).skip).toBe(true);
  });

  test("shows a short unknown result when the checks body is unreadable", () => {
    const raw = JSON.stringify({
      ...JSON.parse(frame(CHECKS, settlement(NEW_HEAD, PASSED))),
      payload: `{"kind":"checks","check_run_details":[${"run,".repeat(2000)}`,
    });
    const rendered = render(raw, { follows: [`${PR}.>`] });
    expect(messageOf(rendered.content)["result"]).toBe("unknown");
    expect(messageOf(rendered.content)["note"]).toContain("GitHub");
    expect(rendered.content.length).toBeLessThan(1000);
  });

  test("derives a failed result from a cut settlement's remaining run counts", () => {
    const raw = frame(CHECKS, settlement(NEW_HEAD, FAILED, { payload_omitted: true }));
    const result = render(raw);
    expect(messageOf(result.content)["result"]).toBe("failed");
    expect(messageOf(result.content)["counts"]).toMatchObject({ failed: 1, passed: 1 });
    expect(result.content).not.toContain("check_run_details");
  });

  test("uses older count fields if a cut settlement has unreadable run counts", () => {
    const raw = frame(
      CHECKS,
      settlement(NEW_HEAD, PASSED, {
        payload_truncated: true,
        run_counts: { passed: "unknown" },
      })
    );
    expect(messageOf(render(raw).content)["result"]).toBe("passed");
  });

  test("reads the publisher's run headline while ignoring commit statuses", () => {
    for (const [headline, expected] of [
      ["0 passed, 1 failed, 0 cancelled, 0 skipped; statuses: 2 passed, 0 failed", "failed"],
      ["incomplete, 3 unresolved; 0 passed, 2 failed, 0 cancelled, 0 skipped", "incomplete"],
      ["3 passed, 0 failed, 0 cancelled, 0 skipped, …", "unknown"],
      ["1 passed, 0 failed, 0 cancelled, 0 skipped; statuses: 0 passed, 1 failed", "passed"],
    ]) {
      const result = render(
        JSON.stringify({
          ...JSON.parse(frame(CHECKS, {})),
          payload: undefined,
          payload_summary: `checks settled on acme/widgets#7 @ 2222222: ${headline}`,
        })
      );
      expect(messageOf(result.content)["result"]).toBe(expected);
    }
  });

  test("bounds the list of failing links on a wildcard check card", () => {
    const runs = Array.from({ length: 100 }, (_, index) => ({
      name: `shard-${index}`,
      group: "failed",
    }));
    const rendered = render(frame(CHECKS, settlement(NEW_HEAD, runs)));
    const card = messageOf(rendered.content);
    expect(card["result"]).toBe("failed");
    expect(card["counts"]).toMatchObject({ failed: 100 });
    expect((card["failing_checks"] as unknown[]).length).toBeLessThan(100);
    expect(rendered.content.length).toBeLessThan(2500);
  });

  test("shows the short card where the caller does not give the session's topics", () => {
    const rendered = render(frame(CHECKS, settlement(NEW_HEAD, PASSED)));
    expect(messageOf(rendered.content)["result"]).toBe("passed");
    expect(rendered.content).not.toContain("check_run_details");
  });

  test("shows every lifecycle action and keeps the short settlement for wildcard follows", () => {
    const memory = createPullRequestMemory();
    const options = { memory, skipNothing: true, follows: [`${PR}.>`] };
    expect(render(frame(PR, pullRequest("synchronize", NEW_HEAD)), options).skip).toBe(false);
    const rendered = render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), options);
    expect(messageOf(rendered.content)["result"]).toBe("failed");
    expect(messageOf(rendered.content)["check_run_details"]).toBeUndefined();
    expect(render(frame(PR, pullRequest("closed")), options).endsFollows).toEqual(options.follows);
  });

  test("passes over a settlement of a head that a later push replaces", () => {
    const memory = createPullRequestMemory();
    render(frame(PR, pullRequest("opened", OLD_HEAD)), { memory });
    expect(
      render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory }).skip
    ).toBe(true);
    expect(render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), { memory }).skip).toBe(true);
    const newest = render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    expect(newest.skip).toBe(false);
    expect(messageOf(newest.content)["sha"]).toBe(NEW_HEAD);
  });

  test("a different head in a label alone gives no evidence that a commit was replaced", () => {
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
    expect(render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), { memory }).skip).toBe(false);
    expect(render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory }).skip).toBe(false);
  });

  test("shows a settlement for a previously unseen commit when another head is known", () => {
    const memory = createPullRequestMemory();
    render(frame(PR, pullRequest("opened", OLD_HEAD)), { memory });
    expect(render(frame(CHECKS, settlement(NEW_HEAD, PASSED)), { memory }).skip).toBe(false);
  });

  test("a settlement skipped for a previously replaced head can show if it becomes current", () => {
    const memory = createPullRequestMemory();
    render(frame(PR, pullRequest("opened", OLD_HEAD)), { memory });
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
    const old = frame(CHECKS, settlement(OLD_HEAD, PASSED));
    expect(render(old, { memory }).skip).toBe(true);
    render(frame(PR, pullRequest("synchronize", OLD_HEAD, { before: NEW_HEAD })), { memory });
    expect(render(old, { memory }).skip).toBe(false);
  });
  test("orders late GitHub webhooks by the pull request update time", () => {
    const memory = createPullRequestMemory();
    render(
      frame(
        PR,
        pullRequest("synchronize", NEW_HEAD, {
          updated_at: "2026-12-20T08:55:00Z",
        })
      ),
      { memory }
    );
    render(
      frame(
        PR,
        pullRequest("labeled", OLD_HEAD, {
          updated_at: "2026-12-20T08:54:00Z",
        })
      ),
      { memory }
    );
    expect(render(frame(CHECKS, settlement(NEW_HEAD, PASSED)), { memory }).skip).toBe(false);
  });

  test("shows a settlement where no event of the pull request named its head", () => {
    const memory = createPullRequestMemory();
    expect(render(frame(CHECKS, settlement(OLD_HEAD, FAILED)), { memory }).skip).toBe(false);
  });

  test("hides the before head even if the synchronize is the first event seen", () => {
    const memory = createPullRequestMemory();
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
    expect(render(frame(CHECKS, settlement(OLD_HEAD, PASSED)), { memory }).skip).toBe(true);
  });

  test("an equal-time label leaves an explicitly replaced head eligible", () => {
    const memory = createPullRequestMemory();
    const updated_at = "2026-12-20T08:55:00Z";
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD, updated_at })), {
      memory,
    });
    render(frame(PR, pullRequest("labeled", OLD_HEAD, { updated_at })), { memory });
    expect(render(frame(CHECKS, settlement(OLD_HEAD, PASSED)), { memory }).skip).toBe(false);
  });

  test("both heads remain eligible on equal-time force-pushes in both directions", () => {
    const memory = createPullRequestMemory();
    const updated_at = "2026-12-20T08:55:00Z";
    render(frame(PR, pullRequest("opened", OLD_HEAD, { updated_at })), { memory });
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD, updated_at })), {
      memory,
    });
    render(frame(PR, pullRequest("synchronize", OLD_HEAD, { before: NEW_HEAD, updated_at })), {
      memory,
    });
    expect(render(frame(CHECKS, settlement(OLD_HEAD, PASSED)), { memory }).skip).toBe(false);
    expect(render(frame(CHECKS, settlement(NEW_HEAD, PASSED)), { memory }).skip).toBe(false);
  });

  test("head decisions agree for every order of a delayed chain and force-push back", () => {
    const third = "3333333333333333333333333333333333333333";
    const neverNamed = "4444444444444444444444444444444444444444";
    const events = [
      frame(PR, pullRequest("opened", OLD_HEAD, { updated_at: "2026-12-20T08:55:00Z" })),
      frame(
        PR,
        pullRequest("synchronize", NEW_HEAD, {
          before: OLD_HEAD,
          updated_at: "2026-12-20T08:55:01Z",
        })
      ),
      frame(
        PR,
        pullRequest("synchronize", third, { before: NEW_HEAD, updated_at: "2026-12-20T08:55:02Z" })
      ),
      frame(
        PR,
        pullRequest("synchronize", OLD_HEAD, { before: third, updated_at: "2026-12-20T08:55:03Z" })
      ),
    ];
    const permutations = (remaining: readonly string[]): readonly (readonly string[])[] =>
      remaining.length === 0
        ? [[]]
        : remaining.flatMap((event, index) =>
            permutations(remaining.filter((_, other) => other !== index)).map((tail) => [
              event,
              ...tail,
            ])
          );
    const orders = permutations(events);
    expect(orders).toHaveLength(24);
    for (const order of orders) {
      const memory = createPullRequestMemory();
      for (const event of order) render(event, { memory });
      expect(
        [OLD_HEAD, NEW_HEAD, third, neverNamed].map(
          (sha) => render(frame(CHECKS, settlement(sha, PASSED)), { memory }).skip
        )
      ).toEqual([false, true, true, false]);
    }
  });

  test.each(["payload-less settlement", "listener notice"])(
    "skips a %s for a replaced head",
    (form) => {
      const memory = createPullRequestMemory();
      render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
      const headline =
        "checks settled on acme/widgets#7 @ 1111111: 2 passed, 0 failed, 0 cancelled, 0 skipped";
      const cut = JSON.parse(frame(CHECKS, {}));
      const raw =
        form === "payload-less settlement"
          ? { ...cut, payload: undefined, payload_summary: headline }
          : {
              ...cut,
              source: "envoy",
              payload: JSON.stringify({
                reason: "too_large",
                original_topic: CHECKS,
                event_id: "oversized",
                payload_summary: headline,
              }),
            };
      expect(render(JSON.stringify(raw), { memory }).skip).toBe(true);
    }
  );

  test("a later displayed envelope orders the same run regardless of generation", () => {
    const memory = createPullRequestMemory();
    const old = frame(CHECKS, settlement(NEW_HEAD, PASSED, { generation: 200 }));
    const latest = frame(CHECKS, settlement(NEW_HEAD, FAILED, { generation: 1 }));
    expect(render(latest, { memory }).skip).toBe(false);
    expect(render(old, { memory }).skip).toBe(true);
  });

  test("a newer settlement equal to the displayed card confirms its time", () => {
    const memory = createPullRequestMemory();
    const first = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    const delayed = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    const same = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    expect(render(first, { memory }).skip).toBe(false);
    expect(render(same, { memory }).skip).toBe(true);
    expect(render(delayed, { memory }).skip).toBe(true);
  });

  test("a listener notice never gives or uses a settlement ordering time", () => {
    const memory = createPullRequestMemory();
    const early = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    const shown = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    const headline =
      "checks settled on acme/widgets#7 @ 2222222: 1 passed, 1 failed, 0 cancelled, 0 skipped";
    const notice = (issued_at: number) =>
      JSON.stringify({
        ...JSON.parse(shown),
        issued_at,
        source: "envoy",
        payload: JSON.stringify({
          reason: "too_large",
          original_topic: CHECKS,
          event_id: `cut-${issued_at}`,
          payload_summary: headline,
        }),
      });
    expect(render(shown, { memory }).skip).toBe(false);
    expect(render(notice(1), { memory }).skip).toBe(false);
    const later = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    expect(render(notice(Number.MAX_SAFE_INTEGER), { memory }).skip).toBe(true);
    expect(render(later, { memory }).skip).toBe(false);
    expect(render(early, { memory }).skip).toBe(true);
  });

  test("a queued full SHA makes a cut headline ambiguous after head history turns over", () => {
    const memory = createPullRequestMemory();
    const other = `${OLD_HEAD.slice(0, 7)}${"a".repeat(33)}`;
    const queued = renderInbound(
      frame(CHECKS, settlement(other, PASSED)),
      READER,
      CHECKS,
      undefined,
      {
        pullRequests: memory,
      }
    );
    for (let index = 0; index < 1024; index++)
      render(frame(PR, pullRequest("labeled", index.toString(16).padStart(40, "0"))), { memory });
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
    const cut = JSON.stringify({
      ...JSON.parse(frame(CHECKS, {})),
      payload: undefined,
      payload_summary:
        "checks settled on acme/widgets#7 @ 1111111: 2 passed, 0 failed, 0 cancelled, 0 skipped",
    });
    expect(render(cut, { memory }).skip).toBe(false);
    expect(queued.shouldShowPullRequestCard?.()).toBe(true);
    queued.discardPullRequestCard?.();
  });

  test("checks follow mode is read again at handoff", () => {
    const memory = createPullRequestMemory();
    const wildcard = [`${PR}.>`];
    let follows = wildcard;
    const raw = frame(CHECKS, settlement(OLD_HEAD, PASSED));
    const queued = renderInbound(raw, READER, CHECKS, undefined, {
      follows,
      currentFollows: () => follows,
      pullRequests: memory,
    });
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
    expect(queued.content).not.toContain("check_run_details");
    follows = [CHECKS];
    expect(queued.shouldShowPullRequestCard?.()).toBe(true);
    expect(queued.content).toContain("check_run_details");
    queued.afterPullRequestCardShown?.();
  });

  test("a reinstated head offers its latest retained checks through the handoff again", async () => {
    const memory = createPullRequestMemory();
    const shown: string[] = [];
    const options = {
      pullRequests: memory,
      reofferChecks: (raw: string) => {
        const again = render(raw, { memory });
        if (!again.skip) shown.push(messageOf(again.content)["result"] as string);
      },
    };
    const push = (before: string, head: string, updated_at: string) =>
      render(frame(PR, pullRequest("synchronize", head, { before, updated_at })), { memory });
    push(OLD_HEAD, NEW_HEAD, "2026-12-20T08:55:00Z");
    const first = frame(CHECKS, settlement(OLD_HEAD, PASSED));
    const last = frame(CHECKS, settlement(OLD_HEAD, FAILED));
    for (const raw of [last, first]) {
      const queued = renderInbound(raw, READER, CHECKS, undefined, options);
      expect(queued.shouldShowPullRequestCard?.()).toBe(false);
    }
    push(NEW_HEAD, OLD_HEAD, "2026-12-20T08:55:01Z");
    await Promise.resolve();
    expect(shown).toEqual(["failed"]);
  });

  test("an offer that never reached the agent establishes no result order", () => {
    const memory = createPullRequestMemory();
    const old = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    const later = frame(CHECKS, settlement(NEW_HEAD, FAILED, { generation: 3 }));
    const waiting = renderInbound(later, READER, CHECKS, undefined, { pullRequests: memory });
    expect(render(old, { memory }).skip).toBe(false);
    expect(waiting.shouldShowPullRequestCard?.()).toBe(true);
  });

  test("an exact checks follow gets distinct full cards even when the head was replaced", () => {
    const memory = createPullRequestMemory();
    const follows = [CHECKS];
    const old = frame(CHECKS, settlement(OLD_HEAD, PASSED));
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), {
      memory,
      follows,
    });
    const latest = frame(CHECKS, settlement(OLD_HEAD, PASSED));
    expect(render(latest, { memory, follows }).content).toContain("check_run_details");
    expect(render(old, { memory, follows }).content).toContain("check_run_details");
    expect(render(old, { memory, follows }).skip).toBe(true);
  });

  test("an exact checks follow shows each cut settlement for a replaced head", () => {
    const memory = createPullRequestMemory();
    const follows = [CHECKS];
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
    const cut = () => frame(CHECKS, settlement(OLD_HEAD, PASSED, { payload_truncated: true }));
    const first = cut();
    const second = cut();
    for (const raw of [second, first]) {
      const shown = render(raw, { memory, follows });
      expect(shown.skip).toBe(false);
      expect(messageOf(shown.content)["result"]).toBe("passed");
      expect(shown.content).not.toContain("check_run_details");
    }
    expect(render(first, { memory, follows }).skip).toBe(true);
  });

  test("an older pass can show when the in-flight failure is refused", async () => {
    const memory = createPullRequestMemory();
    const pass = frame(CHECKS, settlement(NEW_HEAD, PASSED));
    const failure = renderInbound(
      frame(CHECKS, settlement(NEW_HEAD, FAILED)),
      READER,
      CHECKS,
      undefined,
      {
        pullRequests: memory,
      }
    );
    const next = renderInbound(pass, READER, CHECKS, undefined, { pullRequests: memory });
    expect(failure.shouldShowPullRequestCard?.()).toBe(true);
    const handoff = next.pullRequestCardAtHandoff?.(next.content);
    failure.discardPullRequestCard?.();
    expect(await handoff).toContain("result: passed");
    next.afterPullRequestCardShown?.();
  });

  test("a matching pass waiting for display advances the confirmed time", async () => {
    const memory = createPullRequestMemory();
    const offer = (raw: string) =>
      renderInbound(raw, READER, CHECKS, undefined, { pullRequests: memory });
    const first = offer(frame(CHECKS, settlement(NEW_HEAD, PASSED)));
    const earlierFailure = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    const repeated = offer(frame(CHECKS, settlement(NEW_HEAD, PASSED)));
    expect(first.shouldShowPullRequestCard?.()).toBe(true);
    const handoff = repeated.pullRequestCardAtHandoff?.(repeated.content);
    first.afterPullRequestCardShown?.();
    expect(await handoff).toBeUndefined();
    expect(render(earlierFailure, { memory }).skip).toBe(true);
  });

  test("an older failure matching the displayed card waits for a newer pass to confirm", async () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    const offer = (raw: string) =>
      renderInbound(raw, READER, CHECKS, undefined, { pullRequests: memory });
    const older = offer(frame(CHECKS, settlement(NEW_HEAD, FAILED)));
    const newer = offer(frame(CHECKS, settlement(NEW_HEAD, PASSED)));
    expect(newer.shouldShowPullRequestCard?.()).toBe(true);
    const handoff = older.pullRequestCardAtHandoff?.(older.content);
    newer.afterPullRequestCardShown?.();
    expect(await handoff).toBeUndefined();
  });

  test("an in-flight result delays a duplicate, and a retry can show a changed result", async () => {
    const memory = createPullRequestMemory();
    const offer = (raw: string) =>
      renderInbound(raw, READER, CHECKS, undefined, { pullRequests: memory });
    expect(render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory }).skip).toBe(false);
    const pass = frame(CHECKS, settlement(NEW_HEAD, PASSED, { generation: 2 }));
    const duplicate = frame(CHECKS, settlement(NEW_HEAD, PASSED, { generation: 2 }));
    const first = offer(pass);
    const second = offer(duplicate);
    expect(first.shouldShowPullRequestCard?.()).toBe(true);
    const waiting = second.shouldShowPullRequestCard?.();
    first.discardPullRequestCard?.();
    expect(await waiting).toBe(true);
    second.discardPullRequestCard?.();
    const retry = offer(pass);
    expect(retry.shouldShowPullRequestCard?.()).toBe(true);
    const change = offer(frame(CHECKS, settlement(NEW_HEAD, FAILED, { generation: 3 })));
    expect(change.skip).toBe(false);
    expect(change.shouldShowPullRequestCard?.()).toBe(true);
    change.afterPullRequestCardShown?.();
    retry.afterPullRequestCardShown?.();
    expect(
      offer(
        frame(CHECKS, settlement(NEW_HEAD, FAILED, { generation: 4 }))
      ).shouldShowPullRequestCard?.()
    ).toBe(false);
  });

  test("a previously skipped redelivery can show once the displayed result changes", () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    const same = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    expect(render(same, { memory }).skip).toBe(true);
    const pass = JSON.parse(frame(CHECKS, settlement(NEW_HEAD, PASSED)));
    expect(
      render(JSON.stringify({ ...pass, issued_at: JSON.parse(same).issued_at }), { memory }).skip
    ).toBe(false);
    expect(render(same, { memory }).skip).toBe(false);
  });

  test("a full settlement and a cut notice share the original event ID", () => {
    const memory = createPullRequestMemory();
    const raw = frame(CHECKS, settlement(NEW_HEAD, FAILED), "same-event");
    const notice = JSON.stringify({
      ...JSON.parse(raw),
      event_id: "notice-event",
      source: "envoy",
      payload: JSON.stringify({
        reason: "too_large",
        original_topic: CHECKS,
        event_id: "same-event",
        payload_summary:
          "checks settled on acme/widgets#7 @ 2222222: 1 passed, 1 failed, 0 cancelled, 0 skipped",
      }),
    });
    expect(render(raw, { memory, follows: [CHECKS] }).skip).toBe(false);
    expect(render(notice, { memory, follows: [CHECKS] }).skip).toBe(true);
  });

  test("a confirmed settlement redelivery leaves the following result in arrival order", () => {
    const memory = createPullRequestMemory();
    const failed = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    expect(render(failed, { memory }).skip).toBe(false);
    expect(render(frame(CHECKS, settlement(NEW_HEAD, PASSED)), { memory }).skip).toBe(false);
    expect(render(failed, { memory }).skip).toBe(true);
    expect(render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory }).skip).toBe(false);
  });

  test("a newer settlement can make a superseded run current again", () => {
    const memory = createPullRequestMemory();
    const renderRun = (
      id: number,
      group: string,
      generation: number,
      superseded_run_ids: number[]
    ) =>
      render(
        frame(
          CHECKS,
          settlement(NEW_HEAD, [{ name: "test", group }], {
            generation,
            check_run_details: [{ name: "test", id, group, disposition: "current" }],
            superseded_run_ids,
          })
        ),
        { memory }
      );
    expect(renderRun(300, "failed", 1, []).skip).toBe(false);
    expect(renderRun(302, "failed", 3, [301]).skip).toBe(true);
    expect(renderRun(301, "passed", 2, []).skip).toBe(false);
    expect(renderRun(299, "failed", 1, []).skip).toBe(false);
  });

  test("passes over a re-settlement whose result and failing checks did not change", () => {
    const memory = createPullRequestMemory();
    expect(render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory }).skip).toBe(false);
    const again = settlement(NEW_HEAD, FAILED, { superseded_settlement: "true", generation: 2 });
    expect(render(frame(CHECKS, again), { memory }).skip).toBe(true);
  });

  test("shows an arrived passing rerun with a lower run ID and a reset generation", () => {
    const memory = createPullRequestMemory();
    const show = (id: number, group: string, generation: number) =>
      render(
        frame(
          CHECKS,
          settlement(NEW_HEAD, [{ name: "test", group }], {
            check_run_details: [{ name: "test", id, group, disposition: "current" }],
            generation,
          })
        ),
        { memory }
      );
    expect(messageOf(show(301, "cancelled", 7).content)["result"]).toBe("failed");
    expect(messageOf(show(201, "passed", 1).content)["result"]).toBe("passed");
  });

  test("a pending changed result cannot hide a return to the last confirmed result", () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    const pending = renderInbound(
      frame(CHECKS, settlement(NEW_HEAD, PASSED, { generation: 2 })),
      READER,
      CHECKS,
      undefined,
      { pullRequests: memory }
    );
    const back = renderInbound(
      frame(CHECKS, settlement(NEW_HEAD, FAILED, { generation: 3 })),
      READER,
      CHECKS,
      undefined,
      { pullRequests: memory }
    );
    expect(pending.skip).toBe(false);
    expect(back.skip).toBe(false);
  });

  test("shows changes in arrival order even at the same generation or snapshot", () => {
    const memory = createPullRequestMemory();
    const show = (runs: readonly Run[], snapshot: string) =>
      render(frame(CHECKS, settlement(NEW_HEAD, runs, { generation: 7, snapshot })), { memory });
    expect(show(FAILED, "failed").skip).toBe(false);
    expect(show(PASSED, "different").skip).toBe(false);
    expect(show(FAILED, "different").skip).toBe(false);
    expect(show(FAILED, "changed").skip).toBe(true);
  });

  test("passes over an identical result after the publisher forgets the previous settlement", () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, PASSED)), { memory });
    expect(render(frame(CHECKS, settlement(NEW_HEAD, PASSED)), { memory }).skip).toBe(true);
  });

  test("shows a re-settlement whose result changed, with a line that it replaces the earlier one", () => {
    const memory = createPullRequestMemory();
    render(frame(CHECKS, settlement(NEW_HEAD, FAILED)), { memory });
    const passed = render(
      frame(CHECKS, settlement(NEW_HEAD, PASSED, { superseded_settlement: "true", generation: 2 })),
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
      frame(CHECKS, settlement(NEW_HEAD, other, { superseded_settlement: "true", generation: 2 })),
      { memory }
    );
    expect(rendered.skip).toBe(false);
  });

  test("passes over a message already confirmed and continues to suppress unchanged results", () => {
    const memory = createPullRequestMemory();
    const first = frame(CHECKS, settlement(NEW_HEAD, FAILED));
    expect(render(first, { memory }).skip).toBe(false);
    const again = frame(CHECKS, settlement(NEW_HEAD, FAILED, { superseded_settlement: "true" }));
    expect(render(again, { memory }).skip).toBe(true);
    expect(render(first, { memory }).skip).toBe(true);
    expect(render(again, { memory }).skip).toBe(true);
    const push = frame(PR, pullRequest("synchronize", OLD_HEAD));
    render(push, { memory });
    expect(render(first, { memory }).skip).toBe(true);
  });

  test("keeps what one session knows apart from another session", () => {
    const memory = createPullRequestMemory();
    const other = createPullRequestMemory();
    render(frame(PR, pullRequest("opened", OLD_HEAD)), { memory });
    render(frame(PR, pullRequest("synchronize", NEW_HEAD, { before: OLD_HEAD })), { memory });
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
  test("a queued close omits the end-of-follows text after a newer ask", async () => {
    const raw = frame(PR, pullRequest("closed"));
    const follows = [PR, `${PR}.>`];
    let repeated = false;
    const closed = renderInbound(raw, READER, PR, undefined, {
      follows,
      currentFollows: () => follows,
      followedAfter: () => repeated,
      pullRequests: createPullRequestMemory(),
    });
    const prepared = closed.content;
    expect(prepared).toContain("This session will end its follows");
    repeated = true;
    const handed = closed.pullRequestCardAtHandoff?.(prepared) ?? prepared;
    expect(await handed).not.toContain("This session will end its follows");
    expect(closed.afterPullRequestCardShown?.()).toBeUndefined();
  });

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
      `This session will end its follows of pull request acme/widgets#7.\nTo follow it again, run these commands.\n${[
        `envoy_subscribe '${PR}.>'`,
        `envoy_subscribe ${PR}.checks`,
        `envoy_subscribe ${PR}.comment`,
        "envoy_subscribe notifications.github.acme.widgets.pr_workflow.7.ci_yaml.completed",
        "envoy_subscribe 'notifications.github.acme.widgets.stream.7.>'",
      ].join("\n")}`
    );
    expect((card.envoy["message"] as Record<string, unknown>)["merged"]).toBe(true);
  });

  test("leaves the implicit base out of the follow-again commands", () => {
    const raw = frame(PR, pullRequest("closed"));
    const rendered = renderInbound(raw, READER, PR, undefined, {
      pullRequests: createPullRequestMemory(),
      follows: [PR, CHECKS],
      askedFollows: [CHECKS],
    });
    expect(rendered.endsFollows).toEqual([PR, CHECKS]);
    expect((decode(rendered.content) as Card).envoy["ended"]).toBe(
      `This session will end its follows of pull request acme/widgets#7.\nTo follow it again, run these commands.\nenvoy_subscribe ${CHECKS}`
    );
  });

  test("lists adopted parts alongside requested parts in follow-again commands", () => {
    const raw = frame(PR, pullRequest("closed"));
    const rendered = renderInbound(raw, READER, PR, undefined, {
      pullRequests: createPullRequestMemory(),
      follows: [PR, CHECKS, `${PR}.comment`],
      askedFollows: [CHECKS],
    });
    expect((decode(rendered.content) as Card).envoy["ended"]).toBe(
      `This session will end its follows of pull request acme/widgets#7.\nTo follow it again, run these commands.\nenvoy_subscribe ${CHECKS}\nenvoy_subscribe ${PR}.comment`
    );
  });

  test("ends nothing on closed where no follow names the pull request", () => {
    const rendered = render(frame(PR, pullRequest("closed")), {
      follows: ["notifications.github.acme.widgets.>"],
    });
    expect(rendered.endsFollows).toBeUndefined();
    expect(rendered.content).not.toContain("ended");
  });

  test("recomputes which follows can end when the same close is rendered again", () => {
    const memory = createPullRequestMemory();
    const raw = frame(PR, pullRequest("closed"));
    render(raw, { memory, follows: [`${PR}.>`] });
    expect(render(raw, { memory, follows: [] }).endsFollows).toBeUndefined();
    expect(render(raw, { memory, follows: [`${PR}.checks`] }).endsFollows).toEqual([
      `${PR}.checks`,
    ]);
  });

  test("shows a replayed close without ending follows after a newer reopen", () => {
    const memory = createPullRequestMemory();
    const raw = frame(PR, pullRequest("closed"));
    render(raw, { memory, follows: [`${PR}.>`] });
    render(frame(PR, pullRequest("reopened")), { memory });
    const replayed = render(raw, { memory, follows: [`${PR}.>`] });
    expect(replayed.skip).toBe(false);
    expect(replayed.endsFollows).toBeUndefined();
  });

  test("an equal-time reopen supersedes a pending close and a replay cannot supersede it back", () => {
    const memory = createPullRequestMemory();
    const updated_at = "2026-12-20T08:55:00Z";
    const raw = frame(PR, pullRequest("closed", NEW_HEAD, { updated_at }));
    const follows = [`${PR}.>`];
    const closed = renderInbound(raw, READER, PR, undefined, { follows, pullRequests: memory });
    expect(closed.endsFollows).toEqual(follows);
    render(frame(PR, pullRequest("reopened", NEW_HEAD, { updated_at })), { memory, follows });
    expect(closed.afterPullRequestCardShown?.()).toBeUndefined();
    expect(render(raw, { memory, follows }).endsFollows).toBeUndefined();
    const next = frame(PR, pullRequest("closed", NEW_HEAD, { updated_at }));
    expect(render(next, { memory, follows }).endsFollows).toBeUndefined();
    const later = frame(
      PR,
      pullRequest("closed", NEW_HEAD, { updated_at: "2026-12-20T08:55:01Z" })
    );
    expect(render(later, { memory, follows }).endsFollows).toEqual(follows);
  });

  test("an equal-time close received after a reopen keeps the follows", () => {
    const memory = createPullRequestMemory();
    const updated_at = "2026-12-20T08:55:00Z";
    const closed = frame(PR, pullRequest("closed", NEW_HEAD, { updated_at }));
    render(frame(PR, pullRequest("reopened", NEW_HEAD, { updated_at })), { memory });
    expect(render(closed, { memory, follows: [`${PR}.>`] }).endsFollows).toBeUndefined();
  });

  test("an equal-time merged close ends follows after a reopen", () => {
    const memory = createPullRequestMemory();
    const updated_at = "2026-12-20T08:55:00Z";
    const follows = [`${PR}.>`];
    render(frame(PR, pullRequest("reopened", NEW_HEAD, { updated_at })), { memory, follows });
    const raw = frame(PR, pullRequest("closed", NEW_HEAD, { updated_at, merged: true }));
    const card = renderInbound(raw, READER, PR, undefined, { follows, pullRequests: memory });
    expect(card.afterPullRequestCardShown?.()).toEqual(follows);
    expect(card.content).toContain("will end its follows");
  });

  test("an old close card omits topics asked for after its envelope was published", () => {
    const memory = createPullRequestMemory();
    const raw = frame(PR, pullRequest("closed", NEW_HEAD, { updated_at: "2026-12-20T09:30:00Z" }));
    const { issued_at } = JSON.parse(raw);
    const before = `${PR}.comment`;
    const after = `${PR}.checks`;
    const asked = new Map([
      [before, issued_at - 1],
      [after, issued_at + 1],
    ]);
    const followedAfter = (topic: string, at: number) => (asked.get(topic) ?? 0) > at;
    const mixed = render(raw, { memory, follows: [before, after], followedAfter });
    expect(mixed.endsFollows).toEqual([before]);
    expect(mixed.content).not.toContain(after);
    expect(render(raw, { memory, follows: [after], followedAfter }).content).not.toContain(
      "will end"
    );
  });

  test("a late close webhook keeps follows after a reopen with a newer GitHub update time", () => {
    const memory = createPullRequestMemory();
    render(
      frame(
        PR,
        pullRequest("reopened", NEW_HEAD, {
          updated_at: "2026-12-20T08:55:00Z",
        })
      ),
      { memory }
    );
    const closed = frame(
      PR,
      pullRequest("closed", NEW_HEAD, {
        updated_at: "2026-12-20T08:54:00Z",
      })
    );
    const result = render(closed, { memory, follows: [`${PR}.>`] });
    expect(result.skip).toBe(false);
    expect(result.endsFollows).toBeUndefined();
  });

  test("recognizes a published merge from its summary when the lifecycle body is omitted", () => {
    const raw = JSON.stringify({
      ...JSON.parse(frame(PR, pullRequest("closed"))),
      payload: undefined,
      payload_summary: "pr merged: acme/widgets#7 by octocat → 2222222",
    });
    expect(render(raw, { follows: [`${PR}.>`] }).endsFollows).toEqual([`${PR}.>`]);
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
  const run = (group: string, disposition = "current", id = 1) => ({
    name: `run-${group}`,
    id,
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
    ["a non-positive run id", [{ ...run("passed"), id: 0 }], "unknown"],
    ["a negative run id", [{ ...run("passed"), id: -1 }], "unknown"],
    ["a fractional run id", [{ ...run("passed"), id: 0.5 }], "unknown"],
    ["a non-string status", [{ ...run("passed"), status: 1 }], "unknown"],
    ["duplicate run ids", [run("passed"), run("passed")], "unknown"],
    ["a failed run", [run("passed"), run("failed", "current", 2)], "failed"],
    ["a cancelled run", [run("passed"), run("cancelled", "current", 2)], "failed"],
    [
      "a failed and an unresolved run",
      [run("failed"), run("passed", "unresolved", 2)],
      "incomplete",
    ],
    ["an unresolved run", [run("passed"), run("passed", "unresolved", 2)], "incomplete"],
    ["a running run", [run("passed"), run("running", "current", 2)], "incomplete"],
    ["a queued run", [run("queued")], "incomplete"],
    ["passed runs", [run("passed"), run("passed", "current", 2)], "passed"],
    ["passed and skipped runs", [run("passed"), run("skipped", "current", 2)], "passed"],
    ["skipped runs alone", [run("skipped")], "unknown"],
  ] as const)("is read from %s", (_name, details, expected) => {
    expect(checksResult(details)).toBe(expected);
  });
});

describe("a topic that names a pull request", () => {
  test("a follow base keeps the subscription's private project and short spelling", () => {
    expect(pullRequestFollowBase(`private.CORE.${PR}.checks`)).toBe(`private.CORE.${PR}`);
    expect(pullRequestFollowBase("github.acme.widgets.pr.7.checks")).toBe(
      "github.acme.widgets.pr.7"
    );
  });

  test.each([
    [PR, true],
    [`${PR}.>`, true],
    ["github.acme.widgets.pr.7.checks", true],
    ["notifications.github.acme.widgets.pr_workflow.7.ci_yaml.completed", true],
    ["notifications.github.acme.widgets.stream.7.>", true],
    ["notifications.github.acme.widgets.pr.*.checks", false],
    ["notifications.github.acme.*.pr.7.>", false],
    [`${PR}.>.checks`, false],
    [`${PR}..checks`, false],
    ["notifications.github.acme.wid*gets.pr.7.checks", false],
    ["notifications.github.acme.widgets.>", false],
    ["notifications.github.acme.widgets.issue.7.>", false],
    ["notifications.github.acme.widgets.pr.seven", false],
    ["notifications.agent.ses_reader", false],
  ] as const)("%s: %p", (topic, expected) => {
    expect(namesPullRequestTopic(topic)).toBe(expected);
  });
});
