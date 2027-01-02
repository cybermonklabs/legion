import assert from "node:assert/strict";
import type { TimeRange } from "../../model";
import {
  checksDelivery,
  credit,
  iso,
  jobRow,
  pullDelivery,
  type RunRow,
  reviewDelivery,
  runRow,
  type Step,
  type StoreRows,
  type Time,
} from "./sql-fixture-store";

const start = Date.parse("2026-12-20T00:00:00.000Z");
/** A time of the storage scenarios, in minutes after their start. */
export const at = (minutes: number) => start + minutes * 60_000;

function history(): StoreRows {
  const rows: StoreRows = { credits: [], deliveries: [], runs: [], jobs: [] };
  for (let number = 10; number < 22; number++) {
    rows.credits.push(credit(number, number === 11 ? { merged: at(50) } : {}));
    rows.deliveries.push(
      pullDelivery(number, at(number), number % 3 === 0 ? { draft: "true" } : {}),
      reviewDelivery(
        number,
        `${5000 + number}`,
        at(30 + number),
        number % 2 ? "approved" : "changes_requested"
      ),
      checksDelivery(number, at(41 + number), [[`${7000 + number}`, `job ${7000 + number}`, ""]])
    );
    const run = `${100 + number}`;
    rows.runs.push(
      runRow(run, at(40 + number), { rank: 1, status: "queued", pulls: [number], created: at(39) }),
      runRow(run, at(42 + number), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [number],
        created: at(39),
        started: at(40 + number),
      })
    );
    rows.jobs.push(
      jobRow(`${7000 + number}`, run, at(43 + number), {
        started: at(42 + number),
        completed: at(42 + number),
      })
    );
  }
  rows.deliveries.push(
    pullDelivery(12, at(-120), {}, { updated: at(-121) }),
    reviewDelivery(12, "6012", at(-100), "approved"),
    pullDelivery(25, at(100)),
    checksDelivery(25, at(31), [["7025", "job 7025", ""]]),
    checksDelivery(15, at(31), [["7215", "job 7215", ""]]),
    pullDelivery(13, at(5), { action: "enqueued" }),
    pullDelivery(13, at(8), { action: "dequeued", reason: "CI_FAILURE" }, { updated: at(4) }),
    pullDelivery(14, at(-100), { action: "enqueued" }),
    pullDelivery(14, at(-95), { action: "dequeued", reason: "MERGE_CONFLICT" }),
    pullDelivery(14, at(-90))
  );
  rows.credits.push(credit(25), credit(26), credit(27));
  rows.deliveries.push(
    pullDelivery(26, at(-55)),
    reviewDelivery(26, "6026", at(-50), "approved"),
    pullDelivery(27, at(-90))
  );
  rows.runs.push(
    runRow("125", at(30), { rank: 2, status: "in_progress", pulls: [25], created: at(29) }),
    runRow("125", at(32), {
      rank: 3,
      status: "completed",
      conclusion: "success",
      pulls: [25],
      created: at(29),
    }),
    runRow("132", at(100), { rank: 2, status: "in_progress", pulls: [18], created: at(99) }),
    runRow("133", at(101), { rank: 2, status: "in_progress", pulls: [19], created: at(99) })
  );
  rows.jobs.push(
    jobRow("7025", "125", at(33), { created: at(30), completed: at(30) }),
    jobRow("7112", "112", at(56), { conclusion: "failure", created: at(52), completed: at(52) })
  );
  return rows;
}

function changed(change: (rows: StoreRows) => void) {
  const rows = history();
  change(rows);
  return rows;
}

const gadgets = "example/gadgets";

