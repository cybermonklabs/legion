import { expect, test } from "bun:test";
import { rolesSchema, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import { openModel } from "../../model";
import type { Sources } from "../../sources/types";
import { migrations, refresh, routes } from ".";

const minute = 60_000;
const hour = 60 * minute;
const to = Date.UTC(2025, 0, 9, 12, 30);
const from = to - 192 * hour;
const host = "fixture-host";
const experiment = "fixture-experiment";
const sessions = [
  { role: "amber", from: to - 24 * hour - 90 * minute, to: to - 24 * hour + 15 * minute },
  { role: "cobalt", from: to - 4 * hour, to: to - 4 * hour + 30 * minute },
  { role: "jade", from: to - 3 * hour, to: to - 3 * hour + 30 * minute },
  { role: "jade", from: to - 168 * hour - 20 * minute, to: to - 168 * hour + 40 * minute },
].map((session, i) => ({ ...session, sessionId: `fixture-session-${i}` }));

const sources: Sources = {
  async *issues() {},
  async *memberships() {},
  experimentHosts: { modern: host, legacy: null },
  async *experiments() {
    for (const { role, sessionId, from: startedAt, to: endedAt } of sessions)
      yield {
        experimentId: experiment,
        host,
        sessionId,
        title: null,
        role,
        startedAt,
        endedAt,
        evidence: "experiment_path",
      };
  },
  async *activity() {
    for (const { sessionId, from: at } of sessions) yield { host, sessionId, at, count: 1 };
  },
  async *transcriptSpans() {
    for (const { sessionId, from, to } of sessions) yield { host, sessionId, from, to };
  },
  async *intervalRevisions() {
    for (const { sessionId } of sessions) yield { host, sessionId, revision: "1", certified: true };
  },
  async *intervals() {
    for (const { sessionId, from, to } of sessions)
      yield {
        host,
        sessionId,
        classified: { from, to },
        intervals: [
          {
            from,
            to,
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
      { source: "transcripts", host, through: to, state: "complete", detail: null },
      { source: "intervals", host, through: to, state: "complete", detail: null },
    ];
  },
  async transcript() {
    return [];
  },
};

const windows = [
  {
    hours: 24,
    expected: [
      ["cobalt", 1, 30 * minute],
      ["jade", 1, 30 * minute],
      ["amber", 1, 15 * minute],
    ],
  },
  {
    hours: 168,
    expected: [
      ["amber", 1, 105 * minute],
      ["jade", 2, 70 * minute],
      ["cobalt", 1, 30 * minute],
    ],
  },
];

test.each(windows)(
  "published experiment role ranks match the live roles response for $hours hours",
  async ({ hours, expected }) => {
    const model = openModel(":memory:", migrations);
    try {
      const generation = await model.refresh(
        sources,
        { from, to },
        new AbortController().signal,
        refresh()
      );
      proveMembership(model, to);
      const handle = createHandler(routes({ model, sources }));
      const query = new URLSearchParams({
        experiment,
        experimentId: experiment,
        generation: generation.id,
        hours: String(hours),
      });
      const getRoles = async () => {
        const response = await handle(
          new Request(`http://activity.test/api/timeline/roles?${query}`, {
            headers: { "Tailscale-User-Login": "operator" },
          })
        );
        expect(response.status).toBe(200);
        return response.json();
      };
      const ranked = await getRoles();
      const plantedRank = model.db.run(
        "UPDATE timeline_role_ranks SET work_ms = ? WHERE from_at = ? AND to_at = ? AND experiment_id = ? AND role = 'jade'",
        [8 * hour, to - hours * hour, to, experiment]
      );
      expect(plantedRank.changes).toBe(1);
      const withPlantedRank = rolesSchema.parse(await getRoles());
      expect(withPlantedRank.roles.rows[0]?.role).toBe("jade");
      const stamp = model.db.run(
        "UPDATE timeline_role_rank_windows SET generation_id = ? WHERE from_at = ? AND to_at = ? AND generation_id = ?",
        ["fixture-stale-generation", to - hours * hour, to, generation.id]
      );
      expect(stamp.changes).toBe(1);
      const live = await getRoles();
      const { receipt, roles, total } = rolesSchema.parse(live);
      expect(receipt.window).toMatchObject({
        from: new Date(to - hours * hour).toISOString(),
        to: new Date(to).toISOString(),
      });
      expect(total).toBe(expected.length);
      expect(
        roles.rows.map(({ role, sessions, timeByPart }) => [role, sessions, timeByPart?.work])
      ).toEqual(expected);
      expect(ranked).toStrictEqual(live);
    } finally {
      model.close();
    }
  }
);
