import { expect, test } from "bun:test";
import type { Model } from "../../model";
import type { Experiment } from "./contract";
import {
  day,
  experimentModel,
  measured,
  noCoverage,
  read,
  roleOf,
  sessionOf,
  uncounted,
  workHour,
} from "./read.fixture";

const counted =
  "work certification does not cover all the time 1 session may have been active in the window";
const olderSums = "work sums are unavailable for this read model generation";

/** Each figure's work: "known", or its reason when it is null. */
const shown = (experiment: Experiment): Record<string, string | number | null> => {
  const work = (parts: unknown, reason: string | null | undefined) =>
    parts !== null ? "known" : (reason ?? "no reason");
  const session = sessionOf(experiment, "no-coverage");
  return {
    total: work(experiment.total.parts, experiment.total.workMsReason),
    prover: work(
      roleOf(experiment, "prover")?.parts ?? null,
      roleOf(experiment, "prover")?.workMsReason ?? null
    ),
    reviewer: work(
      roleOf(experiment, "reviewer")?.parts ?? null,
      roleOf(experiment, "reviewer")?.workMsReason ?? null
    ),
    "no-coverage":
      session === undefined
        ? "absent"
        : session.workMs !== null
          ? "known"
          : (session.workMsReason ?? "no reason"),
    unmeasured: experiment.total.unmeasured,
  };
};

test("a member whose work no certification covers, and that the census does not list as unmeasured, leaves the reader's total and its role unknown with its reason", () => {
  const cases: [string, (model: Model) => void, Record<string, string | number | null>][] = [
    // Control: the member is certified, so every figure is known.
    [
      "no-coverage certified",
      (model) =>
        model.db.run("INSERT INTO session_work_coverage VALUES ('box-1', 'no-coverage', ?)", [
          day.to,
        ]),
      { total: "known", prover: "known", reviewer: "known", "no-coverage": "known", unmeasured: 1 },
    ],
    [
      "no-coverage with no certification",
      () => {},
      // The work read gives the member no rows, so the role's top holds no figure for it.
      {
        total: counted,
        prover: counted,
        reviewer: "known",
        "no-coverage": "absent",
        unmeasured: 1,
      },
    ],
    // A member the census lists as not measured is counted apart, as `unmeasured`, with no rows.
    [
      "no-coverage listed as not measured",
      (model) =>
        model.db.run("INSERT INTO uncounted_work VALUES ('box-1', 'no-coverage', 'unmeasured')"),
      {
        total: "known",
        prover: "known",
        reviewer: "known",
        "no-coverage": "absent",
        unmeasured: 2,
      },
    ],
    // Work sums of an older generation certify no session and leave the census unknown, so the
    // reason is the generation's alone and counts no session as uncertified.
    [
      "work sums of an older generation",
      (model) => model.db.run("UPDATE generation SET work_sums_generation_id = 'older'"),
      {
        total: olderSums,
        prover: olderSums,
        reviewer: olderSums,
        "no-coverage": "absent",
        unmeasured: null,
      },
    ],
  ];
  for (const [name, change, expected] of cases) {
    using model = experimentModel();
    // The fixture's other members: `uncounted` certified, and `unmeasured` listed as not measured.
    model.db.run("DELETE FROM uncounted_work WHERE session_id = 'uncounted'");
    model.db.run("UPDATE uncounted_work SET cause = 'unmeasured' WHERE session_id = 'unmeasured'");
    for (const member of [measured, noCoverage, uncounted]) workHour(model, member, day.from);
    change(model);
    expect([name, shown(read(model))]).toEqual([name, expected]);
  }
});