function secondRepository(): StoreRows {
  const rows = history();
  for (const number of [50, 51]) {
    const run = `${200 + number}`;
    rows.credits.push(credit(number, { repo: gadgets, ...(number === 51 && { merged: at(70) }) }));
    rows.deliveries.push(
      pullDelivery(number, at(number - 40), {}, { repo: gadgets }),
      reviewDelivery(number, `${6000 + number}`, at(number), "approved", { repo: gadgets }),
      checksDelivery(number, at(number + 5), [[`${8000 + number}`, `job ${8000 + number}`, ""]], {
        repo: gadgets,
      })
    );
    rows.runs.push(
      runRow(run, at(number + 6), {
        repo: gadgets,
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [number],
        created: at(number + 2),
        started: at(number + 3),
      })
    );
    rows.jobs.push(
      jobRow(`${8000 + number}`, run, at(number + 7), {
        repo: gadgets,
        started: at(number + 4),
        completed: at(number + 4),
      })
    );
  }
  return rows;
}

function headHistory(): StoreRows {
  const rows = history();
  rows.credits.push(credit(40));
  rows.deliveries.push(pullDelivery(40, at(-55), { action: "opened", head_sha: "h40" }));
  rows.runs.push(
    runRow("140", at(-48), {
      rank: 3,
      status: "completed",
      conclusion: "success",
      pulls: [],
      head: "h40",
      created: at(-50),
      started: at(-49),
    })
  );
  rows.jobs.push(jobRow("7140", "140", at(-47), { created: at(-49), completed: at(-49) }));
  return rows;
}

function headChanged(change: (rows: StoreRows) => void) {
  const rows = headHistory();
  change(rows);
  return rows;
}

function quietDay(): StoreRows {
  const rows = history();
  for (const number of [33, 34, 35]) {
    rows.credits.push(credit(number));
    rows.deliveries.push(pullDelivery(number, at(-50)));
  }
  return rows;
}

function quietChanged(change: (rows: StoreRows) => void) {
  const rows = quietDay();
  change(rows);
  return rows;
}

function headRuns(): StoreRows {
  const completed = (run: string, head: string, created: Time, rest: Partial<RunRow> = {}) =>
    runRow(run, created + 2 * 60_000, {
      rank: 3,
      status: "completed",
      conclusion: "success",
      pulls: [],
      head,
      created,
      started: created + 60_000,
      ...rest,
    });
  return {
    credits: [credit(60), credit(61), credit(62), credit(63), credit(64)],
    deliveries: [
      pullDelivery(60, at(6), { action: "opened", head_sha: "h60" }),
      pullDelivery(61, at(6), { action: "synchronize", head_sha: "h61" }),
      pullDelivery(62, at(7), { action: "reopened", head_sha: "h61" }),
      pullDelivery(63, at(26), { action: "synchronize", head_sha: "h63" }),
      pullDelivery(64, at(15), { action: "opened", head_sha: "h64" }, { updated: at(9) }),
    ],
    runs: [
      completed("900", "h60", at(10)),
      completed("901", "h61", at(10)),
      completed("902", "h60", at(10), { event: "push" }),
      completed("903", "h63", at(20)),
      completed("904", "h64", at(10)),
    ],
    jobs: [
      jobRow("9900", "900", at(13), { created: at(11), completed: at(11) }),
      jobRow("9901", "901", at(13), { created: at(11), completed: at(11) }),
      jobRow("9902", "902", at(13), { created: at(11), completed: at(11) }),
      jobRow("9903", "903", at(23), { created: at(21), completed: at(21) }),
      jobRow("9904", "904", at(13), { created: at(11), completed: at(11) }),
    ],
  };
}

function merged(rows: StoreRows) {
  const newest = <T extends { rank: number; received: Time }>(
    all: T[],
    key: (row: T) => string
  ) => {
    const kept = new Map<string, T>();
    for (const row of all) {
      const previous = kept.get(key(row));
      const newer =
        !previous ||
        row.rank > previous.rank ||
        (row.rank === previous.rank && row.received > previous.received);
      if (newer) kept.set(key(row), row);
    }
    return [...kept.values()];
  };
  rows.runs = newest(rows.runs, (row) => `${row.repo}#${row.run}:${row.attempt}`);
  rows.jobs = newest(rows.jobs, (row) => `${row.repo}#${row.job}`);
}

