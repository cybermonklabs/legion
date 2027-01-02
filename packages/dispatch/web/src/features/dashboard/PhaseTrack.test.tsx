import { expect, test } from "bun:test";
import type { HandoffSummary, LegionIssueResponse } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, PHASE_WORDS } from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { buildIssuePath } from "../refs/page-routes";
import handoffsBody from "./fixtures/handoffs.json";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";
import done from "./fixtures/legion-issue/done.json";
import planning from "./fixtures/legion-issue/planning.json";
import unrecorded from "./fixtures/legion-issue/unrecorded.json";
import { PhaseTrack } from "./PhaseTrack";
import { TRACK_STEPS, type TrackStep } from "./phase-track";

const HANDOFFS: readonly HandoffSummary[] = handoffsBody;
const PLANNING: LegionIssueResponse = planning;

function capturedKey(): string {
  const keys = new Set(HANDOFFS.map((handoff) => handoff.issue_key));
  const [key] = keys;
  if (keys.size !== 1 || key === undefined) {
    throw new Error("the captured handoffs are not of one issue");
  }
  return key;
}

const KEY = capturedKey();

const COUNTS: Readonly<Record<TrackStep, string | null>> = {
  accepting: null,
  admitted: null,
  implementing: "implement",
  merging: null,
  planning: "plan",
  retro: null,
  reviewing: "review",
  testing: "test",
};

function roundsOf(
  handoffs: readonly HandoffSummary[],
  phase: string
): { count: number; newest: HandoffSummary | undefined } {
  const rows = handoffs.filter((handoff) => handoff.phase === phase);
  const newest = rows.reduce<HandoffSummary | undefined>(
    (highest, row) => (highest === undefined || row.version > highest.version ? row : highest),
    undefined
  );
  return { count: rows.length, newest };
}

function drawTrack(legion: LegionIssueResponse, handoffs: readonly HandoffSummary[] | undefined) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <PhaseTrack handoffs={handoffs} issueKey={KEY} legion={legion} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
}

function phaseRegion(): HTMLElement {
  return screen.getByRole("region", { name: DASHBOARD_WORDS.parts.phase });
}

function drawnSteps(): HTMLElement[] {
  const steps = within(phaseRegion()).getAllByRole("listitem");
  expect(steps).toHaveLength(TRACK_STEPS.length);
  return steps;
}

function newestOf(
  handoffs: readonly HandoffSummary[],
  phase: string
): { count: number; href: string } {
  const { count, newest } = roundsOf(handoffs, phase);
  if (newest === undefined) throw new Error(`the list holds no handoff of ${phase}`);
  return { count, href: buildIssuePath({ handoffId: newest.id, key: KEY, kind: "handoff" }) };
}

function expectTrack(handoffs: readonly HandoffSummary[], linked: readonly TrackStep[]): void {
  const drawn = drawnSteps();
  for (const [place, step] of TRACK_STEPS.entries()) {
    if (!Object.hasOwn(COUNTS, step)) throw new Error(`the test names no phase for ${step}`);
    const item = drawn[place];
    if (item === undefined) throw new Error(`the track draws no step ${step}`);
    const word = PHASE_WORDS.steps[step];
    const links = within(item).queryAllByRole("link");
    expect({ buttons: within(item).queryAllByRole("button").length, step }).toEqual({
      buttons: 0,
      step,
    });
    if (!linked.includes(step)) {
      expect({
        anchors: item.querySelectorAll("a").length,
        links: links.length,
        step,
        text: item.textContent,
      }).toEqual({ anchors: 0, links: 0, step, text: word });
      continue;
    }
    const phase = COUNTS[step];
    if (phase === null) throw new Error(`${step} counts no phase, so no case makes it a link`);
    const { count, href } = newestOf(handoffs, phase);
    expect({
      hrefs: links.map((link) => link.getAttribute("href")),
      step,
      text: item.textContent,
    }).toEqual({ hrefs: [href], step, text: `${word} ${count}` });
  }
}

test("P1: each step is a link exactly where it counts a handoff, to its phase's newest", () => {
  const review = HANDOFFS.find((handoff) => handoff.id === "aab45e67-5596-4da8-af57-59e41e262cb7");
  expect(review?.phase).toBe("review");
  expect(review?.version).toBe(4);
  expect(roundsOf(HANDOFFS, "review").newest).toBe(review);

  const whole = drawTrack(PLANNING, HANDOFFS);
  try {
    expectTrack(HANDOFFS, ["planning", "implementing", "testing", "reviewing"]);
    expect(
      within(phaseRegion())
        .getByRole("link", { name: `${PHASE_WORDS.steps.reviewing} 2` })
        .getAttribute("href")
    ).toBe(buildIssuePath({ handoffId: review?.id ?? "", key: KEY, kind: "handoff" }));
  } finally {
    whole.unmount();
  }

  const noReview = HANDOFFS.filter((handoff) => handoff.phase !== "review");
  const withoutReview = drawTrack(PLANNING, noReview);
  try {
    expectTrack(noReview, ["planning", "implementing", "testing"]);
  } finally {
    withoutReview.unmount();
  }
});

