import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { themeTokenDeclarations } from "../../theme/built-css-tokens";
import { legionPhaseFill } from "../../theme/classes";
import { WORK_PHASES } from "./issues-legion";
import { PhaseHoursCell, type PhaseHoursMode, PhaseHoursModeControl } from "./issues-phase-hours";

/** The Design's colour for each phase, in the board's order with Other last: one in both
 *  schemes, but Waiting on a person's, black on a light page and white on a dark one. Retro's
 *  `#666666` is from the spec's correction
 *  (dispatch://INFRA-3221/comment/57ac6e4d-c2d8-4e1d-a082-f26b0dc34ae7), and Deployment step's,
 *  Waiting on children's and Verifying's are the green, the wine and the olive of Paul Tol's
 *  muted palette, Verifying's from the architect's decision
 *  (dispatch://INFRA-3221/comment/1139ea3d-10f2-4f5e-95f3-4e16046c91fc). */
const DESIGN_COLOURS: Readonly<Record<string, readonly [light: string, dark?: string]>> = {
  design: ["#e69f00"],
  planning: ["#56b4e9"],
  implementing: ["#009e73"],
  testing: ["#f0e442"],
  reviewing: ["#0072b2"],
  step: ["#117733"],
  accepting: ["#d55e00"],
  retro: ["#666666"],
  merging: ["#cc79a7"],
  verifying: ["#999933"],
  awaiting_children: ["#882255"],
  awaiting_person: ["#000000", "#ffffff"],
  held: ["#999999"],
  other: ["#d9d9d9"],
};

/** The class that fills each phase: its token of `styles.css`, `--color-phase-<phase>`, whose
 *  value in each scheme is the phase's colour. */
const FILL: Readonly<Record<string, string>> = Object.fromEntries(
  Object.keys(DESIGN_COLOURS).map((phase) => [phase, `bg-phase-${phase.replaceAll("_", "-")}`])
);

/** Each `--color-*` token `styles.css` declares, on a light page and on a dark one. */
const TOKENS = themeTokenDeclarations(
  readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
);

/** The values `styles.css` gives the token of each phase's fill, on a dark page or a light one. */
function declaredFills(dark: boolean): Record<string, string[]> {
  return Object.fromEntries(
    Object.keys(DESIGN_COLOURS).map((phase) => [
      phase,
      TOKENS.filter(
        ({ block, property }) =>
          property === `--color-${FILL[phase]?.slice("bg-".length)}` &&
          (block === "dark :root") === dark
      ).map(({ value }) => value),
    ])
  );
}

/** Hours in every part `hours_by_phase` can hold, given out of the board's order: 32 in all. */
const EVERY_PART: Record<string, number> = {
  other: 1,
  held: 1,
  awaiting_children: 2,
  reviewing: 3,
  retro: 1,
  design: 2,
  verifying: 2,
  awaiting_person: 3,
  implementing: 8,
  step: 3,
  planning: 2,
  merging: 1,
  testing: 2,
  accepting: 1,
};

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function draw(tree: ReactNode) {
  const view = render(<div data-testid="cell">{tree}</div>);
  restores.push(() => view.unmount());
  return view;
}

function cell(hours: Record<string, number> | null, mode: PhaseHoursMode = "share", pageMax = 0) {
  return draw(<PhaseHoursCell facts={{ hours_by_phase: hours }} mode={mode} pageMax={pageMax} />);
}

const segments = () =>
  [...document.querySelectorAll<HTMLElement>("[data-phase-segment]")].map((segment) => ({
    className: segment.className,
    phase: segment.dataset.phaseSegment,
  }));