/** The cut of the first refresh of each incremental case. */
export const historyCut: TimeRange = { from: at(-60), to: at(120) };
const next: TimeRange = { from: at(-60), to: at(125) };
const oneRefresh: TimeRange = { from: at(0), to: at(60) };

function eightReceiptRows(): StoreRows {
  const receiptAt = (minute: number) => at(1350 + minute);
  const numbers = [71, 72, 73, 74, 75, 76, 77, 78];
  const checkReceipts = [
    [71, -10],
    [72, 25],
    [73, 10],
    [74, 100],
    [76, 185],
    [77, 105],
    [78, 10],
  ] as const;
  const jobs = [
    [71, 159, 115],
    [72, 160, 115],
    [73, 119, 100],
    [74, 161, 115],
    [75, 162, 115],
    [76, 163, 115],
    [77, 186, 115],
    [78, 110, 95],
  ] as const;
  return {
    credits: numbers.map((number) => credit(number)),
    deliveries: [
      ...numbers.map((number) =>
        pullDelivery(number, receiptAt(number === 78 ? 115 : number === 75 ? 100 : 30))
      ),
      ...checkReceipts.map(([number, received]) =>
        checksDelivery(number, receiptAt(received), [
          [String(90100 + number), `only-check-${number}`, "failure"],
        ])
      ),
    ],
    runs: [
      runRow("8123", receiptAt(5), {
        rank: 3,
        status: "completed",
        conclusion: "failure",
        pulls: [],
        event: "merge_group",
        head: "different-sha",
      }),
    ],
    jobs: jobs.map(([number, received, created]) =>
      jobRow(String(90100 + number), "8123", receiptAt(received), {
        conclusion: "failure",
        created: receiptAt(created),
        started: receiptAt(created + 1),
        completed: receiptAt(created + 1),
        label: `only-check-${number}`,
      })
    ),
  };
}

/** The source rows and rolled cut for the eight-pull newest receipt comparison. */
export const eightReceiptStep = {
  state: "eight newest receipts",
  cut: { from: at(1370), to: at(1530), observedAt: at(1530) },
} as const satisfies Step;

/**
 * The store rows of each state the storage scenarios read. A state's name says how it differs
 * from `history`, the state the first refresh of each incremental case reads.
 */