test("P2: a linked step keeps its marks, reads its word and count as its name, and carries no help", () => {
  const view = drawTrack(PLANNING, HANDOFFS);
  try {
    const linked = (["planning", "implementing", "testing", "reviewing"] as const).map((step) => {
      const phase = COUNTS[step];
      if (phase === null) throw new Error(`${step} counts no phase`);
      return { count: roundsOf(HANDOFFS, phase).count, step, word: PHASE_WORDS.steps[step] };
    });
    for (const { count, step, word } of linked) {
      const link = within(phaseRegion()).getByRole("link", { name: `${word} ${count}` });
      const item = link.closest("li");
      const counts = link.querySelectorAll(`[${AUTHOR_TEXT_ATTRIBUTE}]`);
      const ownText = [...counts]
        .reduce(
          (words, { textContent }) => words.replace(textContent ?? "", ""),
          link.textContent ?? ""
        )
        .trim();
      const helped = [link, ...link.querySelectorAll("*")].filter((element) =>
        element.matches("[title], [aria-label], [aria-describedby]")
      );
      expect({
        chromeOnItem: item?.hasAttribute(PAGE_CHROME_ATTRIBUTE),
        chromeOnLink: link.hasAttribute(PAGE_CHROME_ATTRIBUTE),
        counts: [...counts].map((element) => element.textContent),
        helped: helped.length,
        linkCurrent: link.getAttribute("aria-current"),
        ownText,
        step,
      }).toEqual({
        chromeOnItem: false,
        chromeOnLink: true,
        counts: [String(count)],
        helped: 0,
        linkCurrent: null,
        ownText: word,
        step,
      });
    }
    const current = [...phaseRegion().querySelectorAll("[aria-current]")];
    expect(
      current.map((element) => [element.tagName, element.getAttribute("aria-current")])
    ).toEqual([["LI", "step"]]);
    expect(
      current[0]?.contains(
        within(phaseRegion()).getByRole("link", { name: `${PHASE_WORDS.steps.planning} 2` })
      )
    ).toBe(true);
  } finally {
    view.unmount();
  }
});

test("P4: in planning with no handoffs read yet, or none, the eight steps draw no count, no link and no button", () => {
  for (const handoffs of [undefined, []]) {
    const view = drawTrack(PLANNING, handoffs);
    try {
      expectTrack(handoffs ?? [], []);
      expect(phaseRegion().querySelector('[aria-current="step"]')?.textContent).toBe(
        PHASE_WORDS.steps.planning
      );
    } finally {
      view.unmount();
    }
  }
});

test("P5: an issue Legion does not run, or one in done or unrecorded, draws no track", () => {
  const notRun: readonly LegionIssueResponse[] = [configuredFalse, done, unrecorded];
  expect(notRun.map((legion) => [legion.configured, legion.state?.phase ?? null])).toEqual([
    [false, null],
    [true, "done"],
    [true, "unrecorded"],
  ]);
  for (const legion of notRun) {
    const view = drawTrack(legion, HANDOFFS);
    try {
      expect(screen.queryByRole("region", { name: DASHBOARD_WORDS.parts.phase })).toBeNull();
      expect(view.container.querySelector("section, li, a, button")).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

function readAgainTrack() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const draw = (handoffs: readonly HandoffSummary[] | undefined) => (
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <PhaseTrack handoffs={handoffs} issueKey={KEY} legion={PLANNING} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  const view = render(draw(HANDOFFS));
  return {
    heading: () =>
      within(phaseRegion()).getByRole("heading", { name: DASHBOARD_WORDS.parts.phase }),
    implementing: () =>
      within(phaseRegion()).getByRole("link", {
        name: `${PHASE_WORDS.steps.implementing} ${roundsOf(HANDOFFS, "implement").count}`,
      }),
    redraw: (handoffs: readonly HandoffSummary[] | undefined) => view.rerender(draw(handoffs)),
    unmount: () => view.unmount(),
  };
}

test("P6: while the handoffs are read again, a focused step hands the focus to the track's heading, draws no count, and takes the focus back once its count is read again", () => {
  const track = readAgainTrack();
  try {
    act(() => track.implementing().focus());

    track.redraw(undefined);
    expect(within(phaseRegion()).queryAllByRole("link")).toEqual([]);
    expect(document.activeElement).toBe(track.heading());

    track.redraw(HANDOFFS);
    expect(document.activeElement).toBe(track.implementing());
  } finally {
    track.unmount();
  }
});

test("P7: while the handoffs are read again, a reader who leaves the track's heading and comes back to it keeps the focus there once the counts are read again", () => {
  const track = readAgainTrack();
  try {
    act(() => track.implementing().focus());
    track.redraw(undefined);
    expect(document.activeElement).toBe(track.heading());

    act(() => track.heading().blur());
    act(() => track.heading().focus());
    track.redraw(HANDOFFS);
    expect(document.activeElement).toBe(track.heading());
  } finally {
    track.unmount();
  }
});
