import { expect, test } from "bun:test";
import type { Model } from "../../model";
import { readExperimentRecord } from "./record";
import {
  evidenceOf,
  fakeReader,
  firstRead,
  historyFailed,
  mixed,
  model,
  noRun,
  oak,
  refresh,
  secondRead,
  span,
  twoRuns,
  wren,
  wrenRecord,
  wrenRunId,
} from "./record.fixture";

const unlisted = "this test reads no CI grade listing";

test("an experiment not read yet says so, and nothing that claims it has no record", () => {
  using opened = model([oak, wren]);

  const { record, source, proofs } = readExperimentRecord(
    opened.db,
    [oak, wren],
    span.from,
    span.to,
    unlisted
  );

  expect(record.runs.map(({ experiment }) => experiment)).toEqual([oak, "wren-one"]);
  for (const reason of [...record.runs.map((run) => run.reason), source.reason, record.reason]) {
    expect(reason).toEqual(expect.stringMatching(/not read yet/));
    expect(reason).not.toMatch(/no (active )?(run|record)|holds no|not an experiment/i);
  }
  // Two experiments with two records give no grader count, and the reason names both records.
  const across = `the selected experiments (${oak}, wren-one) do not share one record, and the tool adds no grader counts across experiments`;
  expect([proofs.points.reason, proofs.functions.reason]).toEqual([across, across]);
  expect([proofs.points.added, proofs.functions.added]).toEqual([null, null]);
});

test("a selection whose every run is unknown gives each run's own reason for the whole record", async () => {
  using opened = model([oak, wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord, [oak]: noRun(oak) }).reader);
  opened.db.run("DELETE FROM experiment_record_status WHERE experiment = ?", [oak]);
  opened.db.run("DELETE FROM experiment_record_runs WHERE experiment = ?", [oak]);
  const afterReadings = Date.parse("2033-05-02T07:31:00Z");

  const { record } = readExperimentRecord(
    opened.db,
    [oak, wren],
    afterReadings,
    afterReadings + 3_600_000,
    unlisted
  );
  const reasons = record.runs.map((run) => run.reason);

  expect(reasons).toEqual([expect.stringMatching(/not read yet/), expect.any(String)]);
  expect(new Set(reasons).size).toBe(2);
  for (const run of record.runs)
    expect(record.reason).toContain(`${run.experiment}: ${run.reason}`);
});

test("beside a record that is read, the notice names the experiment whose record is not read", async () => {
  using opened = model([oak, wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord, [oak]: noRun(oak) }).reader);
  opened.db.run("DELETE FROM experiment_record_status WHERE experiment = ?", [oak]);
  opened.db.run("DELETE FROM experiment_record_runs WHERE experiment = ?", [oak]);

  const { record, source } = readExperimentRecord(
    opened.db,
    [oak, wren],
    span.from,
    span.to,
    unlisted
  );
  const notRead = record.runs.find((run) => run.experiment === oak);

  expect(record.reason).toBeNull();
  expect(notRead?.reason).toMatch(/not read yet/);
  expect(source.reason).toBe(`${oak}: ${notRead?.reason}`);
});