test("each phase has the Design's fixed colour in the board's order with Other last, no two the same, and Queue has none", () => {
  expect([...WORK_PHASES]).toEqual(Object.keys(DESIGN_COLOURS));
  expect(Object.keys(legionPhaseFill)).toEqual([...WORK_PHASES]);
  const fills: Readonly<Record<string, string>> = legionPhaseFill;
  expect({ ...fills }).toEqual(FILL);
  // Each fill's token is the Design's colour on a light page, and on a dark one only where it
  // differs there.
  expect(declaredFills(false)).toEqual(
    Object.fromEntries(Object.entries(DESIGN_COLOURS).map(([phase, [light]]) => [phase, [light]]))
  );
  expect(declaredFills(true)).toEqual(
    Object.fromEntries(
      Object.entries(DESIGN_COLOURS).map(([phase, [, dark]]) => [
        phase,
        dark === undefined ? [] : [dark],
      ])
    )
  );
  // Retro is one gray in both schemes, apart from Held's and Other's.
  expect(legionPhaseFill.retro).toBe("bg-phase-retro");
  expect(declaredFills(false).retro).toEqual(["#666666"]);
  expect(declaredFills(true).retro).toEqual([]);
  expect(new Set(Object.values(legionPhaseFill)).size).toBe(WORK_PHASES.length);
  expect(new Set(Object.values(declaredFills(false)).flat()).size).toBe(WORK_PHASES.length);
  expect(Object.keys(legionPhaseFill)).not.toContain("queue");
});

test("Share draws each phase with hours in its colour, in the board's order and Other last, across the whole cell", () => {
  cell(EVERY_PART);
  expect(segments()).toEqual(WORK_PHASES.map((phase) => ({ className: FILL[phase], phase })));
  // Waiting on a person is black on a light page and white on a dark one.
  const waiting = document.querySelector('[data-phase-segment="awaiting_person"]');
  expect(waiting).toHaveClass("bg-phase-awaiting-person");
  expect(declaredFills(false).awaiting_person).toEqual(["#000000"]);
  expect(declaredFills(true).awaiting_person).toEqual(["#ffffff"]);
  // Each segment's part of the bar is its share of the row's total.
  const implementing = document.querySelector<HTMLElement>('[data-phase-segment="implementing"]');
  expect(implementing?.style.flexGrow).toBe(String(8 / 32));
  // The bar runs across the whole cell.
  const bar = document.querySelector<HTMLElement>("[data-phase-hours-bar]");
  expect(bar?.style.width).toBe("100%");
  // Share writes no total.
  expect(screen.getByTestId("cell").textContent).toBe("");
});

test("Queue draws no segment: hours under a key this build does not draw count as Other's", () => {
  cell({ implementing: 2, queue: 3, other: 1 });
  expect(segments().map(({ phase }) => phase)).toEqual(["implementing", "other"]);
  const other = document.querySelector<HTMLElement>('[data-phase-segment="other"]');
  expect(Number(other?.style.flexGrow)).toBeCloseTo(4 / 6, 5);
});

test("hours under a phase a newer server adds have no colour and no line of their own: they are Other's", async () => {
  const user = userEvent.setup();
  cell({ implementing: 2, x_phase: 2 });
  expect(segments()).toEqual([
    { className: FILL.implementing, phase: "implementing" },
    { className: FILL.other, phase: "other" },
  ]);
  await user.hover(screen.getByRole("button", { name: "Time per phase, 4.0 h" }));
  const lines = [
    ...screen.getByRole("tooltip").querySelectorAll<HTMLElement>("[data-phase-hours-line]"),
  ];
  expect(
    lines.map((line) => [
      line.dataset.phaseHoursLine,
      ...[...line.children].slice(1).map((part) => part.textContent),
    ])
  ).toEqual([
    ["implementing", "Implementing", "2.0 h", "50%"],
    ["other", "Other", "2.0 h", "50%"],
  ]);
});

