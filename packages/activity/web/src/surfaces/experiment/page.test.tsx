import { expect, test } from "bun:test";
import { createElement } from "react";
import { type Experiment, experimentSchema } from "../../../../server/surfaces/experiment/contract";
import { registerDom } from "../../../test/dom";

const { render } = await registerDom("http://activity.test/experiment");
// React DOM checks for a document when it loads, so the page loads after the DOM.
const { ExperimentPage } = await import("./index");

const reasons = {
  sessions: "the sessions read did not finish",
  calls: "the calls read did not finish",
  merges: "the merges read did not finish",
  grades: "the grades read did not finish",
} as const;
type SourceName = keyof typeof reasons;
const sourceNames = Object.keys(reasons) as SourceName[];
const hour = 3_600_000;
const mergesNotRead = "the pull requests were never read";
const coverageDetail = "the classifier has not read some sessions of box-1";

const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
const window = { from: "2026-12-20T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };

const changeOf: Record<SourceName, (experiment: Experiment) => void> = {
  sessions(experiment) {
    experiment.total.sessions += 1;
    if (experiment.total.parts) experiment.total.parts.work += hour;
    for (const role of experiment.roles) {
      role.sessions += 1;
      if (role.parts) role.parts.work += hour;
      for (const session of role.top) session.workMs += hour;
    }
    if (experiment.perProof.workMs !== null) experiment.perProof.workMs += hour;
  },
  calls(experiment) {
    if (experiment.tools) {
      experiment.tools.from = "2026-12-21T00:00:00.000Z";
      for (const row of experiment.tools.classes) row.ms += hour;
    }
    if (experiment.cost?.usd != null) experiment.cost.usd += 100;
    for (const role of experiment.roles) {
      if (role.usd !== null) role.usd += 100;
      for (const session of role.top) if (session.usd !== null) session.usd += 100;
    }
    if (experiment.others) experiment.others.usd += 100;
    if (experiment.perProof.usd !== null) experiment.perProof.usd += 1;
  },
  merges(experiment) {
    const { delivered } = experiment;
    if (delivered.merges !== null) delivered.merges += 1;
    if (delivered.proofs !== null) delivered.proofs += 1;
    if (delivered.proofChanges !== null) delivered.proofChanges += 1;
    for (const day of delivered.days) day.merges += 1;
    for (const pull of delivered.pulls) pull.title = `${pull.title} again`;
    if (experiment.perProof.workMs !== null) experiment.perProof.workMs -= hour;
    if (experiment.perProof.usd !== null) experiment.perProof.usd += 2;
  },
  grades(experiment) {
    for (const repository of experiment.graded.repositories)
      for (const grade of repository.grades) grade.functions = (grade.functions ?? 0) + 1;
  },
};

function fixture({
  old = null,
  neverRead = null,
  changed = null,
  kindsUnknown = false,
  mergesUnknown = false,
  noRepository = false,
  noProofs = false,
  unmeasured = 0,
}: {
  old?: SourceName | null;
  neverRead?: SourceName | null;
  changed?: SourceName | null;
  kindsUnknown?: boolean;
  mergesUnknown?: boolean;
  noRepository?: boolean;
  noProofs?: boolean;
  unmeasured?: number;
} = {}) {
  const proofs = noProofs ? 0 : 9;
  const perProofKnown = !kindsUnknown && !mergesUnknown && !noProofs;
  const experiment: Experiment = {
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
        {
          source: "intervals",
          host: "box-1",
          through: null,
          state: "partial",
          detail: coverageDetail,
        },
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
    delivered: mergesUnknown
      ? {
          rule: "A merge adds a proof when it raises the number of proved functions.",
          repositories: noRepository ? [] : ["theorem/vlx"],
          merges: null,
          proofs: null,
          proofChanges: null,
          unknown: 0,
          reason: mergesNotRead,
          days: [],
          pulls: [],
        }
      : {
          rule: "A merge adds a proof when it raises the number of proved functions.",
          repositories: ["theorem/vlx"],
          merges: 53,
          proofs: kindsUnknown ? null : proofs,
          proofChanges: kindsUnknown ? null : 4,
          unknown: kindsUnknown ? 53 : 0,
          reason: kindsUnknown ? "the store holds no changed files of these merges" : null,
          days: [
            {
              day: "2026-12-21T00:00:00.000Z",
              merges: 5,
              proofs: kindsUnknown ? null : noProofs ? 0 : 2,
              proofChanges: kindsUnknown ? null : 1,
            },
          ],
          pulls: [
            {
              repo: "theorem/vlx",
              number: 41,
              title: "Prove wren_read",
              mergedAt: "2026-12-21T09:00:00.000Z",
              kind: kindsUnknown ? "unknown" : noProofs ? "other" : "proof",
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
          work: 22.5 * hour,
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
        unmeasured,
      },
    ],
    total: {
      sessions: 4,
      parts: {
        work: 22.5 * hour,
        waiting: 1_800_000,
        stalled: 0,
        interrupted: 0,
        outsideClassifier: 0,
        residualGap: 0,
        unknown: 0,
      },
      unmeasured,
    },
    perProof: perProofKnown ? { workMs: 2.5 * hour, usd: 6 } : { workMs: null, usd: null },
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
    sources: {
      sessions: { observedAt: ago(2), reason: reasons.sessions },
      calls: { observedAt: ago(2), reason: reasons.calls },
      merges: { observedAt: ago(2), reason: reasons.merges },
      grades: { observedAt: ago(2), reason: reasons.grades },
    },
    notes: ["The grades of this experiment are unknown: its grader did not run."],
  };
  if (old) experiment.sources[old].observedAt = ago(190);
  if (neverRead) experiment.sources[neverRead].observedAt = null;
  if (changed) changeOf[changed](experiment);
  return experimentSchema.parse(experiment);
}

function page(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const root = view.container;
  const figures = new Map(
    [...root.querySelectorAll("section[aria-label='Summary'] dt")].map((dt) => [
      dt.textContent ?? "",
      {
        value: dt.nextElementSibling?.textContent ?? "",
        text: dt.parentElement?.textContent ?? "",
        lines: [...(dt.parentElement?.querySelectorAll("dd") ?? [])].map(
          (dd) => dd.textContent ?? ""
        ),
      },
    ])
  );
  const merges = root.querySelector("[aria-labelledby='experiment-delivered']");
  const shown = {
    figures,
    mergesHeading: merges?.querySelector("h3")?.textContent ?? null,
    mergesText: merges?.textContent ?? null,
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

function linesOf(element: Element) {
  const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  const lines: string[] = [];
  while (walker.nextNode()) lines.push(walker.currentNode.textContent ?? "");
  return lines.join("\n");
}

function parts(experiment: Experiment) {
  const view = render(createElement(ExperimentPage, { experiment }));
  const root = view.container;
  const shown = new Map<string, string>();
  for (const figure of root.querySelectorAll("section[aria-label='Summary'] dl > div"))
    shown.set(`figure ${figure.querySelector("dt")?.textContent}`, linesOf(figure));
  for (const section of root.querySelectorAll("main > section")) {
    const name = section.querySelector("h3")?.textContent ?? section.getAttribute("aria-label");
    if (name !== "Summary") shown.set(`section ${name}`, linesOf(section));
  }
  view.unmount();
  return shown;
}

test("the summary shows the delivered proofs, and the work and cost for each, from the read", () => {
  const { figures } = page(fixture());
  expect(figures.get("Delivered proofs")?.value).toBe("9");
  expect(figures.get("Work per delivered proof")?.value).toContain("2.5");
  expect(figures.get("Cost per delivered proof")?.value).toBe("$6");
  expect(figures.get("Cost per delivered proof")?.text).toContain("20 Dec");
  expect(figures.get("Cost per delivered proof")?.text).toContain("27 Dec");
  expect(
    figures.get("Model cost")?.lines.flatMap((line) => line.match(/\$[\d,.]+/g) ?? [])
  ).toEqual(["$54"]);
});

test("merges with unknown kinds leave every count they feed unknown, never zero", () => {
  const { figures, dayCells } = page(fixture({ kindsUnknown: true }));
  expect(figures.get("Delivered proofs")?.value).not.toMatch(/\d/);
  expect(figures.get("Work per delivered proof")?.value).not.toMatch(/\d/);
  expect(figures.get("Cost per delivered proof")?.text).not.toContain("$");
  expect(dayCells.filter((cell) => /\d/.test(cell))).toHaveLength(2);
});

test("merges not read for the whole window show no count, and the Merges panel says why", () => {
  for (const noRepository of [false, true]) {
    const { figures, mergesText } = page(fixture({ mergesUnknown: true, noRepository }));
    expect(figures.get("Delivered proofs")?.text).not.toMatch(/\d/);
    expect(figures.get("Work per delivered proof")?.value).not.toMatch(/\d/);
    expect(figures.get("Cost per delivered proof")?.text).not.toContain("$");
    expect(mergesText).toContain(mergesNotRead);
    expect(mergesText).not.toMatch(/\d/);
  }
});

test("the delivered proofs point to the panel that says why they are unknown", () => {
  for (const options of [{ kindsUnknown: true }, { mergesUnknown: true }]) {
    const { figures, mergesHeading } = page(fixture(options));
    expect(mergesHeading).not.toBeNull();
    expect(figures.get("Delivered proofs")?.text).toContain(mergesHeading ?? "");
  }
});

test("with no delivered proof, the work and cost for each are not called unknown", () => {
  const none = page(fixture({ noProofs: true })).figures;
  const unknown = page(fixture({ kindsUnknown: true })).figures;
  expect(none.get("Delivered proofs")?.value).toBe("0");
  for (const label of ["Work per delivered proof", "Cost per delivered proof"]) {
    expect(none.get(label)?.value).not.toMatch(/\d/);
    expect(none.get(label)?.value).not.toBe(unknown.get(label)?.value);
  }
});

test("each kind of merge has its own label, beside the grades", () => {
  const known = page(fixture());
  const unknown = page(fixture({ kindsUnknown: true }));
  expect(new Set([...known.kindLabels, unknown.kindLabels[0]]).size).toBe(4);
  expect(known.mergesBeforeGrades).toBe(true);
});

test("fresh sources show no age", () => {
  const shown = [...parts(fixture()).values()].join("\n");
  for (const name of sourceNames) expect(shown).not.toContain(reasons[name]);
});

test("an old or unread source shows beside exactly the parts whose numbers it feeds", () => {
  const base = parts(fixture());
  for (const name of sourceNames) {
    const changed = parts(fixture({ changed: name }));
    const feeds = [...base]
      .filter(([part, text]) => changed.get(part) !== text)
      .map(([part]) => part)
      .sort();
    expect(feeds.length).toBeGreaterThan(0);
    for (const state of [{ old: name }, { neverRead: name }]) {
      const shown = parts(fixture(state));
      const aged = [...shown]
        .filter(([, text]) => text.includes(reasons[name]))
        .map(([part]) => part)
        .sort();
      expect({ source: name, ...state, parts: aged }).toEqual({
        source: name,
        ...state,
        parts: feeds,
      });
      const all = [...shown.values()].join("\n");
      for (const other of sourceNames.filter((source) => source !== name))
        expect(all).not.toContain(reasons[other]);
    }
  }
});

test("sessions whose work is not measured are counted beside the numbers their work feeds", () => {
  const base = parts(fixture());
  const sessionsChanged = parts(fixture({ changed: "sessions" }));
  const sessionsFeed = [...base]
    .filter(([part, text]) => sessionsChanged.get(part) !== text)
    .map(([part]) => part)
    .sort();
  const shown = parts(fixture({ unmeasured: 7 }));
  const named = [...shown]
    .filter(([part, text]) => base.get(part) !== text)
    .map(([part]) => part)
    .sort();
  expect(named).toEqual(sessionsFeed);
  for (const part of named) expect(shown.get(part)).toMatch(/\b7\b/);
  expect(page(fixture()).figures.get("Agent work")?.lines).toHaveLength(2);
});

test("the page shows the coverage of the read", () => {
  const view = render(createElement(ExperimentPage, { experiment: fixture() }));
  const shown = view.container.textContent ?? "";
  view.unmount();
  expect(shown).toContain(coverageDetail);
});