test("a window that ends after the last read says what that read found and when, never more", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const readAt = new Date(firstRead).toISOString();
  const afterReadings = Date.parse("2033-05-02T07:31:00Z");
  const before = readExperimentRecord(opened.db, [wren], afterReadings, span.to, unlisted);
  const atRead = readExperimentRecord(opened.db, [wren], afterReadings, firstRead, unlisted);

  const across = readExperimentRecord(
    opened.db,
    [wren],
    afterReadings,
    firstRead + 3_600_000,
    unlisted
  );
  const after = readExperimentRecord(opened.db, [wren], firstRead, firstRead + 3_600_000, unlisted);
  const shown = readExperimentRecord(opened.db, [wren], span.from, firstRead + 3_600_000, unlisted);
  const shownToRead = readExperimentRecord(opened.db, [wren], span.from, firstRead, unlisted);

  // Inside the read, the reason is the read's own finding, and the source has no note.
  expect(before.record.runs[0]?.reason).not.toContain(readAt);
  expect(before.source.reason).toBeNull();
  // A window that ends at the read is inside it.
  expect(atRead.record.runs[0]?.reason).not.toContain(readAt);
  expect(atRead.source.reason).toBeNull();
  // Past the read, each reason and the source name the read's time; the readings stay as read.
  expect(across.record.runs[0]?.reason).toContain(readAt);
  expect(across.record.runs[0]?.reason).toContain(before.record.runs[0]?.reason ?? "no reason");
  expect(after.record.runs[0]?.reason).toEqual(
    expect.stringMatching(new RegExp(`${readAt}.*not read yet`))
  );
  expect(shown.record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
  // Readings past the read: the run's reason names the read, so the readings do not read as the
  // whole window's, and the record is not unknown. The same readings up to the read have no reason.
  expect(shown.record.runs[0]?.reason).toEqual(
    expect.stringMatching(new RegExp(`${readAt}.*not read yet`))
  );
  expect(shown.record.reason).toBeNull();
  expect(shownToRead.record.runs[0]?.readings).toEqual(shown.record.runs[0]?.readings);
  expect(shownToRead.record.runs[0]?.reason).toBeNull();
  for (const { record, source } of [across, after, shown]) {
    expect(source.reason).toContain(readAt);
    expect(record.reason ?? source.reason).toContain(readAt);
  }
});

test("a window that starts at or after the last read keeps MLflow's answer when that was the cause", async () => {
  using opened = model([wren]);
  await refresh(opened, fakeReader({ "wren-one": noRun("wren-one") }).reader);
  const readAt = new Date(firstRead).toISOString();

  for (const from of [firstRead, firstRead + 60_000]) {
    const { record } = readExperimentRecord(opened.db, [wren], from, from + 3_600_000, unlisted);

    expect(record.runs[0]?.reason).toContain(readAt);
    expect(record.runs[0]?.reason).toContain(noRun("wren-one").reason);
  }
});

test("two selected experiments that keep one record show it once, in either order", async () => {
  using opened = model(["wren-one", wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record } = readExperimentRecord(opened.db, selected, span.from, span.to, unlisted);

    expect(record.runs.map((run) => run.experiment)).toEqual(["wren-one"]);
    expect(record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
  }
});

test("one record shows from the experiment with the newest stored read, whichever is listed first", async () => {
  for (const change of ["member new since the read", "older read"] as const) {
    using opened = model(["wren-one", wren]);
    await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
    if (change === "member new since the read")
      for (const table of ["experiment_record_status", "experiment_record_runs"])
        opened.db.run(`DELETE FROM ${table} WHERE experiment = 'wren-one'`);
    else
      opened.db.run("UPDATE experiment_record_status SET observed_at = ? WHERE experiment = ?", [
        secondRead,
        wren,
      ]);
    // The entry not chosen holds no reading, so only the chosen one can show them.
    opened.db.run("DELETE FROM experiment_record_readings WHERE experiment = 'wren-one'");

    for (const selected of [
      ["wren-one", wren],
      [wren, "wren-one"],
    ]) {
      const { record, source } = readExperimentRecord(
        opened.db,
        selected,
        span.from,
        span.to,
        unlisted
      );

      expect(record.runs).toEqual([
        expect.objectContaining({ experiment: "wren-one", reason: null }),
      ]);
      expect(record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
      expect(source.reason).toBeNull();
    }
  }
});

test("an experiment that keeps no record shows apart from one whose record is stored, in either order", async () => {
  using opened = model(["wren-one", wren], (experiment) =>
    experiment === "wren-one"
      ? '["experiment_path", "experiment_repository"]'
      : evidenceOf(experiment)
  );
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record } = readExperimentRecord(opened.db, selected, span.from, span.to, unlisted);

    expect(record.runs).toHaveLength(2);
    expect(record.runs.find((run) => run.runId === wrenRunId)?.readings).toHaveLength(
      wrenRecord.readings.length
    );
    expect(record.runs.find((run) => run.runId === null)?.reason).toMatch(/no launcher label/);
  }
});

