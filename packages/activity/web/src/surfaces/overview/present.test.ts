import { expect, test } from "bun:test";
import { effectMarkerParameters } from "../../../../server/surfaces/change-effect/contract";
import type {
  CheckinChange,
  PullHold,
} from "../../../../server/surfaces/overview/checkin/contract";
import { type Selection, selectionFrom } from "../../../../shared/contract";
import { readEffectRoute } from "../change-effect/form";
import { changeEffectHref } from "../change-effect/link";
import {
  changeLink,
  checkpointFromInput,
  holdSources,
  holdView,
  laggingHosts,
  listsThrough,
} from "./present";

const selection: Selection = {
  scope: { kind: "roots", roots: ["DEMO-1", "DEMO-2"] },
  window: { from: "2026-12-22T21:00:24.364Z", to: "2026-12-23T21:00:24.364Z" },
};
const repository = "example/project";
const revision = "abc123";
const deploy: CheckinChange = {
  id: "dispatch:7",
  kind: "deploy.recorded",
  at: "2026-12-23T16:40:36.000Z",
  observedAt: "2026-12-23T16:40:40.000Z",
  issueKey: "DEMO-1",
  href: "https://dispatch.example/issues/DEMO-1",
  text: "",
  actor: null,
  commentId: null,
  previousStatus: null,
  status: null,
  deployment: { repository, revision, number: null },
};

test("a recorded deployment opens Change effect on that deployment with the Overview selection and nothing else of the Overview", () => {
  const link = changeLink(deploy) ?? expect.unreachable();
  const url = new URL(changeEffectHref(selection, link), "http://activity.test");
  expect(selectionFrom(url.searchParams, effectMarkerParameters)).toEqual(selection);
  expect(readEffectRoute(url.searchParams)).toEqual({
    caseId: null,
    draft: {
      repository,
      changeKind: "deploy",
      changeAt: deploy.at,
      revision,
    },
  });
});

test("a deployment without a repository and a comment have no change link", () => {
  expect(
    changeLink({ ...deploy, deployment: { repository: null, revision, number: null } })
  ).toBeNull();
  expect(changeLink({ ...deploy, kind: "comment.created", deployment: null })).toBeNull();
});

test("a checkpoint entered in UTC keeps its seconds and rejects rollover dates", () => {
  expect(checkpointFromInput("2026-12-23T19:47:42.775")).toBe("2026-12-23T19:47:42.775Z");
  expect(checkpointFromInput("2026-02-31T08:00")).toBeNull();
  expect(checkpointFromInput("2026-12-23T19:47Z")).toBeNull();
});

test("a hold row takes its reason, source, time, age and link from one record, and its age from the record's own time", () => {
  const cutoff = Date.parse("2026-12-23T21:00:00.000Z");
  const hour = 3_600_000;
  const minute = 60_000;
  const check: PullHold = {
    kind: "check",
    label: "CI / unit",
    outcome: "failure",
    at: new Date(cutoff - 3 * hour - 7 * minute).toISOString(),
    receivedAt: new Date(cutoff - hour).toISOString(),
    href: "https://github.com/example/project/actions/runs/1",
  };
  const view = holdView(check, new Date(cutoff).toISOString());
  expect(view).toMatchObject({ ...holdSources.check, at: check.at, href: check.href });
  expect(view.timeKind).toBe("recorded");
  expect(view.reason).toContain(check.label);
  expect(view.reason).toContain("failure");
  expect(view.age).toMatch(/\b3\b.*\b7\b/);

  const unrecorded = holdView({ ...check, at: null }, new Date(cutoff).toISOString());
  expect(unrecorded).toMatchObject({ at: check.receivedAt, timeKind: "received" });
  expect(unrecorded.age).toMatch(/\b1\b/);
  expect(unrecorded.age).not.toMatch(/\b3\b/);

  const dependency: PullHold = {
    kind: "dependency",
    label: "DEMO-2 waits on DEMO-9",
    outcome: null,
    at: check.at,
    receivedAt: check.receivedAt,
    href: "https://dispatch.example/issues/DEMO-2",
  };
  expect(holdView(dependency, new Date(cutoff).toISOString())).toMatchObject({
    ...holdSources.dependency,
    reason: dependency.label,
    href: dependency.href,
  });
});

test("the check-in lists say the earlier cutoff they are true through, and that a failed refresh hides later changes", () => {
  const lastGood = "2026-12-25T07:21:29.000Z";
  const later = "2026-12-25T08:00:00.000Z";
  expect(listsThrough({ asOf: lastGood, observedAt: later }, { refreshError: null })).toEqual({
    at: lastGood,
    refreshFailed: false,
  });
  expect(
    listsThrough(
      { asOf: later, observedAt: lastGood },
      { refreshError: "The activity data refresh failed." }
    )
  ).toEqual({ at: lastGood, refreshFailed: true });
});

test("a host whose agent records stop inside the window comes first, one that stopped before the window is listed apart, and a host read to the cutoff is not listed", () => {
  const from = "2026-12-24T09:00:00.000Z";
  const cutoff = "2026-12-25T09:00:00.000Z";
  const row = (host: string | null, through: string | null, source = "transcripts") => ({
    source,
    host,
    through,
    state: "partial" as const,
    detail: null,
  });
  expect(
    laggingHosts(
      [
        row("devbox", "2026-12-24T23:55:00.000Z"),
        row("unread", null),
        row("retired", "2026-11-25T03:00:00.000Z"),
        row("current", cutoff),
        row("later", "2026-12-25T09:05:00.000Z"),
        row(null, "2026-12-24T10:00:00.000Z"),
        row("devbox", "2026-12-24T10:00:00.000Z", "dispatch"),
      ],
      from,
      cutoff
    )
  ).toEqual({
    recent: [
      { host: "devbox", through: "2026-12-24T23:55:00.000Z" },
      { host: "unread", through: null },
    ],
    older: [{ host: "retired", through: "2026-11-25T03:00:00.000Z" }],
  });
});

test("timestamps and dates read in UTC whatever the machine's time zone", async () => {
  const at = "2026-12-23T19:47:42.775Z";
  const script = `const present = await import(${JSON.stringify(`${import.meta.dir}/present.ts`)});
    console.log(JSON.stringify([present.formatUtc(${JSON.stringify(at)}), present.formatUtcDate(${JSON.stringify(at)})]));`;
  const child = Bun.spawnSync([process.execPath, "-e", script], {
    env: { ...process.env, TZ: "Pacific/Kiritimati" },
  });
  expect(child.stderr.toString()).toBe("");
  const [dateTime, date] = JSON.parse(child.stdout.toString()) as [string, string];
  expect(dateTime).toContain("19:47:42");
  expect(dateTime).toMatch(/\b23\b/);
  expect(date).toMatch(/\b23\b/);
  expect(date).not.toMatch(/\b24\b/);
});
