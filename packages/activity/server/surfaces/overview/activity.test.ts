import { expect, test } from "bun:test";
import { openModel } from "../../model";
import { withSelection } from "../../selection";
import { readActivitySummary, selectionMembers } from "./activity";
import { claimContext, claimsFor, readOverviewSources } from "./claims";

const window = { from: "2026-12-23T20:00:00.000Z", to: "2026-12-23T21:00:00.000Z" };
const from = Date.parse(window.from);
const to = Date.parse(window.to);

function sampleModel() {
  const model = openModel(":memory:");
  const sample = from + 1;
  model.db.exec(`
    UPDATE generation SET id = 'sample', start_at = ${from}, end_at = ${to},
      observed_at = ${to}, published_at = ${to}, session_spans_generation_id = 'sample';
    INSERT INTO issues VALUES ('TEST-1', 'TEST', 'Root', 'todo'),
      ('TEST-2', 'TEST', 'Child', 'todo'), ('CTRL-1', 'CTRL', 'Other root', 'done');
    INSERT INTO issue_ancestors VALUES ('TEST-1', 'TEST-2');
    INSERT INTO memberships (issue_key, host, session_id, started_at, ended_at, evidence) VALUES
      ('TEST-1', 'one', 'same', ${sample}, ${to}, '["folder"]'),
      ('TEST-2', 'one', 'same', ${sample}, ${to}, '["folder"]'),
      ('TEST-2', 'two', 'same', ${sample}, ${to}, '["folder"]'),
      ('TEST-2', 'later', 'not started', ${to}, NULL, '["folder"]'),
      ('CTRL-1', 'outside', 'control', ${sample}, ${to}, '["folder"]');
    INSERT INTO experiment_memberships (experiment_id, host, session_id, started_at, ended_at, evidence) VALUES
      ('case-one', 'farm', 'a', ${sample}, ${to}, '["experiment"]'),
      ('case-one', 'farm', 'b', ${sample}, ${to}, '["experiment"]'),
      ('case-two', 'farm', 'c', ${sample}, ${to}, '["experiment"]');
    INSERT INTO session_spans VALUES ('one', 'same', ${sample}, ${to}), ('two', 'same', ${sample}, ${to}),
      ('later', 'not started', ${to}, ${to + 60_000}), ('outside', 'control', ${sample}, ${to}),
      ('farm', 'a', ${sample}, ${to}), ('farm', 'b', ${to}, ${to + 60_000}), ('farm', 'c', ${sample}, ${to});
  `);
  return model;
}

test("Overview counts each linked session once, only while it belongs to the scope in the window", () => {
  const model = sampleModel();
  try {
    const summary = (scope: Parameters<typeof withSelection>[1]["scope"]) =>
      withSelection(model, { scope, window }, (read) => {
        const sources = readOverviewSources(model.db, read, {
          observedAt: read.observedAt,
          members: () => selectionMembers(model.db, read),
        });
        const claims = claimsFor(sources, claimContext(read));
        const { activity: summary } = readActivitySummary(model.db, read, {
          sources,
          claims,
          observedAt: read.observedAt,
        });
        if (summary.linkedSessions === null) return { summary, hosts: null };
        const members = selectionMembers(model.db, read);
        const hosts = model.db
          .query<{ host: string }, typeof members.bindings>(
            `SELECT DISTINCT host FROM (${members.sql}) ORDER BY host`
          )
          .all(members.bindings)
          .map(({ host }) => host);
        return { summary, hosts };
      });
    expect(summary({ kind: "roots", roots: ["TEST-1"] })).toEqual({
      summary: { issues: 2, linkedSessions: 2 },
      hosts: ["one", "two"],
    });
    // No issue-snapshot receipt proves the empty root, so its 0 is unknown.
    expect(summary({ kind: "roots", roots: ["TEST-999"] })).toEqual({
      summary: { issues: null, linkedSessions: null },
      hosts: null,
    });
    model.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through) VALUES
        ('issue links', NULL, ?1, 'complete', NULL, ?1),
        ('memberships', NULL, ?1, 'complete', NULL, ?1),
        ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
      [to]
    );
    expect(summary({ kind: "roots", roots: ["TEST-999"] })).toEqual({
      summary: { issues: 0, linkedSessions: 0 },
      hosts: [],
    });
    expect(summary({ kind: "experiments", ids: ["case-one"] })).toEqual({
      summary: { issues: 0, linkedSessions: 1 },
      hosts: ["farm"],
    });
    model.db.run("UPDATE generation SET session_spans_generation_id = 'older'");
    expect(summary({ kind: "roots", roots: ["TEST-1"] })).toEqual({
      summary: { issues: 2, linkedSessions: null },
      hosts: null,
    });
  } finally {
    model.close();
  }
});
