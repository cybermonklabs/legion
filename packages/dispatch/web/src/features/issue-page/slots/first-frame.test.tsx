import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Profiler, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { realClock, settle, tick } from "../../../__tests__/fake-clock";
import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import type { ArtifactBlock } from "../../../api/types";
import { decision } from "../../decision-card/decision-fixture";
import { DESKTOP_WIDTH } from "../../margin/margin-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { parseIssuePath } from "../../refs/page-routes";
import { buildDispatchReference } from "../../refs/routes";
import { IssueContentsPane, paneFit } from "../contents-frame";
import { decisionsRead, issueDetails, READER } from "../decisions-filter/decisions-fixtures";
import { PLACE_LINE } from "../IssueContents";
import * as issueTree from "../issue-tree";
import { readComment, TWO_THREADS } from "../outline-fixtures";
import { CONTROL_LABELS } from "../page-words";
import { resetTypefaceWait } from "./first-frame";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders, stubReads } from "./stage-fixtures";
import { ViewRowSlot } from "./view-row";

/**
 * The frame in which the view row and the view first draw (`first-frame.ts`, design part 5, "A
 * count that comes after the first paint"). Under Conversation and the filters the row draws its
 * controls in the frame in which the view's rows first draw, so neither draws before the other,
 * whichever reads the view's own body draws from: Spec's draws its statements from its own five
 * reads and would draw them with the issue's messages still out, which the row waits for with
 * every other read of the tree. Each case draws the page's own view row over its own stage, holds
 * the messages read out, and records what the page holds after every change to its DOM, which is
 * one commit of React's or the first of two: a state of the page that holds rows and no control,
 * or a control and no row, is a frame in which one drew before the other.
 */

const ISSUE = issueDetails();

/** A `requirement` block of the spec, as the blocks read answers it: a statement, which the Spec
 *  view draws as a row. */
function requirementBlock(id: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "requirement",
  };
}

/** The window as happy-dom draws it, whose width every media query of the page is answered from:
 *  the outline's own include a `not all and` that no stub reads. */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** The view row over the stage at the address the router holds, under the page's own providers. */
function Page(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      <StageSlot issue={ISSUE} route={route} />
    </ProvidersSlot>
  );
}

let restore: () => void = () => {};

afterEach(() => restore());

/** What the page holds in one frame: the rows its view drew, the issue's own aside, and the
 *  controls its view row drew. */
interface Held {
  readonly controls: number;
  readonly rows: number;
}

function held(view: RenderResult): Held {
  return {
    controls: view.container.querySelectorAll("[data-filter-row] button").length,
    // The rows a view draws, as the view row's recorder counts them (`e2e/issue-page-views.ts`).
    rows: view.container.querySelectorAll(
      '[data-node-row]:not([data-node-type="issue"]), [data-plan-label]'
    ).length,
  };
}