test("Hours draws the bar against the page's longest total and writes the total in hours", () => {
  cell({ implementing: 4, reviewing: 1 }, "hours", 20);
  expect(document.querySelector<HTMLElement>("[data-phase-hours-bar]")?.style.width).toBe("25%");
  expect(screen.getByTestId("cell").textContent).toBe("5.0 h");
  for (const restore of restores.splice(0)) restore();
  cell({ implementing: 12, reviewing: 8 }, "hours", 20);
  expect(document.querySelector<HTMLElement>("[data-phase-hours-bar]")?.style.width).toBe("100%");
  expect(screen.getByTestId("cell").textContent).toBe("20 h");
});

test("an issue whose facts hold no hours draws an empty cell", () => {
  cell(null);
  expect(screen.getByTestId("cell")).toBeEmptyDOMElement();
  for (const restore of restores.splice(0)) restore();
  cell({ implementing: 0 });
  expect(screen.getByTestId("cell")).toBeEmptyDOMElement();
});

test("a row with Retro hours draws its Retro segment and its tooltip line between Accepting and Merging", async () => {
  const user = userEvent.setup();
  cell({ merging: 1, other: 1, retro: 2, accepting: 1 });
  expect(segments()).toEqual([
    { className: "bg-phase-accepting", phase: "accepting" },
    { className: "bg-phase-retro", phase: "retro" },
    { className: "bg-phase-merging", phase: "merging" },
    { className: "bg-phase-other", phase: "other" },
  ]);
  await user.hover(screen.getByRole("button", { name: "Time per phase, 5.0 h" }));
  const lines = [
    ...screen.getByRole("tooltip").querySelectorAll<HTMLElement>("[data-phase-hours-line]"),
  ];
  expect(lines.map((line) => [...line.children].slice(1).map((part) => part.textContent))).toEqual([
    ["Accepting", "1.0 h", "20%"],
    ["Retro", "2.0 h", "40%"],
    ["Merging", "1.0 h", "20%"],
    ["Other", "1.0 h", "20%"],
  ]);
  const retro = lines.find((line) => line.dataset.phaseHoursLine === "retro");
  expect(retro?.querySelector("[data-phase-swatch]")).toHaveClass("bg-phase-retro");
});

test("a row with Deployment step and Waiting on children hours draws their segments and tooltip lines in the board's order, in their own colours", async () => {
  const user = userEvent.setup();
  cell({ awaiting_children: 2, merging: 1, step: 1, reviewing: 1 });
  expect(segments()).toEqual([
    { className: "bg-phase-reviewing", phase: "reviewing" },
    { className: "bg-phase-step", phase: "step" },
    { className: "bg-phase-merging", phase: "merging" },
    { className: "bg-phase-awaiting-children", phase: "awaiting_children" },
  ]);
  await user.hover(screen.getByRole("button", { name: "Time per phase, 5.0 h" }));
  const lines = [
    ...screen.getByRole("tooltip").querySelectorAll<HTMLElement>("[data-phase-hours-line]"),
  ];
  expect(lines.map((line) => [...line.children].slice(1).map((part) => part.textContent))).toEqual([
    ["Reviewing", "1.0 h", "20%"],
    ["Deployment step", "1.0 h", "20%"],
    ["Merging", "1.0 h", "20%"],
    ["Waiting on children", "2.0 h", "40%"],
  ]);
  for (const [phase, fill] of [
    ["step", "bg-phase-step"],
    ["awaiting_children", "bg-phase-awaiting-children"],
  ] as const)
    expect(
      lines
        .find((line) => line.dataset.phaseHoursLine === phase)
        ?.querySelector("[data-phase-swatch]")
    ).toHaveClass(fill);
});