test("an experiment whose only read failed shows a shared record's failure, not that it is not read, in either order", () => {
  using opened = model(["wren-one", wren]);
  const failed = "MLflow failed the read: HTTP 502";
  opened.db.run(
    `INSERT INTO experiment_record_status (experiment, failed_at, reason, failure, failed_record)
     VALUES (?, ?, ?, 'read', 'wren-one')`,
    [wren, firstRead, failed]
  );

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record } = readExperimentRecord(opened.db, selected, span.from, span.to, unlisted);

    expect(record.runs).toEqual([
      expect.objectContaining({ experiment: "wren-one", reason: failed }),
    ]);
  }
});

test("a failed read is noted beside a shared record also when another experiment's entry shows it", async () => {
  using opened = model(["wren-one", wren]);
  await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
  const failed = "MLflow failed the read: HTTP 502";
  opened.db.run(
    `UPDATE experiment_record_status SET observed_at = NULL, failed_at = ?, reason = ?,
       failure = 'read', failed_record = 'wren-one' WHERE experiment = 'wren-one'`,
    [secondRead, failed]
  );

  for (const selected of [
    ["wren-one", wren],
    [wren, "wren-one"],
  ]) {
    const { record, source } = readExperimentRecord(
      opened.db,
      selected,
      span.from,
      span.to,
      unlisted
    );

    expect(record.runs[0]?.readings).toHaveLength(wrenRecord.readings.length);
    expect(source.reason).toBe(`wren-one: ${failed}`);
  }
});

test("a failed read is named by the record ID it asked for, whatever the members say now", async () => {
  const failure = "MLflow failed the read: HTTP 502";
  const failed = historyFailed({ runId: null, runName: null, repository: null });
  // Every member session now carries only the launcher's label, so the record ID is the
  // experiment's own, no longer the ID after its linux-exp- prefix.
  const launcherOnly = (opened: Model) =>
    opened.db.run(`UPDATE experiment_memberships SET evidence = '["experiment_path"]'`);
  {
    // The read under the new ID fails; the record kept is the one read under the old ID.
    using opened = model([wren]);
    await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
    launcherOnly(opened);
    await refresh(opened, fakeReader({ [wren]: failed }).reader, { observedAt: secondRead });

    const { record, source } = readExperimentRecord(
      opened.db,
      [wren],
      span.from,
      span.to,
      unlisted
    );

    expect(record.runs.map((run) => run.experiment)).toEqual(["wren-one"]);
    expect(source.reason).toBe(`${wren}: ${failure}`);
  }
  {
    // The read under the old ID fails, and no refresh reads the record after the change.
    using opened = model([wren]);
    await refresh(opened, fakeReader({ "wren-one": wrenRecord }).reader);
    await refresh(opened, fakeReader({ "wren-one": failed }).reader, { observedAt: secondRead });
    launcherOnly(opened);

    const { source } = readExperimentRecord(opened.db, [wren], span.from, span.to, unlisted);

    expect(source.reason).toBe(`wren-one: ${failure}`);
  }
});

test("each reason names an experiment that keeps no record once, in its own words", () => {
  using opened = model([oak, mixed], (experiment) =>
    experiment === mixed ? '["experiment_path", "experiment_repository"]' : evidenceOf(experiment)
  );
  const times = (text: string | null, name: string) => (text ?? "").split(name).length - 1;

  const alone = readExperimentRecord(opened.db, [mixed], span.from, span.to, unlisted);
  const both = readExperimentRecord(opened.db, [oak, mixed], span.from, span.to, unlisted);

  expect(alone.record.runs[0]?.reason).toMatch(/no launcher label/);
  for (const text of [alone.source.reason, alone.record.reason]) expect(times(text, mixed)).toBe(1);
  // With every run unknown, the record's reason gives each run's; the notice gives each too.
  for (const text of [both.source.reason, both.record.reason])
    for (const name of [oak, mixed]) expect(times(text, name)).toBe(1);
});