test.each(["conversation", "spec", "verification", "plan", "decisions"] as const)(
  "under %s the view row and the view's first rows draw in one frame, once the last read of the tree has answered",
  async (preset) => {
    const reads = stubReads();
    const widthBefore = testWindow.innerWidth;
    testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
    // The messages read, held out until the case answers it; every other read answers at once.
    const messages = Promise.withResolvers<never[]>();
    reads.push(spyOn(api, "listIssueMessages").mockReturnValue(messages.promise as never));
    reads.push(
      spyOn(api, "getArtifactBlocks").mockImplementation(
        (id: string) =>
          Promise.resolve(
            id === "artifact-spec"
              ? [
                  requirementBlock("r1"),
                  requirementBlock("r2"),
                  { ...requirementBlock("t1"), type: "plan_task" },
                ]
              : []
          ) as never
      ),
      spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
      // A decision a person made - a `decision` block whose `decided_by` names them, which waits
      // for no review - which Decisions draws in a part of its own.
      spyOn(api, "getIssueDecisions").mockResolvedValue(
        decisionsRead([
          decision("d1", { decided_by: { id: READER, kind: "person" }, waiting_review: false }),
        ])
      )
    );
    restore = () => {
      testWindow.happyDOM.setViewport({ width: widthBefore });
      for (const read of reads) read.mockRestore();
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/${preset}`]}>
        <AppProviders client={client}>
          <Page />
        </AppProviders>
      </MemoryRouter>
    );
    const frames: Held[] = [];
    const observer = new MutationObserver(() => frames.push(held(view)));
    observer.observe(view.container, { characterData: true, childList: true, subtree: true });
    try {
      // Every read but the messages' has answered, and the page has had every commit it makes
      // for them: the view draws no row of its own and the row no control.
      await waitFor(() =>
        expect(
          client.isFetching({ queryKey: ["issue-messages", ISSUE.key] }),
          "the messages read"
        ).toBe(1)
      );
      await waitFor(() =>
        expect(client.isFetching(), "a read other than the messages' is out").toBe(1)
      );
      expect(held(view), "a row or a control drew with the messages read out").toEqual({
        controls: 0,
        rows: 0,
      });

      await act(async () => messages.resolve([]));
      await waitFor(() =>
        expect(held(view).controls, "the row drew no control").toBeGreaterThan(0)
      );
      expect(held(view).rows, "the view drew no row").toBeGreaterThan(0);
      expect(
        frames.filter(({ controls, rows }) => rows > 0 !== controls > 0),
        "a frame held rows and no control, or a control and no row"
      ).toEqual([]);
    } finally {
      observer.disconnect();
      messages.resolve([]);
      view.unmount();
    }
  }
);

// The page's first frame is one answer, computed once for the page (`ProvidersSlot`), so a view
// turned on after the row has drawn its controls draws at once, as the row keeps its controls.
// With each slot computing it from its own reads, the new view's reads were read as they stood
// as it mounted: the decisions read had been refused, a new observer of a read that holds no
// answer asks it again as it mounts (TanStack Query puts it back in `pending`), and the view
// drew nothing for as long as that read stayed out, under a row that stood drawn: the row and
// the view split by every frame the read took.
test("a view turned on after the page's first frame draws in the frame it is turned on, with the read it asks again as it mounts still out", async () => {
  const reads = stubReads();
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
  // The decisions read, refused when the page loads and held out when the view asks it again.
  let asked = 0;
  reads.push(
    spyOn(api, "getIssueDecisions").mockImplementation((() => {
      asked += 1;
      return asked === 1 ? Promise.reject(new Error("refused")) : new Promise(() => {});
    }) as never)
  );
  restore = () => {
    testWindow.happyDOM.setViewport({ width: widthBefore });
    for (const read of reads) read.mockRestore();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/conversation`]}>
      <AppProviders client={client}>
        <Page />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    // The page's first frame: the row draws its controls with the decisions read refused.
    await waitFor(() => expect(held(view).controls, "the row drew no control").toBeGreaterThan(0));
    expect(asked, "the decisions read was asked once").toBe(1);

    await userEvent.setup().click(screen.getByRole("button", { name: "Decisions" }));
    await waitFor(() => expect(asked, "the Decisions view did not ask the read again").toBe(2));
    await act(() => nextFrame());
    expect(
      view.container.querySelector("[data-decisions-body]"),
      "the Decisions view drew no body while the row stands drawn and the read it asked again is out"
    ).not.toBeNull();
  } finally {
    view.unmount();
  }
});

// The page's first frame waits for the names under every filter (`first-frame.tsx`), so what the
// names give draws with the rows in the frame in which they first draw. The cases below hold the
// batched names read out, and record the page after every commit React makes of it
// (`Profiler`'s `onRender` runs once the commit has changed the DOM).

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The address of the spec's block `id`. */
const specBlock = (id: string) =>
  buildDispatchReference({ block: { id }, key: ISSUE.key, kind: "artifact", slug: "spec" });

