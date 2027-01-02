import { expect, test } from "bun:test";
import { sessionMembershipProofSource, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import { openModel } from "../../model";
import type { Sources } from "../../sources/types";
import { migrations, refresh, routes } from ".";

const from = Date.parse("2025-01-01T00:00:00.000Z");
const to = from + 3_600_000;
const headers = { "Tailscale-User-Login": "operator" };
const window = new URLSearchParams({
  from: new Date(from).toISOString(),
  to: new Date(to).toISOString(),
});
test("isolates experiment rows, expands their roles and checks session membership before the store read", async () => {
  const sources: Sources = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: "Issue", status: "open", ancestors: [] };
    },
    async *memberships() {
      yield {
        issueKey: "DEMO-1",
        host: "different-host",
        sessionId: "same",
        title: null,
        role: "planner",
        startedAt: from,
        endedAt: to,
        evidence: ["title"],
      };
    },
    experimentHosts: { modern: "experiment-host", legacy: null },
    async *experiments() {
      yield {
        experimentId: "case-one",
        host: "experiment-host",
        sessionId: "same",
        title: "Run",
        role: "worker",
        startedAt: from,
        endedAt: from + 2_000,
        evidence: "experiment_path",
      };
      yield {
        experimentId: "case-two",
        host: "experiment-host",
        sessionId: "second",
        title: null,
        role: null,
        startedAt: from,
        endedAt: to,
        evidence: "experiment_path",
      };
      // The stored starts and ends do not decide the window; each session's observed span does.
      for (const [id, startedAt, endedAt] of [
        ["ends-at-start", from - 1, from],
        ["starts-at-start", from, null],
        ["starts-at-end", to, null],
        ["old-without-end", from - 1, null],
        ["stale-end", from, from + 1],
      ] as const)
        yield {
          experimentId: "boundary",
          host: "experiment-host",
          sessionId: id,
          startedAt,
          endedAt,
          title: null,
          role: null,
          evidence: "experiment_path",
        };
    },
    async *activity() {
      yield { host: "experiment-host", sessionId: "same", at: from + 1, count: 2 };
      yield { host: "experiment-host", sessionId: "stale-end", at: from + 1_800_000, count: 1 };
    },
    async *transcriptSpans() {
      yield { host: "different-host", sessionId: "same", from, to: from + 10 };
      for (const [id, start, end] of [
        ["ends-at-start", from - 10, from - 1],
        ["starts-at-start", from, from + 5],
        ["starts-at-end", to, to + 5],
        ["old-without-end", from - 100, from + 50],
      ] as const)
        yield { host: "experiment-host", sessionId: id, from: start, to: end };
    },
    async *intervalRevisions() {
      yield { host: "experiment-host", sessionId: "same", revision: "1", certified: true };
    },
    async *intervals() {
      yield {
        host: "experiment-host",
        sessionId: "same",
        classified: { from, to: from + 2_000 },
        intervals: [
          {
            from,
            to: from + 2_000,
            state: "model",
            classifier: workTimeClassification.classifierVersion,
            revision: "1",
          },
        ],
      };
    },
    async *markers() {},
    async coverage() {
      return [
        {
          source: "transcripts",
          host: "experiment-host",
          through: from + 2_000,
          state: "complete",
          detail: null,
        },
        {
          source: "intervals",
          host: "experiment-host",
          through: to,
          state: "complete",
          detail: null,
        },
      ];
    },
    async transcript(host, id) {
      if (host !== "experiment-host" || id !== "same")
        throw Error("A wrong session escaped the checked read model");
      return [{ id: "event-1", at: from + 1, kind: "assistant", text: "Evidence" }];
    },
  };
  const model = openModel(":memory:", migrations);
  try {
    const generation = await model.refresh(
      sources,
      { from, to },
      new AbortController().signal,
      refresh()
    );
    proveMembership(model, to, ["memberships"]);
    const handle = createHandler(routes({ model, sources }));
    const get = (path: string, params: string) =>
      handle(new Request(`http://activity.test/api/${path}?${window}&${params}`, { headers }));
    const unproved = { sessions: null, timeByState: null, timeByPart: null };
    const expectUnprovedExperiments = async () => {
      const issue = await get("timeline", "root=DEMO-1");
      expect(issue.status).toBe(200);
      expect(await issue.json()).toMatchObject({
        receipt: { scope: { kind: "roots", roots: ["DEMO-1"] } },
        totals: { sessions: 1 },
      });

      const populated = await get("timeline", "experiment=case-one");
      expect(populated.status).toBe(200);
      expect(await populated.json()).toMatchObject({
        receipt: {
          scope: { kind: "experiments", ids: ["case-one"] },
          coverage: expect.arrayContaining([
            expect.objectContaining({
              source: sessionMembershipProofSource,
              state: "unknown",
              detail:
                "The store cannot verify that every session of the experiment was recorded through the selected time: neither its transcripts nor its span view say through when they are complete.",
            }),
          ]),
        },
        totals: unproved,
        experiments: { rows: [{ id: "case-one", ...unproved }] },
      });

      const empty = await get("timeline", "experiment=no-match");
      expect(empty.status).toBe(200);
      expect(await empty.json()).toMatchObject({
        receipt: { scope: { kind: "experiments", ids: ["no-match"] } },
        totals: unproved,
        experiments: { rows: [] },
      });
    };
    const experimentCoverage = model.db.query(
      "UPDATE coverage SET through = ?1, complete_through = ?2 WHERE source = 'experiment membership'"
    );
    expect(experimentCoverage.run(to, null).changes).toBe(1);
    await expectUnprovedExperiments();
    expect(experimentCoverage.run(to, to - 1).changes).toBe(1);
    await expectUnprovedExperiments();
    proveMembership(model, to, ["experiment membership"]);
    const issueTies = model.db.query(
      "UPDATE coverage SET complete_through = NULL WHERE source = 'memberships'"
    );
    expect(issueTies.run().changes).toBe(1);
    const work = {
      timeByState: { model: 2_000 },
      timeByPart: {
        work: 2_000,
        waiting: 0,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      partialWorkSessions: 1,
    };
    const page = await get("timeline", "experiment=case-one");
    expect(page.status).toBe(200);
    const indexed = await page.json();
    expect(indexed).toMatchObject({
      receipt: { scope: { kind: "experiments", ids: ["case-one"] } },
      totals: { issues: 0, experiments: 1, sessions: 1, ...work },
      experiments: { rows: [{ id: "case-one", sessions: 1, ...work }] },
      issues: { rows: [] },
    });
    expect(model.hasTimelineIndexes(generation.id)).toBe(true);
    model.db.run("DELETE FROM timeline_index_generation");
    expect(model.hasTimelineIndexes(generation.id)).toBe(false);
    expect(await (await get("timeline", "experiment=case-one")).json()).toEqual(indexed);
    const selected = `experiment=case-one&experimentId=case-one&generation=${generation.id}`;
    const roles = await get("timeline/roles", selected);
    expect(roles.status).toBe(200);
    expect(await roles.json()).toMatchObject({
      roles: { rows: [{ role: "worker", sessions: 1, ...work }], next: null },
      total: 1,
    });
    const sessions = await get("timeline/sessions", `${selected}&role=worker`);
    expect(sessions.status).toBe(200);
    expect(await sessions.json()).toMatchObject({
      sessions: {
        rows: [
          { host: "experiment-host", sessionId: "same", evidence: ["experiment_path"], ...work },
        ],
      },
    });
    const transcript = await get(
      "timeline/transcript",
      `${selected}&host=experiment-host&session=same`
    );
    expect(transcript.status).toBe(200);
    expect(await transcript.json()).toMatchObject({ entries: { rows: [{ text: "Evidence" }] } });
    expect(
      (await get("timeline/transcript", `${selected}&host=different-host&session=same`)).status
    ).toBe(404);
    expect(
      (await get("timeline/roles", `experiment=case-one&issue=DEMO-1&generation=${generation.id}`))
        .status
    ).toBe(400);
    expect(await (await get("timeline", "experiment=no-match")).json()).toMatchObject({
      receipt: {
        scope: { kind: "experiments", ids: ["no-match"] },
        coverage: expect.arrayContaining([
          expect.objectContaining({
            source: "legacy trial membership",
            host: null,
            state: "unknown",
            detail: "Legacy trials are not configured for this service.",
          }),
        ]),
      },
      totals: { experiments: 0, issues: 0, sessions: 0, activityThrough: null },
      experiments: { rows: [] },
    });
    const boundary = "experiment=boundary";
    expect(await (await get("timeline", boundary)).json()).toMatchObject({
      totals: { experiments: 1, sessions: 3 },
      experiments: { rows: [{ id: "boundary", sessions: 3 }] },
    });
    const boundaryPage = await get(
      "timeline/sessions",
      `${boundary}&experimentId=boundary&generation=${generation.id}&role=(not+recorded)`
    );
    expect(
      (await boundaryPage.json()).sessions.rows.map(
        ({ sessionId }: { sessionId: string }) => sessionId
      )
    ).toEqual(["old-without-end", "starts-at-start", "stale-end"]);
    expect(await (await get("timeline", "scope=all")).json()).toMatchObject({
      totals: { issues: 1, sessions: null },
    });
    proveMembership(model, to, ["memberships"]);
    expect(await (await get("timeline", "scope=all")).json()).toMatchObject({
      totals: { issues: 1, sessions: 1 },
    });
  } finally {
    model.close();
  }
});