// The architect's decision (dispatch://INFRA-3221/comment/1139ea3d-10f2-4f5e-95f3-4e16046c91fc):
// the hours a merged issue waits in Verifying for its checks are Verifying's, not Other's, as
// `metrics/breakdown_test.go` holds them under `verifying`.
test("a row with Verifying hours draws its own olive segment and tooltip line between Merging and Waiting on children", async () => {
  const user = userEvent.setup();
  cell({ awaiting_children: 1, verifying: 3, other: 0.5, merging: 0.5 });
  expect(segments()).toEqual([
    { className: "bg-phase-merging", phase: "merging" },
    { className: "bg-phase-verifying", phase: "verifying" },
    { className: "bg-phase-awaiting-children", phase: "awaiting_children" },
    { className: "bg-phase-other", phase: "other" },
  ]);
  await user.hover(screen.getByRole("button", { name: "Time per phase, 5.0 h" }));
  const lines = [
    ...screen.getByRole("tooltip").querySelectorAll<HTMLElement>("[data-phase-hours-line]"),
  ];
  expect(
    lines.map((line) => [
      line.dataset.phaseHoursLine,
      ...[...line.children].slice(1).map((part) => part.textContent),
    ])
  ).toEqual([
    ["merging", "Merging", "0.5 h", "10%"],
    ["verifying", "Verifying", "3.0 h", "60%"],
    ["awaiting_children", "Waiting on children", "1.0 h", "20%"],
    ["other", "Other", "0.5 h", "10%"],
  ]);
  const verifying = lines.find((line) => line.dataset.phaseHoursLine === "verifying");
  expect(verifying?.querySelector("[data-phase-swatch]")).toHaveClass("bg-phase-verifying");
});

test("the cell is a Tab stop whose tooltip has one line per phase with hours: its swatch, name, hours and share", async () => {
  const user = userEvent.setup();
  cell({ held: 1, implementing: 6, design: 2, other: 1 });
  const button = screen.getByRole("button", { name: "Time per phase, 10 h" });
  await user.hover(button);
  const tip = screen.getByRole("tooltip");
  const lines = [...tip.querySelectorAll<HTMLElement>("[data-phase-hours-line]")];
  expect(lines.map((line) => line.dataset.phaseHoursLine)).toEqual([
    "design",
    "implementing",
    "held",
    "other",
  ]);
  expect(lines.map((line) => [...line.children].slice(1).map((part) => part.textContent))).toEqual([
    ["Design", "2.0 h", "20%"],
    ["Implementing", "6.0 h", "60%"],
    ["Held", "1.0 h", "10%"],
    ["Other", "1.0 h", "10%"],
  ]);
  // Each swatch in its segment's colour.
  for (const line of lines)
    expect(line.querySelector("[data-phase-swatch]")?.className).toContain(
      FILL[line.dataset.phaseHoursLine ?? ""] ?? "-"
    );
  await user.unhover(button);
  expect(screen.queryByRole("tooltip")).toBeNull();

  // The keyboard reaches the cell, and its focus opens the same tooltip; Escape closes it.
  await user.tab();
  expect(button).toHaveFocus();
  expect(within(screen.getByRole("tooltip")).getByText("Implementing")).toBeDefined();
  await user.keyboard("{Escape}");
  expect(screen.queryByRole("tooltip")).toBeNull();
  expect(button).toHaveFocus();

  // A tap, where there is no hover, opens it too.
  await user.click(button);
  expect(screen.getByRole("tooltip")).toBeDefined();
  // No part of the cell, nor its tooltip, carries a native title.
  expect(document.querySelectorAll("[title]")).toHaveLength(0);
});

test("the header's control offers Share and Hours and says which is on", async () => {
  const user = userEvent.setup();
  const picked: PhaseHoursMode[] = [];
  draw(<PhaseHoursModeControl mode="share" onChange={(mode) => picked.push(mode)} />);
  const group = screen.getByRole("group", { name: "Time per phase as" });
  expect(within(group).getByRole("button", { name: "Share" })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  expect(within(group).getByRole("button", { name: "Hours" })).toHaveAttribute(
    "aria-pressed",
    "false"
  );
  await user.click(within(group).getByRole("button", { name: "Hours" }));
  expect(picked).toEqual(["hours"]);
});