/** The summary, whose first sentence cites a statement, which In short draws by the statement's
 *  name. */
const SUMMARY_WORDS = `What this is, by ${specBlock("r1")}. Why it matters. What is different when done.`;
const STATEMENT_WORDS = "Every node is whole";

/** What the batched names read answers for each block it is asked for. */
function namedBlocks(refs: readonly string[]) {
  return {
    targets: refs
      .filter((ref) => ref.includes("#b-"))
      .map((ref) => {
        const words = ref === specBlock("sum") ? SUMMARY_WORDS : STATEMENT_WORDS;
        return { gone: false, kind: "block", name: words, ref, text_tree: displayTree(words) };
      }),
  };
}

/** The page's view row, the Contents pane and the stage at the address the router holds, as the
 *  page's root lays them out (`IssueOutlinePage.tsx`). */
function PageWithPane(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      {/* The root the reader's place is watched under (`useWatchReaderPlace`). */}
      <div data-issue-page="">
        <div className="flex">
          <IssueContentsPane issue={ISSUE} route={route} />
          <div className="flex-1">
            <StageSlot issue={ISSUE} route={route} />
          </div>
        </div>
      </div>
    </ProvidersSlot>
  );
}

/** What the page holds after one commit: the rows its view drew, the controls of its view row,
 *  the sentences of In short, the Contents pane's box and its width, what the pane says, the
 *  entry the pane marks as the reader's place, each row's words, and the animation frame the
 *  commit was made in, which two commits of one task share. */
interface Commit {
  readonly box: HTMLElement | null;
  readonly controls: number;
  readonly frame: number;
  /** The Contents entry that carries the mark of the reader's place, by its node. */
  readonly marked: string | undefined;
  /** What the pane says: its text, `""` where its box stands with nothing in it, and undefined
   *  where the page draws no pane. */
  readonly pane: string | undefined;
  readonly rows: readonly string[];
  readonly sentences: number;
  readonly width: string | undefined;
}

function commitOfPage(frame: number): Commit {
  const box = document.querySelector<HTMLElement>('[data-testid="issue-contents"]');
  return {
    box,
    controls: document.querySelectorAll("[data-filter-row] button").length,
    frame,
    marked:
      box?.querySelector<HTMLElement>(PLACE_LINE)?.getAttribute("data-contents-entry") ?? undefined,
    pane: box?.textContent ?? undefined,
    rows: [
      ...document.querySelectorAll(
        '[data-node-row]:not([data-node-type="issue"]), [data-plan-label]'
      ),
    ].map((row) => row.textContent ?? ""),
    sentences: document.querySelectorAll('[data-testid="issue-three-things"] li').length,
    width: box?.style.width,
  };
}

/** Whether the commit's pane says anything: its box stands from the first paint, and its
 *  content, the open view's index and In short, draws at the page's first frame. */
function paneSays({ pane }: Commit): boolean {
  return pane !== undefined && pane !== "";
}

/** Draws the page at `preset` at 1440 px, so the pane stands, with every read answering at once
 *  but the names, which `release` answers; `commits` holds the page after each commit. Without
 *  `statements` the spec holds only its summary, so the column's first row is the first thread's. */
