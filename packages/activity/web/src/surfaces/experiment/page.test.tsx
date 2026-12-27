import { expect, test } from "bun:test";
import { createElement } from "react";
import { type Experiment, experimentSchema } from "../../../../server/surfaces/experiment/contract";
import { hours } from "../../../../shared/timeline";
import { registerDom } from "../../../test/dom";

// React DOM checks for a document when it loads, and `bun test` shares modules between files, so
// the page loads after the DOM.
const { render } = await registerDom("http://activity.test/experiment");
const { ExperimentPage } = await import("./index");

/** One reason per source, so the markup says which source an age line came from. */
const reasons = {
  sessions: "the sessions read did not finish",
  calls: "the calls read did not finish",
  merges: "the merges read did not finish",
  grades: "the grades read did not finish",
} as const;
type SourceName = keyof typeof reasons;
const sourceNames = Object.keys(reasons) as SourceName[];

const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };

function fixture({
  old = null,
  kindsUnknown = false,
}: {
  old?: SourceName | null;
  kindsUnknown?: boolean;
} = {}) {
  const sources = Object.fromEntries(
    sourceNames.map((name) => [
      name,
      { observedAt: ago(name === old ? 190 : 2), reason: reasons[name] },
    ])
  );
  return experimentSchema.parse({
    receipt: {
      scope: { kind: "experiments", ids: ["wren-one"] },
      window,
      label: "wren-one experiment",
      generation: "7",
      publishedAt: ago(2),
      dataThrough: ago(2),
      ageLimitSeconds: 600,
      coverage: [
        { source: "transcripts", host: "box-1", through: null, state: "complete", detail: null },
      ],
      refreshError: null,
    },
    graded: {
      repositories: [
        {
          repo: "theorem/vlx",
          before: null,
          grades: [
            {
              commit: "a1b2c3d4e5",
              pushedAt: "2026-12-22T10:00:00.000Z",
              gradedAt: "2026-12-22T11:00:00.000Z",
              functions: 120,
              proofs: 120,
              links: 118,
              points: 9,
            },
          ],
          added: {
            functions: 4,
            points: 1,
            from: "2026-12-20T00:00:00.000Z",
            through: "2026-12-22T10:00:00.000Z",
            coversWindow: true,
          },
        },
      ],
      functionsAdded: 4,
      pointsAdded: 1,
      coversWindow: true,
      reason: null,
    },
    delivered: {
      rule: "A merge adds a proof when it raises the number of proved functions.",
      repositories: ["theorem/vlx"],
      merges: 53,
      proofs: kindsUnknown ? null : 9,
      proofChanges: kindsUnknown ? null : 4,
      unknown: kindsUnknown ? 53 : 0,
      reason: kindsUnknown ? "the store holds no changed files of these merges" : null,
      days: [
        {
          day: "2026-12-21T00:00:00.000Z",
          merges: 5,
          proofs: kindsUnknown ? null : 2,
          proofChanges: kindsUnknown ? null : 1,
        },
      ],
      pulls: [
        {
          repo: "theorem/vlx",
          number: 41,
          title: "Prove wren_read",
          mergedAt: "2026-12-21T09:00:00.000Z",
          kind: kindsUnknown ? "unknown" : "proof",
          changedPaths: kindsUnknown ? null : ["Wren/Read/Proof.lean"],
        },
        {
          repo: "theorem/vlx",
          number: 42,
          title: "Reprove vlx_write after its spec changed",
          mergedAt: "2026-12-21T12:00:00.000Z",
          kind: kindsUnknown ? "unknown" : "proofChange",
          changedPaths: kindsUnknown ? null : ["Wren/Write/Proof.lean"],
        },
        {
          repo: "theorem/vlx",
          number: 43,
          title: "Bump the toolchain",
          mergedAt: "2026-12-21T15:00:00.000Z",
          kind: kindsUnknown ? "unknown" : "other",
          changedPaths: kindsUnknown ? null : ["flake.lock"],
        },
      ],
    },
    roles: [
      {
        role: "prover",
        sessions: 4,
        parts: {
          work: 7_200_000,
          waiting: 1_800_000,
          stalled: 0,
          interrupted: 0,
          outsideClassifier: 0,
          residualGap: 0,
          unknown: 0,
        },
        states: { model: 3_600_000, tool_work: 3_600_000 },
        top: [
          {
            host: "box-1",
            sessionId: "s-1",
            role: "prover",
            issueKey: "LINUX-1",
            title: "Prove wren_read",
            workMs: 3_600_000,
            parts: null,
            usd: 12.5,
            tools: [{ class: "bash", ms: 600_000 }],
          },
        ],
        usd: 48,
      },
    ],
    total: {
      sessions: 4,
      parts: {
        work: 7_200_000,
        waiting: 1_800_000,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
    },
    perProof: kindsUnknown ? { workMs: null, usd: null } : { workMs: 800_000, usd: 6 },
    tools: {
      from: "2026-12-20T00:00:00.000Z",
      through: "2026-12-27T00:00:00.000Z",
      classes: [{ class: "bash", ms: 600_000, calls: 120, byRole: { prover: 600_000 } }],
    },
    cost: { usd: 54, unpriced: 0, uncosted: 0 },
    others: {
      hosts: ["box-1"],
      sessions: 2,
      usd: 6,
      tools: [{ class: "bash", ms: 60_000 }],
    },
    sources,
    notes: ["The grades of this experiment are unknown: its grader did not run."],
  });
}

function text(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const shown = view.container.textContent ?? "";
  view.unmount();
  return shown;
}

const occurrences = (shown: string, part: string) => shown.split(part).length - 1;

/** What the page shows: each summary figure's value and full text by label, and the parts. */
function page(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const root = view.container;
  const figures = new Map(
    [...root.querySelectorAll("section[aria-label='Summary'] dt")].map((dt) => [
      dt.textContent ?? "",
      {
        value: dt.nextElementSibling?.textContent ?? "",
        text: dt.parentElement?.textContent ?? "",
      },
    ])
  );
  const merges = root.querySelector("[aria-labelledby='experiment-delivered']");
  const shown = {
    figures,
    dayCells: [...(merges?.querySelectorAll("tbody td") ?? [])].map((td) => td.textContent ?? ""),
    kindLabels: [...(merges?.querySelectorAll("ol li > span") ?? [])].map(
      (span) => span.textContent ?? ""
    ),
    mergesBeforeGrades:
      merges !== null &&
      Boolean(
        merges.compareDocumentPosition(
          root.querySelector("[aria-labelledby='experiment-graded']") as Node
        ) & Node.DOCUMENT_POSITION_FOLLOWING
      ),
  };
  view.unmount();
  return shown;
}

test("the summary shows the read's delivered proofs and the work and cost for each", () => {
  const experiment = fixture();
  const { figures } = page(experiment);
  expect(figures.get("Delivered proofs")?.value).toBe(String(experiment.delivered.proofs));
  expect(figures.get("Work per delivered proof")?.value).toBe(
    hours(experiment.perProof.workMs ?? Number.NaN)
  );
  expect(figures.get("Model cost")?.text).toContain(`$${experiment.perProof.usd}`);
});

test("merges with unknown kinds leave every count they feed unknown, never zero", () => {
  const known = fixture();
  const { figures, dayCells } = page(fixture({ kindsUnknown: true }));
  expect(figures.get("Delivered proofs")?.value).not.toMatch(/\d/);
  expect(figures.get("Work per delivered proof")?.value).not.toMatch(/\d/);
  expect(figures.get("Model cost")?.text).not.toContain(`$${known.perProof.usd}`);
  // The day and its merges stay numbers; its delivered proofs and proof changes do not.
  expect(dayCells.filter((cell) => /\d/.test(cell))).toHaveLength(2);
});

test("each kind of merge has its own label, beside the grades", () => {
  const known = page(fixture());
  const unknown = page(fixture({ kindsUnknown: true }));
  expect(new Set([...known.kindLabels, unknown.kindLabels[0]]).size).toBe(4);
  expect(known.mergesBeforeGrades).toBe(true);
});

test("fresh sources show no age", () => {
  expect(text(fixture())).not.toContain("min old");
});

test("an old source shows its age beside the numbers it feeds, and no other source does", () => {
  for (const name of sourceNames) {
    const shown = text(fixture({ old: name }));
    const mine = occurrences(shown, reasons[name]);
    expect(mine).toBeGreaterThan(0);
    // Every age line on the page names this source: no fresh source is shown as old.
    expect(occurrences(shown, "min old")).toBe(mine);
    for (const other of sourceNames.filter((source) => source !== name))
      expect(shown).not.toContain(reasons[other]);
  }
});