export const storageStates: Record<string, () => StoreRows> = {
  "second repository": secondRepository,
  [eightReceiptStep.state]: eightReceiptRows,
  snapshots: () => ({
    credits: [credit(1), credit(2)],
    deliveries: [
      pullDelivery(1, at(10), { draft: "true", title: "Add Ünïcode Title" }),
      pullDelivery(1, at(20), {
        merged: "true",
        merged_at: iso(at(20) - 1_000),
        state: "closed",
        title: "Add Ünïcode Title",
      }),
      pullDelivery(2, at(15), { draft: "true", title: "" }),
    ],
    runs: [],
    jobs: [],
  }),
  census: () => ({
    credits: [credit(3, { merged: at(30) }), credit(4, { closed: at(30) })],
    deliveries: [
      pullDelivery(3, at(31), { state: "closed" }, { updated: at(30) }),
      pullDelivery(4, at(31), { state: "closed" }, { updated: at(30) }),
      pullDelivery(4, at(41), {}, { updated: at(40) }),
    ],
    runs: [],
    jobs: [],
  }),
  "merge edited later": () => {
    const merged = { merged: "true", merged_at: iso(at(5)), state: "closed" };
    return {
      credits: [credit(70), credit(71)],
      deliveries: [
        pullDelivery(70, at(40), { ...merged, action: "edited" }),
        pullDelivery(71, at(6), { ...merged, action: "closed" }, { updated: at(5) }),
        pullDelivery(71, at(45), { ...merged, action: "edited" }),
      ],
      runs: [],
      jobs: [],
    };
  },
  "waiting and pending": () => ({
    credits: [credit(90)],
    deliveries: [pullDelivery(90, at(5))],
    runs: [
      runRow("990", at(12), { rank: 1, status: "waiting", pulls: [90], created: at(10) }),
      runRow("991", at(12), { rank: 1, status: "pending", pulls: [90], created: at(10) }),
    ],
    jobs: [
      jobRow("9990", "990", at(13), {
        rank: 1,
        status: "waiting",
        conclusion: "",
        created: at(11),
      }),
      jobRow("9991", "991", at(13), {
        rank: 1,
        status: "pending",
        conclusion: "",
        created: at(11),
      }),
    ],
  }),
  "merged after the cut": () => ({
    credits: [credit(80)],
    deliveries: [pullDelivery(80, at(5))],
    runs: [
      runRow("959", at(30), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [80],
        created: at(20),
        started: at(21),
      }),
      runRow("960", at(70), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [80],
        created: at(10),
        started: at(11),
      }),
    ],
    jobs: [
      jobRow("9959", "959", at(31), { created: at(22), started: at(23), completed: at(24) }),
      jobRow("9960", "960", at(71), { created: at(12), started: at(13), completed: at(14) }),
    ],
  }),
  workflow: () => ({
    credits: [credit(5), credit(6), credit(8)],
    deliveries: [],
    runs: [
      runRow("700", at(10), { rank: 1, status: "queued", pulls: [5], created: at(9) }),
      runRow("700", at(12), {
        rank: 2,
        status: "in_progress",
        pulls: [5],
        created: at(9),
        started: at(11),
      }),
      runRow("700", at(14), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [5],
        created: at(9),
        started: at(11),
      }),
      runRow("701", at(20), { rank: 1, status: "queued", pulls: [5], created: at(19) }),
      runRow("702", at(30), {
        attempt: 2,
        rank: 3,
        status: "completed",
        conclusion: "failure",
        pulls: [6],
        created: at(1),
        started: at(25),
      }),
      runRow("703", at(31), { rank: 2, status: "in_progress", pulls: [6] }),
      runRow("704", at(40), {
        rank: 3,
        status: "completed",
        conclusion: "success",
        pulls: [8],
        created: at(38),
      }),
      runRow("704", at(45), { rank: 1, status: "requested", pulls: [8], created: at(38) }),
    ],
    jobs: [
      jobRow("9101", "700", at(13), { created: at(10), started: at(11), completed: at(12) }),
      jobRow("9102", "701", at(21), {
        rank: 1,
        status: "queued",
        conclusion: "",
        created: at(20),
      }),
    ],
  }),
  links: () => ({
    credits: [credit(6), credit(7)],
    deliveries: [
      checksDelivery(6, at(12), [["9002", "job 9002", "failure"]]),
      checksDelivery(7, at(13), [["9003", "job 9003", "success"]]),
      checksDelivery(6, at(14), [["9005", "job 9005", ""]]),
      checksDelivery(7, at(61), [["9004", "job 9004", "success"]]),
    ],
    runs: [
      runRow("800", at(10), { rank: 2, status: "in_progress", pulls: [6], created: at(9) }),
      runRow("801", at(10), { rank: 2, status: "in_progress", pulls: [] }),
      runRow("802", at(10), { rank: 2, status: "in_progress", pulls: [] }),
    ],
    jobs: [
      jobRow("9001", "800", at(11), { started: at(10), completed: at(10) }),
      jobRow("9002", "801", at(15), { conclusion: "failure", created: at(11), completed: at(11) }),
      jobRow("9003", "802", at(16), { completed: at(15) }),
      jobRow("9004", "802", at(17), { completed: at(16) }),
      jobRow("9003", "802", at(61), { rank: 1, status: "queued", conclusion: "" }),
    ],
  }),
  "same-observation window change": () => ({
    credits: [credit(73), credit(78), credit(79)],
    deliveries: [
      pullDelivery(73, at(30)),
      pullDelivery(78, at(115)),
      pullDelivery(79, at(115)),
      checksDelivery(73, at(10), [["90173", "only-check-73", "failure"]]),
      checksDelivery(78, at(10), [["90178", "only-check-78", "failure"]]),
    ],
    runs: [
      runRow("8123", at(5), { rank: 3, status: "completed", event: "merge_group", pulls: [] }),
    ],
    jobs: [
      jobRow("90173", "8123", at(119), {
        created: at(100),
        completed: at(105),
        conclusion: "failure",
      }),
      jobRow("90178", "8123", at(110), {
        created: at(95),
        completed: at(100),
        conclusion: "failure",
      }),
    ],
  }),
  queue: () => ({
    credits: [credit(50)],
    deliveries: [
      pullDelivery(50, at(-40), { action: "enqueued", head_sha: "h0" }),
      pullDelivery(50, at(-30), { action: "dequeued", reason: "CI_FAILURE", head_sha: "h0" }),
      pullDelivery(50, at(-20), { head_sha: "h1" }),
      pullDelivery(50, at(10), { action: "enqueued", head_sha: "h1" }),
      pullDelivery(50, at(20), {
        action: "auto_merge_disabled",
        reason: "Manually disabled by user",
        head_sha: "h2",
      }),
    ],
    runs: [],
    jobs: [],
  }),
  history,
  "new receipt": () =>
    changed((rows) => {
      rows.jobs.push(
        jobRow("7099", "113", at(122), {
          conclusion: "failure",
          created: at(121),
          completed: at(121),
        })
      );
      rows.deliveries.push(pullDelivery(14, at(123), { state: "closed" }));
    }),
  "fifteen new credits": () =>
    changed((rows) => {
      for (let number = 40; number < 55; number++) {
        rows.credits.push(credit(number));
        rows.deliveries.push(pullDelivery(number, at(110)));
      }
      rows.deliveries.push(reviewDelivery(21, "8121", at(108), "commented"));
    }),
  "sixty pull requests": () => ({
    credits: Array.from({ length: 60 }, (_, index) => credit(60 + index)),
    deliveries: Array.from({ length: 60 }, (_, index) => pullDelivery(60 + index, at(index))),
    runs: [],
    jobs: [],
  }),
  "every pull reviewed again": () =>
    changed((rows) => {
      for (const { number } of rows.credits)
        rows.deliveries.push(reviewDelivery(number, `${8000 + number}`, at(122), "commented"));
    }),
  "receipt lost to replica lag": () =>
    changed((rows) => {
      rows.deliveries.push(reviewDelivery(21, "6021", at(60), "approved", { written: at(61) }));
    }),
  "late job of a listed check": () =>
    changed((rows) => {
      rows.jobs.push(jobRow("7215", "215", at(122), { created: at(30), completed: at(31) }));
    }),
  "new checks delivery": () =>
    changed((rows) => {
      rows.deliveries.push(checksDelivery(16, at(122), [["7999", "job 7999", "failure"]]));
    }),
  "late receipt": () =>
    changed((rows) => {
      rows.deliveries.push(
        reviewDelivery(15, "6015", at(100), "changes_requested", { written: at(124) })
      );
    }),
  "first credit": () =>
    changed((rows) => {
      rows.credits.push(credit(30));
      rows.deliveries.push(pullDelivery(30, at(20)));
      rows.runs.push(
        runRow("130", at(21), { rank: 3, status: "completed", conclusion: "success", pulls: [30] })
      );
    }),
  "new run links two": () =>
    changed((rows) => {
      rows.runs.push(
        runRow("131", at(110), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [10, 11],
          written: at(124),
        })
      );
    }),
  "lost credit": () =>
    changed((rows) => {
      rows.credits = rows.credits.filter((row) => row.number !== 16);
    }),
  "census merge": () =>
    changed((rows) => {
      for (const row of rows.credits) if (row.number === 17) row.merged = at(124);
    }),
  "queue receipt": () =>
    changed((rows) => {
      rows.deliveries.push(
        pullDelivery(
          15,
          at(122),
          { action: "dequeued", reason: "MERGE_CONFLICT" },
          { updated: at(110) }
        )
      );
    }),
  "store merge": () =>
    changed((rows) => {
      rows.runs.push(
        runRow("132", at(121), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [18],
          created: at(99),
        })
      );
      merged(rows);
    }),
  "merge drops a link": () =>
    changed((rows) => {
      rows.runs.push(
        runRow("133", at(121), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [],
          created: at(99),
        })
      );
      merged(rows);
    }),
  "late write in the overlap": () =>
    changed((rows) => {
      rows.deliveries.push(reviewDelivery(20, "6020", at(118), "approved", { written: at(119) }));
    }),
  heads: headRuns,
  "head link": headHistory,
  "second head": () =>
    headChanged((rows) => {
      rows.deliveries.push(
        pullDelivery(
          41,
          at(-45),
          { action: "synchronize", head_sha: "h40" },
          { updated: at(-51), written: at(121) }
        )
      );
    }),
  "run linked by its head": () =>
    headChanged((rows) => {
      rows.runs.push(
        runRow("141", at(-30), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [],
          head: "h40",
          created: at(-35),
          started: at(-34),
          written: at(121),
        })
      );
    }),
  "quiet day": quietDay,
  "census merge on a quiet day": () =>
    quietChanged((rows) => {
      for (const row of rows.credits) if (row.number === 33) row.merged = at(-20);
    }),
  "run on a quiet day": () =>
    quietChanged((rows) => {
      rows.runs.push(
        runRow("834", at(-30), {
          rank: 3,
          status: "completed",
          conclusion: "success",
          pulls: [34],
          created: at(-35),
          started: at(-34),
          written: at(121),
        })
      );
    }),
  "checks delivery on a quiet day": () =>
    quietChanged((rows) => {
      rows.deliveries.push(
        checksDelivery(35, at(-30), [["7935", "job 7935", ""]], { written: at(121) })
      );
    }),
};