async function drawWithNamesHeld(
  preset: "conversation" | "spec",
  { statements = true }: { statements?: boolean } = {}
) {
  const reads = stubReads();
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
  const held = Promise.withResolvers<void>();
  const names = spyOn(api, "getReferenceTargets").mockImplementation(((refs: readonly string[]) =>
    held.promise.then(() => namedBlocks(refs))) as never);
  reads.push(
    names,
    spyOn(api, "getArtifactBlocks").mockImplementation(
      (id: string) =>
        Promise.resolve(
          id === "artifact-spec"
            ? [
                ...(statements ? [requirementBlock("r1"), requirementBlock("r2")] : []),
                { ...requirementBlock("sum"), type: "callout" },
              ]
            : []
        ) as never
    ),
    // A comment that cites a statement, whose words in the row are the statement's name.
    spyOn(api, "listComments").mockResolvedValue([
      ...TWO_THREADS,
      { ...readComment("cites", 5), body: `See ${specBlock("r1")} first.` },
    ] as never)
  );
  restore = () => {
    testWindow.happyDOM.setViewport({ width: widthBefore });
    for (const read of reads) read.mockRestore();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const commits: Commit[] = [];
  // The animation frame the page is in, counted by a loop of its own.
  let frames = 0;
  let ticking = requestAnimationFrame(function tick() {
    frames += 1;
    ticking = requestAnimationFrame(tick);
  });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/${preset}`]}>
      <AppProviders client={client}>
        <Profiler id="page" onRender={() => commits.push(commitOfPage(frames))}>
          <PageWithPane />
        </Profiler>
      </AppProviders>
    </MemoryRouter>
  );
  // The names are asked for once every other read of the tree has answered.
  await waitFor(() => expect(names, "the names were never read").toHaveBeenCalled());
  for (let frame = 0; frame < 3; frame += 1) await act(() => nextFrame());
  return {
    client,
    commits,
    names,
    release: () => act(async () => held.resolve()),
    unmount: () => {
      cancelAnimationFrame(ticking);
      view.unmount();
    },
  };
}

test("with the names read out the page draws no row, no control, nothing in the Contents pane and no sentence of In short, and once it answers draws them all in one commit, the rows with the words the names give", async () => {
  const page = await drawWithNamesHeld("conversation");
  try {
    expect(
      page.commits.filter(
        (commit) =>
          commit.rows.length > 0 || commit.controls > 0 || commit.sentences > 0 || paneSays(commit)
      ),
      "the page drew a row, a control, something in the pane or a sentence while the names read was out"
    ).toEqual([]);
    const before = page.commits.length;

    await page.release();
    await waitFor(() => expect(page.commits.at(-1)?.rows.length).toBeGreaterThan(0));
    const after = page.commits.slice(before);
    const first = after.find(({ rows }) => rows.length > 0);
    expect(
      after.filter(
        (commit) =>
          commit.rows.length > 0 !== commit.controls > 0 ||
          commit.rows.length > 0 !== commit.sentences > 0 ||
          commit.rows.length > 0 !== paneSays(commit)
      ),
      "a commit drew rows without the controls, the sentences or the pane's content, or the reverse"
    ).toEqual([]);
    expect(
      first?.rows.some((row) => row.includes(STATEMENT_WORDS)),
      "the first commit that drew the rows drew the cited statement by its address, not its name"
    ).toBe(true);
  } finally {
    page.unmount();
  }
});

// The pane's box - its width and its border - stands from the page's first paint, with nothing in
// it, and the gate draws its content into that box. The whole pane drawn only at the gate took
// its 280 to 420 px from the content column at once, which narrowed it and moved every box
// beside it, Details' place among them. The box's width is `paneFit`'s for the window, and the
// page's one box is the same element at the same width in every commit.
test("the Contents pane's box stands from the first paint at its width, and the gate draws only its content into that same box", async () => {
  const page = await drawWithNamesHeld("conversation");
  try {
    const width = `${paneFit(DESKTOP_WIDTH, 0).width}px`;
    const standing = page.commits.filter(({ box }) => box !== null);
    expect(standing.length, "the page drew no pane box before its gate opened").toBeGreaterThan(0);
    expect(
      standing.filter((commit) => commit.width !== width),
      "the pane's box did not stand at its width before the gate"
    ).toEqual([]);

    await page.release();
    await waitFor(() => expect(page.commits.at(-1)?.rows.length).toBeGreaterThan(0));
    const drawn = page.commits.filter(({ box }) => box !== null);
    expect(
      drawn.filter(paneSays).length,
      "the pane drew no content once the gate opened"
    ).toBeGreaterThan(0);
    expect(
      new Set(drawn.map(({ box }) => box)).size,
      "the gate drew the pane's box anew: the page's frame changed at its opening"
    ).toBe(1);
    expect(
      new Set(drawn.map(({ width }) => width)),
      "the gate changed the pane's width, and with it the content column's"
    ).toEqual(new Set([width]));
  } finally {
    page.unmount();
  }
});

// The pane's height is the window less its own top on the screen (`usePaneOnScreen`), which it
// reads in an effect of its own, after the effects of what it holds. Drawn with its content at
// the gate, it opened its list at the room its height left it before that read, and the list was
// placed again once it was read, a frame after the first, which moved the content by the few
// pixels it overflowed by at 3840 by 2160 px. With the box from the first paint, the top is read
// before the content draws.
test("the pane has read its top on the screen before its content draws, so its list opens at the pane's own height", async () => {
  const page = await drawWithNamesHeld("conversation");
  try {
    const reads = page.commits.map(({ box }) => box?.style.getPropertyValue("--issue-pane-top"));
    expect(
      reads.filter((top) => top !== undefined && top !== ""),
      "the pane had not read its top on the screen before the gate"
    ).not.toEqual([]);
    expect(page.commits.filter(paneSays), "the pane drew its content before the gate").toEqual([]);
  } finally {
    page.unmount();
  }
});

// The observer of the rows answers a frame after it first sees them, and a long conversation's
// frame took 133 to 150 ms, so the pane's mark of the reader's place drew a frame after its
// entries. The reader stands at the page's top at a load: the column's first row is the place
// from the commit that draws the rows, until the observer answers. The observer here never does,
// and the spec holds no statement, which would stand before the first entry and leave no mark.
test("under Conversation the pane marks the reader's place in the frame that draws its entries, before the observer of the rows has answered", async () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = class {
    disconnect(): void {}
    observe(): void {}
    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }
    unobserve(): void {}
  } as unknown as typeof IntersectionObserver;
  const page = await drawWithNamesHeld("conversation", { statements: false });
  try {
    const before = page.commits.length;
    await page.release();
    await waitFor(() => expect(page.commits.at(-1)?.rows.length).toBeGreaterThan(0));
    const after = page.commits.slice(before);
    const entries = after.find(paneSays);
    const marked = after.find((commit) => commit.marked !== undefined);
    expect(marked, "the pane marked no entry as the reader's place").toBeDefined();
    expect(marked?.marked, "the pane marked an entry other than the first thread's").toBe("head-a");
    expect(marked?.frame, "the mark drew in a later animation frame than the pane's entries").toBe(
      entries?.frame
    );
  } finally {
    page.unmount();
    globalThis.IntersectionObserver = original;
  }
});

test("under Spec the pane's box stands before the page's first frame with nothing in it, and its first commit of content draws the Statements index", async () => {
  const page = await drawWithNamesHeld("spec");
  try {
    expect(
      page.commits.filter(paneSays),
      "the pane drew something while the names read was out"
    ).toEqual([]);
    expect(
      page.commits.filter(({ box }) => box !== null).length,
      "the pane's box did not stand before the gate"
    ).toBeGreaterThan(0);
    const before = page.commits.length;

    await page.release();
    await waitFor(() => expect(page.commits.at(-1)?.pane).not.toBe(""));
    const first = page.commits.slice(before).find(paneSays);
    expect(
      first?.pane,
      "the pane's first commit drew another view's index, or none, in the Statements' place"
    ).toContain(CONTROL_LABELS.index_spec);
    expect(first?.sentences, "the pane drew In short's sentences after its first commit").toBe(3);
    expect(
      first?.pane,
      "the pane's first commit drew the statement its sentence cites by its address"
    ).toContain(STATEMENT_WORDS);
  } finally {
    page.unmount();
  }
});

test("the page's gate builds no tree: its provider holds every read of the tree and builds none, where a view row beside it builds one", async () => {
  const reads = stubReads();
  const builds = spyOn(issueTree, "buildIssueTree");
  reads.push(builds);
  restore = () => {
    for (const read of reads) read.mockRestore();
  };
  const draw = (children: ReactNode) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const route = parseIssuePath(`/issues/${ISSUE.key}/conversation`, "");
    if (route === undefined) throw new Error("no route");
    return {
      client,
      view: render(
        <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/conversation`]}>
          <AppProviders client={client}>
            <ProvidersSlot issue={ISSUE} route={route}>
              {children}
            </ProvidersSlot>
          </AppProviders>
        </MemoryRouter>
      ),
    };
  };
  const alone = draw(null);
  try {
    // Every read the tree's rows come from, asked for by the gate and answered.
    await waitFor(() => expect(api.listIssueMessages).toHaveBeenCalled());
    for (let frame = 0; frame < 5; frame += 1) await act(() => nextFrame());
    expect(alone.client.isFetching(), "a read is still out").toBe(0);
    expect(builds.mock.calls.length, "the provider built a tree").toBe(0);
  } finally {
    alone.view.unmount();
  }
  const route = parseIssuePath(`/issues/${ISSUE.key}/conversation`, "");
  if (route === undefined) throw new Error("no route");
  const beside = draw(<ViewRowSlot issue={ISSUE} route={route} />);
  try {
    await waitFor(() => expect(builds.mock.calls.length).toBeGreaterThan(0));
  } finally {
    beside.view.unmount();
  }
});

