import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import type { HandoffSummary, LegionIssueResponse } from "../../api/types";
import * as theme from "../../theme/classes";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "../issue-page/page-structure";
import { DASHBOARD_WORDS, PHASE_WORDS } from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { buildIssuePath } from "../refs/routes";
import handoffsBody from "./fixtures/handoffs.json";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";
import done from "./fixtures/legion-issue/done.json";
import planning from "./fixtures/legion-issue/planning.json";
import unrecorded from "./fixtures/legion-issue/unrecorded.json";
import { PhaseTrack } from "./PhaseTrack";
import { TRACK_STEPS, type TrackStep } from "./phase-track";

// The track's links (the plan's rows P1 to P5, and the state table's S2 to S4): each counted step
// that has a round is a link to its phase's newest handoff, and every other step is its word
// alone. Ten rows of a handoffs list production answered (`fixtures/README.md`): both `plan`
// rows, three `implement`, three `test` and two `review`; and the Legion states the server
// answered for an issue in planning, one Legion does not run, and one in `done` and `unrecorded`.

const HANDOFFS: readonly HandoffSummary[] = handoffsBody;
const PLANNING: LegionIssueResponse = planning;

/** The key of the issue the captured list is of, which each of its rows names. */
function capturedKey(): string {
  const keys = new Set(HANDOFFS.map((handoff) => handoff.issue_key));
  const [key] = keys;
  if (keys.size !== 1 || key === undefined) {
    throw new Error("the captured handoffs are not of one issue");
  }
  return key;
}

const KEY = capturedKey();

/** The handoff phase each step of the track counts (`round-counts.ts`), and null for each step
 *  that counts none. Every step is named, so a step the track gains fails P1 until it is. */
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

/** The rows of `phase` that `handoffs` holds: how many, and the one of the highest version. */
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

/** The track `legion` and `handoffs` draw, under a router and the page's providers, as
 *  Dashboard draws it. */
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

/** The region "Phase" the track draws. */
function phaseRegion(): HTMLElement {
  return screen.getByRole("region", { name: DASHBOARD_WORDS.parts.phase });
}

/** The steps of the track as drawn, one `<li>` each, in `TRACK_STEPS`' order. */
function drawnSteps(): HTMLElement[] {
  const steps = within(phaseRegion()).getAllByRole("listitem");
  expect(steps).toHaveLength(TRACK_STEPS.length);
  return steps;
}

/** The address of the newest handoff of `phase` in `handoffs`, built as every link to a handoff
 *  is, and the count of its rounds. */
function newestOf(
  handoffs: readonly HandoffSummary[],
  phase: string
): { count: number; href: string } {
  const { count, newest } = roundsOf(handoffs, phase);
  if (newest === undefined) throw new Error(`the list holds no handoff of ${phase}`);
  return { count, href: buildIssuePath({ handoffId: newest.id, key: KEY, kind: "handoff" }) };
}

/**
 * Walks the track `handoffs` drew, step by step in `TRACK_STEPS`' order: each step `linked`
 * names holds one link, to the newest handoff of its phase, and reads its word and its count;
 * every other step is its word alone, with no count, no link and no button.
 */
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
  // The newest review row, version 4, is the one Reviewing's link opens.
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
      // The phase word is the link's own text, the page's vocabulary; the count is the author's.
      const ownText = [...link.childNodes]
        .filter((node) => node.nodeType === Node.TEXT_NODE)
        .map((node) => node.textContent ?? "")
        .join("")
        .trim();
      const counts = link.querySelectorAll(`[${AUTHOR_TEXT_ATTRIBUTE}]`);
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
    // The state marks Planning: its `<li>` holds the mark, around Planning's link.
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

/** Every class token of the class strings `theme/classes.ts` exports. */
const PALETTE_TOKENS: ReadonlySet<string> = new Set(
  Object.values(theme).flatMap((value) =>
    typeof value === "string" ? value.split(/\s+/).filter((token) => token !== "") : []
  )
);

/** The utilities of the three colour prefixes that set no colour: a size or alignment of text,
 *  and a border's width or side. */
const NO_COLOUR =
  /^(?:text-(?:xs|sm|base|lg|\d*xl|left|center|right|justify|start|end)|border-(?:[xytrblse](?:-\d+)?|\d+))$/;

/** Whether a class token sets a colour: a `text-`, `border-` or `bg-` utility, under any variant
 *  (`hover:`, `dark:`), that names no size, width or side. */
function setsColour(token: string): boolean {
  const utility = token.slice(token.lastIndexOf(":") + 1);
  return /^(?:text|border|bg)-/.test(utility) && !NO_COLOUR.test(utility);
}

/** Whether a class token sets a minimum size, under any variant. */
function setsFloor(token: string): boolean {
  const utility = token.slice(token.lastIndexOf(":") + 1);
  return /^(?:min-[hw]-|(?:h|size)-11$)/.test(utility);
}

test("P3: every colour of a link is a composite of the palette, and no class or style sets a floor", () => {
  expect(PALETTE_TOKENS.has(theme.pageRowHoverBg)).toBe(true);
  const view = drawTrack(PLANNING, HANDOFFS);
  try {
    const links = within(phaseRegion()).getAllByRole("link");
    expect(links).toHaveLength(4);
    for (const link of links) {
      const name = link.textContent;
      const tokens = [link, ...link.querySelectorAll("*")].flatMap((element) => [
        ...element.classList,
      ]);
      const colours = tokens.filter(setsColour);
      // The hover's fill is read with the colours at rest.
      expect({ hover: colours.includes(theme.pageRowHoverBg), name }).toEqual({
        hover: true,
        name,
      });
      expect({
        name,
        outside: colours.filter((token) => !PALETTE_TOKENS.has(token)),
      }).toEqual({ name, outside: [] });
      const item = link.closest("li");
      expect({
        floors: [...link.classList, ...(item?.classList ?? [])].filter(setsFloor),
        name,
        styled: link.hasAttribute("style"),
      }).toEqual({ floors: [], name, styled: false });
    }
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