/**
 * The second cut and state of each incremental case; its first refresh reads the state `first`,
 * else `history`.
 */
export const incrementalCases: Record<string, { state: string; cut: TimeRange; first?: string }> = {
  "a new receipt on one pull request": { state: "new receipt", cut: next },
  "a checks delivery": { state: "new checks delivery", cut: next },
  "the job of a check listed long before arriving": {
    state: "late job of a listed check",
    cut: next,
  },
  "a receipt written since the last refresh with an earlier receipt time": {
    state: "late receipt",
    cut: next,
  },
  "a receipt written in the overlap before the last observation": {
    state: "late write in the overlap",
    cut: next,
  },
  "a pull request with earlier receipts gaining its first credit": {
    state: "first credit",
    cut: next,
  },
  "a new run linking two pull requests": { state: "new run links two", cut: next },
  "a pull request losing its credit": { state: "lost credit", cut: next },
  "a repository made private, with nothing else changing": {
    first: "second repository",
    state: "history",
    cut: next,
  },
  "a repository made public, with nothing else changing": {
    state: "second repository",
    cut: next,
  },
  "the census recording a merge": { state: "census merge", cut: next },
  "the window start moving past a pull request's receipts": {
    state: "history",
    cut: { from: at(45), to: at(126) },
  },
  "the window start moving past a pull request's workflow receipts only": {
    state: "history",
    cut: { from: at(34), to: at(126) },
  },
  "a queue receipt": { state: "queue receipt", cut: next },
  "the window start moving past a pull request's queue receipts": {
    state: "history",
    cut: { from: at(9), to: at(126) },
  },
  "the store merging workflow rows into each attempt's and job's newest": {
    state: "store merge",
    cut: next,
  },
  "a merge dropping an attempt's pull request link": { state: "merge drops a link", cut: next },
  "a second pull request's head record, written after the refresh that linked the attempt by its head":
    { first: "head link", state: "second head", cut: next },
  "a new attempt linked by a head recorded before it": {
    first: "head link",
    state: "run linked by its head",
    cut: next,
  },
  "a census merge of a pull request whose receipts are all a day older": {
    first: "quiet day",
    state: "census merge on a quiet day",
    cut: next,
  },
  "a new run, written late, linking a pull request whose receipts are all a day older": {
    first: "quiet day",
    state: "run on a quiet day",
    cut: next,
  },
  "a checks delivery, written late, on a pull request whose receipts are all a day older": {
    first: "quiet day",
    state: "checks delivery on a quiet day",
    cut: next,
  },
};