// Every read answered, the page renders a bounded number of times and stops: a render or a
// request that keeps coming would keep the page changing for as long as it is open, which the
// rows that read the page twice a poll apart (`settledValue`) would never see agree.
test.each(["conversation", "spec"] as const)(
  "under %s, once every read has answered, the page renders a bounded number of times and then neither renders nor asks for anything in the frames after",
  async (preset) => {
    const page = await drawWithNamesHeld(preset);
    try {
      await page.release();
      await waitFor(() => expect(page.commits.at(-1)?.controls).toBeGreaterThan(0));
      for (let frame = 0; frame < 10; frame += 1) await act(() => nextFrame());
      const commits = page.commits.length;
      const asked = page.names.mock.calls.length;
      for (let frame = 0; frame < 40; frame += 1) await act(() => nextFrame());
      expect(page.client.isFetching(), "a read is out").toBe(0);
      expect(page.commits.length - commits, "the page rendered with every read answered").toBe(0);
      expect(
        page.names.mock.calls.length - asked,
        "the page asked for names again with every read answered"
      ).toBe(0);
    } finally {
      page.unmount();
    }
  }
);

// The page's typeface holds its first frame only until 2 s after the navigation's start (the
// architect's ruling, dispatch://INFRA-6968/comment/bb279c52-6355-471d-9c3b-2e3e26af0822): a face
// that has not arrived by then leaves the frame to the fallback face and replaces it when it
// arrives. The unit DOM has no font set, and so no face to wait for: each case gives the document
// one whose face is still loading, and draws the page on the fake clock, which `performance.now()`
// reads as the time since the page was drawn, so the drawing is the navigation's start. Every
// read answers at once, so by the bound the typeface is all the gate can be waiting for.