test("an answer of MLflow that names its experiment is named once in the record's reason and kept whole, inside the read and past it", async () => {
  using opened = model([oak, wren]);
  // An experiment whose ID finds no active run and one whose ID finds two runs: the reader's
  // answers that name the experiment and can reach the record, whose IDs all keep the launcher's rule.
  const [none, two] = [noRun(oak), twoRuns("wren-one")] as const;
  await refresh(opened, fakeReader({ [oak]: none, "wren-one": two }).reader);
  const times = (text: string | null, part: string) => (text ?? "").split(part).length - 1;
  const readAt = new Date(firstRead).toISOString();

  for (const selected of [
    [oak, wren],
    [wren, oak],
  ]) {
    const inRead = readExperimentRecord(opened.db, selected, span.from, span.to, unlisted);
    const past = readExperimentRecord(opened.db, selected, span.from, secondRead, unlisted);
    for (const { experiment, reason } of [none, two]) {
      expect(times(inRead.record.reason, experiment)).toBe(1);
      expect(times(past.record.reason, experiment)).toBe(1);
      expect(inRead.record.reason).toContain(reason);
      expect(past.record.reason).toContain(reason);
    }
    // Past the read, each line still gives the time of that read.
    expect(times(past.record.reason, readAt)).toBe(2);
  }
});

test("past the read, each run's lines give the time of its own last read", async () => {
  const times = (text: string | null | undefined, part: string) =>
    (text ?? "").split(part).length - 1;
  const laterRead = firstRead + 120_000;
  // Both windows end past both reads and start after the readings of `wren-one`, so both runs are
  // unknown and each has a line. The first wraps each run's reason; the second starts at the later
  // read, at or after the read of `wren-one`, so its line says its window is not read yet.
  const afterReadings = Date.parse("2033-05-02T07:31:00Z");

  // Each run holds the later read in turn, so a line that takes another run's time shows it.
  for (const later of [oak, wren]) {
    using opened = model([oak, wren]);
    await refresh(opened, fakeReader({ [oak]: noRun(oak), "wren-one": wrenRecord }).reader);
    // The status is kept under the selected experiment's ID.
    const update = "UPDATE experiment_record_status SET observed_at = ? WHERE experiment = ?";
    expect(opened.db.run(update, [laterRead, later]).changes).toBe(1);
    const oakAt = new Date(later === oak ? laterRead : firstRead).toISOString();
    const wrenAt = new Date(later === wren ? laterRead : firstRead).toISOString();

    for (const [from, selected] of [
      [afterReadings, [oak, wren]],
      [afterReadings, [wren, oak]],
      [laterRead, [oak, wren]],
      [laterRead, [wren, oak]],
    ] as const) {
      const { record, source } = readExperimentRecord(
        opened.db,
        selected,
        from,
        secondRead,
        unlisted
      );
      const reasonOf = (id: string) => record.runs.find((run) => run.experiment === id)?.reason;

      expect([times(reasonOf(oak), oakAt), times(reasonOf(oak), wrenAt)]).toEqual([1, 0]);
      expect([times(reasonOf("wren-one"), oakAt), times(reasonOf("wren-one"), wrenAt)]).toEqual([
        0, 1,
      ]);
      // The record's reason holds the reason of `wren-one` whole, and the rest gives the time of
      // `oak-trial` and not the other's. Read alone, each run's note gives its own time and not the
      // other's, and the note of both holds each run's own note whole.
      const wrenReason = reasonOf("wren-one") ?? "\u0000";
      expect(times(record.reason, wrenReason)).toBe(1);
      const rest = (record.reason ?? "").replace(wrenReason, "");
      expect([times(rest, oakAt), times(rest, wrenAt)]).toEqual([1, 0]);
      expect([times(source.reason, oakAt), times(source.reason, wrenAt)]).toEqual([1, 1]);
      for (const [id, at, other] of [
        [oak, oakAt, wrenAt],
        [wren, wrenAt, oakAt],
      ] as const) {
        const alone =
          readExperimentRecord(opened.db, [id], from, secondRead, unlisted).source.reason ?? "";
        expect([times(alone, at), times(alone, other)]).toEqual([1, 0]);
        expect(times(source.reason, alone)).toBe(1);
      }
    }
  }
});