/** The incremental refresh of an incremental case, and a full refresh at its second cut. */
export function incrementalSteps(name: string) {
  const change = incrementalCases[name];
  assert(change, `No incremental case ${name}`);
  const { first = "history", ...step } = change;
  return {
    incremental: [{ state: first, cut: historyCut }, step],
    full: [step],
  };
}

/** The most pull requests one read lists in the sequences whose reads do not all fit one budget. */
export const fillPullsPerRead = 5;

/**
 * The batch sizes of the scenarios whose fill takes several history parts: a part reads 4 pull
 * requests and writes those of them whose rows, counted from the newest, stay within 12.
 */
export const fillSizes = { pullsPerRead: fillPullsPerRead, historyPulls: 4, historyUnits: 12 };

/** The steps of each scenario with a single sequence of publishes. */
export const storageSequences = {
  snapshots: [{ state: "snapshots", cut: oneRefresh }],
  census: [{ state: "census", cut: oneRefresh }],
  "merge edited later": [{ state: "merge edited later", cut: oneRefresh }],
  "merged after the cut": [{ state: "merged after the cut", cut: oneRefresh }],
  "waiting and pending": [{ state: "waiting and pending", cut: oneRefresh }],
  workflow: [{ state: "workflow", cut: oneRefresh }],
  links: [{ state: "links", cut: oneRefresh }],
  [eightReceiptStep.state]: [eightReceiptStep],
  "same-observation window change": [0, 20, 0].map((from) => ({
    state: "same-observation window change",
    cut: { from: at(from), to: at(180) },
  })),
  queue: [{ state: "queue", cut: oneRefresh }],
  heads: [{ state: "heads", cut: oneRefresh }],
  "a failed refresh": [
    { state: "history", cut: historyCut },
    { state: "new receipt", cut: { ...historyCut, to: at(140) }, pullsFails: true },
    { state: "new receipt", cut: { ...historyCut, to: at(160) } },
  ],
  "a change lost to replica lag": [
    { state: "history", cut: historyCut },
    { state: "receipt lost to replica lag", cut: { ...historyCut, to: at(140) } },
  ],
  "a fill in history parts": [{ state: "history", cut: historyCut, history: false }],
  "new credits beyond one budget": [
    { state: "history", cut: historyCut },
    {
      state: "fifteen new credits",
      cut: { ...historyCut, to: at(125) },
      readSeconds: 20,
      history: false,
    },
  ],
  "more changes than one budget": [
    { state: "history", cut: historyCut },
    {
      state: "every pull reviewed again",
      cut: { ...historyCut, to: at(125) },
      readSeconds: 20,
      history: false,
    },
    { state: "every pull reviewed again", cut: { ...historyCut, to: at(126) } },
  ],
} satisfies Record<string, Step[]>;

/** The last step of each full-refresh sequence alone, published into an empty read model. */
export function freshSteps(name: keyof typeof storageSequences): Step[] {
  const steps: Step[] = storageSequences[name];
  const last = steps.at(-1);
  assert(last);
  return [{ state: last.state, cut: last.cut }];
}