/** The page's typeface, still loading in a font set the document holds until `restore`: `asked`
 *  holds each font the page asked the set to load, and `arrive` lets the face arrive. */
function faceLoading() {
  const face = Promise.withResolvers<FontFace[]>();
  const asked: string[] = [];
  const fonts = Object.assign(new EventTarget(), {
    load: (font: string) => {
      asked.push(font);
      return face.promise;
    },
  });
  Object.defineProperty(document, "fonts", { configurable: true, value: fonts });
  return {
    arrive: () =>
      act(async () => {
        face.resolve([]);
        await settle();
      }),
    asked,
    restore: () => Reflect.deleteProperty(document, "fonts"),
  };
}

/** Draws Conversation at 1440 px on the fake clock, at 0 ms, with every read answering at once
 *  and the page's typeface still loading (`faceLoading`). The file's `afterEach` puts the clock,
 *  the font set and the reads back. */
function drawWithFaceLoading() {
  resetTypefaceWait();
  const face = faceLoading();
  jest.useFakeTimers();
  const start = Date.now();
  const now = spyOn(performance, "now").mockImplementation(() => Date.now() - start);
  const reads = stubReads();
  reads.push(spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never));
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
  restore = () => {
    testWindow.happyDOM.setViewport({ width: widthBefore });
    for (const read of reads) read.mockRestore();
    realClock();
    now.mockRestore();
    face.restore();
    resetTypefaceWait();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/conversation`]}>
      <AppProviders client={client}>
        <Page />
      </AppProviders>
    </MemoryRouter>
  );
  return { client, face, view };
}

test("with the typeface still loading, the page's first frame waits for it at 1,999 ms after the navigation's start and opens at 2,000 ms, in the fallback face", async () => {
  const { client, face, view } = drawWithFaceLoading();
  try {
    // `tick` leaves the clock 1 ms past the span it is given.
    await tick(1_998, 10);
    expect(performance.now(), "the clock the gate reads").toBe(1_999);
    expect(face.asked, "the fonts the page asked the font set for").toEqual([
      '1em "Dispatch Inter"',
    ]);
    expect(client.isFetching(), "a read was still out at 1,999 ms").toBe(0);
    expect(held(view), "the page drew a row or a control at 1,999 ms").toEqual({
      controls: 0,
      rows: 0,
    });

    await tick(0);
    expect(performance.now(), "the clock the gate reads").toBe(2_000);
    expect(held(view).controls, "the row drew no control at 2,000 ms").toBeGreaterThan(0);
    expect(held(view).rows, "the view drew no row at 2,000 ms").toBeGreaterThan(0);
  } finally {
    view.unmount();
  }
});

test("with the typeface arriving before the bound, the page's first frame opens as it arrives", async () => {
  const { client, face, view } = drawWithFaceLoading();
  try {
    await tick(999, 10);
    expect(client.isFetching(), "a read was still out at 1,000 ms").toBe(0);
    expect(held(view), "the page drew a row or a control before the typeface arrived").toEqual({
      controls: 0,
      rows: 0,
    });

    await face.arrive();
    expect(performance.now(), "the clock moved as the typeface arrived").toBe(1_000);
    expect(held(view).controls, "the row drew no control as the typeface arrived").toBeGreaterThan(
      0
    );
    expect(held(view).rows, "the view drew no row as the typeface arrived").toBeGreaterThan(0);
  } finally {
    view.unmount();
  }
});

test("a first frame opened in the fallback face at the bound stays open when the typeface arrives", async () => {
  const { face, view } = drawWithFaceLoading();
  try {
    await tick(1_999, 10);
    expect(held(view).controls, "the row drew no control at the bound").toBeGreaterThan(0);
    expect(held(view).rows, "the view drew no row at the bound").toBeGreaterThan(0);

    const frames: Held[] = [];
    const observer = new MutationObserver(() => frames.push(held(view)));
    observer.observe(view.container, { characterData: true, childList: true, subtree: true });
    try {
      await face.arrive();
      await tick(100, 10);
    } finally {
      observer.disconnect();
    }
    expect(
      frames.filter(({ controls, rows }) => controls === 0 || rows === 0),
      "a frame put the row's controls or the view's rows away once the typeface arrived"
    ).toEqual([]);
    expect(held(view).controls, "the row's controls once the typeface arrived").toBeGreaterThan(0);
    expect(held(view).rows, "the view's rows once the typeface arrived").toBeGreaterThan(0);
  } finally {
    view.unmount();
  }
});