test("a reason that does not name its experiment gets the name before it, also when the ID is a word of that reason, inside the read and past it", async () => {
  const [notRead, noReading, failed] = ["read", "window", "refused"];
  using opened = model([notRead, noReading, failed]);
  await refresh(
    opened,
    fakeReader({
      [notRead]: noRun(notRead),
      [noReading]: { ...wrenRecord, experiment: noReading },
      [failed]: { ...noRun(failed), reason: "MLflow refused the read: HTTP 503", failure: "read" },
    }).reader
  );
  opened.db.run("DELETE FROM experiment_record_status WHERE experiment = ?", [notRead]);
  opened.db.run("DELETE FROM experiment_record_runs WHERE experiment = ?", [notRead]);
  const afterReadings = Date.parse("2033-05-02T07:31:00Z");
  const selected = [notRead, noReading, failed];

  // Inside the read; ending after it, which wraps the reason; and starting at it, which says the
  // window is not read yet. No window holds a reading of `window`.
  for (const [from, to] of [
    [afterReadings, afterReadings + 3_600_000],
    [afterReadings, secondRead],
    [firstRead, secondRead],
  ] as const) {
    const { record, source } = readExperimentRecord(opened.db, selected, from, to, unlisted);

    expect(record.runs.map((run) => run.experiment)).toEqual(selected);
    // `read` is a word of its run's reason by the unread state the design names, and `refused` by
    // the answer above, so a rule that reads words would drop their names.
    for (const run of [record.runs[0], record.runs[2]])
      expect(run?.reason ?? "").toMatch(new RegExp(`\\b${run?.experiment}\\b`));
    // Each run's line, in the order of the runs.
    expect(record.reason).toBe(
      record.runs.map((run) => `${run.experiment}: ${run.reason}`).join("; ")
    );
    for (const run of [record.runs[0], record.runs[2]])
      expect(source.reason).toContain(`${run?.experiment}: ${run?.reason}`);
  }
});

test("an answer that names another ID gets the experiment's own name before it", async () => {
  using opened = model([oak, wren]);
  const longer = noRun(`${oak}-2`).reason;
  await refresh(
    opened,
    fakeReader({ [oak]: { ...noRun(oak), reason: longer }, "wren-one": noRun("wren-one") }).reader
  );

  const { record } = readExperimentRecord(opened.db, [oak, wren], span.from, span.to, unlisted);

  expect(record.reason).toContain(`${oak}: ${longer}`);
});

test("past the read, each run with readings names its own read time, and only where its window passes it", async () => {
  const laterRead = firstRead + 120_000;
  const oakRecord = {
    ...wrenRecord,
    experiment: oak,
    runId: "8a1b2c3d4e5f60718293a4b5c6d7e8f9",
    runName: "Oak trial",
  };
  const pastReadOf = (at: number) =>
    expect.stringMatching(new RegExp(`${new Date(at).toISOString()}.*not read yet`));

  for (const selected of [
    [oak, wren],
    [wren, oak],
  ]) {
    using opened = model([oak, wren]);
    await refresh(opened, fakeReader({ [oak]: oakRecord, "wren-one": wrenRecord }).reader);
    const update = "UPDATE experiment_record_status SET observed_at = ? WHERE experiment = ?";
    expect(opened.db.run(update, [laterRead, oak]).changes).toBe(1);
    const reasons = (to: number) => {
      const { record } = readExperimentRecord(opened.db, selected, span.from, to, unlisted);
      expect(record.reason).toBeNull();
      for (const run of record.runs) expect(run.readings).toHaveLength(wrenRecord.readings.length);
      return Object.fromEntries(record.runs.map((run) => [run.experiment, run.reason]));
    };

    // A window that ends after both reads: each run names its own read's time.
    expect(reasons(secondRead)).toEqual({
      [oak]: pastReadOf(laterRead),
      "wren-one": pastReadOf(firstRead),
    });
    // A window that ends between the reads passes only the earlier one.
    expect(reasons(firstRead + 60_000)).toEqual({ [oak]: null, "wren-one": pastReadOf(firstRead) });
  }
});
