import { afterAll, afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { checkinSchema } from "../../server/surfaces/overview/checkin/contract";
import { overviewFixture } from "../../server/surfaces/overview/claims-fixture";
import { overviewSchema } from "../../server/surfaces/overview/contract";
import { type Selection, selectionFrom, selectionParams } from "../../shared/contract";
import {
  answerWindowAttribute,
  answerWindowKey,
  apiRoutes,
  inspectorAttribute,
  loadingSelector,
  parseReadTag,
  pressTargets,
  type ReadTag,
  readAheadParts,
  readHeader,
  readPage,
  rowGroupAttribute,
  rowRoleAttribute,
  tabAttribute,
  windowKey,
} from "../../shared/page-markers";
import { registerDom } from "../test/dom";
import {
  experimentAnswer,
  experimentListAnswer,
  pageReceipt,
  timelineAnswer,
} from "../test/page-answers";
import { flushReadAhead } from "../test/window-change";
import { activityAddress } from "./address";
import { activityQueryClient } from "./query-client";
import { createSurfaceRegistry } from "./routes";
import type { FirstRead, SurfaceDescriptor } from "./surface";
import { experimentFirstRead } from "./surfaces/experiment/first-read";
import { overviewFirstRead } from "./surfaces/overview/first-read";
import { timelineFirstRead } from "./surfaces/timeline/first-read";

const { render, fireEvent, act, until, nativeFetch } = await registerDom("http://activity.test/");
// React DOM must load after the DOM registration.
const experiment = (await import("./surfaces/experiment/index")).default;
const overview = (await import("./surfaces/overview/index")).default;
const timeline = (await import("./surfaces/timeline/index")).default;
const { App } = await import("./app");
// The Overview's work card loads its chart when it first draws, and that load reads about 800
// ECharts files. It loads here, after the DOM registration as the surfaces do (a static import
// would load it first, and ZRender reads the browser globals as it loads), so the first row that
// draws the Overview does not read them in its time.
await import("./surfaces/overview/completions");
const registry = createSurfaceRegistry([experiment, overview, timeline]);
const fixture = await overviewFixture();
afterAll(() => fixture.close());

const reads: { address: string; tag: ReadTag | null }[] = [];
let hold: ((url: URL) => Promise<Response> | undefined) | undefined;
const scope = { kind: "experiments", ids: ["sample"] } as const;
const short = {
  scope: { ...scope, ids: [...scope.ids] },
  window: { hours: 24 },
} satisfies Selection;
const long = { ...short, window: { hours: 168 } } satisfies Selection;
const issue = {
  scope: { kind: "roots", roots: ["DEMO-1"] },
  window: short.window,
} satisfies Selection;
const project = {
  scope: { kind: "project", project: "DEMO" },
  window: long.window,
} satisfies Selection;
const sessionId = "sample-session";
const measures = {
  buckets: [],
  timeByState: null,
  timeByPart: null,
  activityThrough: null,
  partialWorkSessions: 0,
};

async function answer(url: URL): Promise<Response> {
  const search = url.searchParams;
  const selection = selectionFrom(
    search,
    [...search.keys()].map((name) => ({ name }))
  );
  const count = "hours" in selection.window ? selection.window.hours : 12;
  const receipt = pageReceipt(selection, Math.min(count, 48));
  const experimentRead = experimentFirstRead.read(selection);
  if (url.pathname === experimentRead.path) {
    return Response.json(
      selection.scope.kind === "experiments"
        ? experimentAnswer(receipt, count)
        : experimentListAnswer(receipt, count)
    );
  }
  if (url.pathname === timelineFirstRead.read(selection).path)
    return Response.json(timelineAnswer(receipt, count, true));
  if (url.pathname === apiRoutes.timelineRoles)
    return Response.json({
      receipt,
      roles: { rows: [{ ...measures, role: "builder", sessions: 1 }], next: null },
      total: 1,
    });
  if (url.pathname === apiRoutes.timelineSessions) {
    return Response.json({
      receipt,
      sessions: {
        rows: [
          {
            ...measures,
            host: "sample-host",
            sessionId,
            title: "Sample transcript",
            startedAt: receipt.window.from,
            endedAt: receipt.window.to,
            evidence: ["title"],
          },
        ],
        next: null,
      },
    });
  }
  if (url.pathname === apiRoutes.timelineTranscript) {
    return Response.json({
      receipt,
      entries: {
        rows: [
          {
            id: "sample-entry",
            at: receipt.window.from,
            kind: "decision",
            text: "The transcript fixture entry",
          },
        ],
        next: null,
      },
    });
  }
  if (url.pathname === apiRoutes.timelineSkills) {
    return Response.json({
      receipt,
      sessions: [
        {
          sessionId,
          offered: null,
          parentSession: null,
          role: null,
          workerRole: null,
          depth: null,
          callsObserved: 1,
          reads: [
            {
              id: "sample-read",
              at: receipt.window.from,
              name: "fixture-skill",
              file: null,
              state: "loaded",
              method: "skill-uri",
              reason: null,
            },
          ],
          earlierReads: null,
        },
      ],
    });
  }
  if (url.pathname === apiRoutes.timelineSkillSubagents) {
    return Response.json({ receipt, subagents: [], total: 0, next: null });
  }
  const result = await fixture.get(url.pathname, {
    root: null,
    from: null,
    to: null,
    ...Object.fromEntries(search),
  });
  return Response.json(result.body, { status: result.status });
}

globalThis.fetch = Object.assign(
  async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), location.origin);
    reads.push({
      address: url.pathname + url.search,
      tag: parseReadTag(new Headers(init?.headers).get(readHeader)),
    });
    return hold?.(url) ?? answer(url);
  },
  { preconnect: nativeFetch.preconnect }
);
afterEach(() => {
  hold = undefined;
  reads.length = 0;
  history.replaceState(null, "", "/");
});

function open(surface: SurfaceDescriptor, selection: Selection) {
  const client = activityQueryClient();
  const tree = (current: Selection) => (
    <QueryClientProvider client={client}>
      <surface.Component
        selection={current}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  const view = render(tree(selection));
  return {
    ...view,
    client,
    change(next: Selection) {
      view.rerender(tree(next));
    },
  };
}

test.each([
  { card: "issue-rows", cursor: "more-checkin" },
  { card: "open-work", cursor: "more-work" },
  { card: "should-move", cursor: "more-should-move" },
])(
  "the $card press read keeps the window of a clipped Overview selection",
  async ({ card, cursor }) => {
    const { path, selection } = overviewFirstRead.read(project, new URLSearchParams());
    const raw = await fixture.get(path, {
      root: null,
      from: null,
      to: null,
      ...Object.fromEntries(selectionParams(selection)),
    });
    expect(raw.status).toBe(200);
    const first = overviewSchema.parse(raw.body);
    const { to } = first.receipt.window;
    const from = new Date(Date.parse(to) - 48 * 3_600_000).toISOString();
    const clipped = { from, to };
    first.receipt.window = clipped;
    first.work.issues.next = "more-work";
    first.work.shouldMove.count = 2;
    first.work.shouldMove.next = "more-should-move";
    const { key, title, status, href } = first.work.issues.rows[0] ?? expect.unreachable();
    first.work.shouldMove.rows = [
      { key, title, status, href, priority: 1, priorityFrom: "own", lastChangeAt: from },
    ];
    const continuation = Promise.withResolvers<Response>();
    hold = (url) => {
      if (url.searchParams.get("cursor") === cursor) return continuation.promise;
      if (url.pathname === path && url.searchParams.get("hours") === "168") {
        return Promise.resolve(Response.json(first));
      }
      if (url.pathname === apiRoutes.overviewCheckin && url.searchParams.get("from") === from) {
        return answer(url).then(async (response) => {
          const checkin = checkinSchema.parse(await response.json());
          const issues = checkin.doneByIssue ?? expect.unreachable();
          issues.next = "more-checkin";
          return Response.json(checkin);
        });
      }
    };
    const view = open(overview, project);
    try {
      const pager = await until(`the ${card} pagination control`, () =>
        view.container.querySelector<HTMLButtonElement>(`#${card} button`)
      );
      expect(view.container.querySelector("main")?.getAttribute(answerWindowAttribute)).toBe(
        answerWindowKey(clipped)
      );
      fireEvent.click(pager);
      const read = await until(`the ${card} continuation`, () =>
        reads.find(
          ({ address }) => new URL(address, location.origin).searchParams.get("cursor") === cursor
        )
      );
      const { searchParams } = new URL(read.address, location.origin);
      expect([searchParams.get("from"), searchParams.get("to")]).toEqual([from, to]);
      expect(read.tag).toEqual({ role: "press", attempt: 1, window: windowKey(project.window) });
    } finally {
      view.unmount();
      continuation.resolve(new Response(null, { status: 400 }));
    }
  }
);

test("a held first read is loading and a failed read is an error", async () => {
  const pending = Promise.withResolvers<Response>();
  hold = () => pending.promise;
  open(experiment, short);
  expect(readPage(document, "experiment").state).toBe("loading");
  expect(reads[0]?.tag).toEqual({ role: "first", attempt: 1, window: windowKey(short.window) });
  pending.resolve(
    Response.json({ error: { code: "example", message: "Fixture rejected" } }, { status: 400 })
  );
  await until("the read error to render", () => readPage(document, "experiment").state === "error");
});

test("a held Overview check-in is still loading after its main answer", async () => {
  const held = Promise.withResolvers<Response>();
  const path = overviewFirstRead.read(issue, new URLSearchParams()).path;
  hold = (url) => (url.pathname === path ? undefined : held.promise);
  const view = open(overview, issue);
  await until("the dependent check-in read to start", () => reads.length === 2);
  expect(readPage(document, "overview").state).toBe("loading");
  const address = reads[1]?.address ?? expect.unreachable();
  held.resolve(await answer(new URL(address, location.origin)));
  await until(
    "the Overview and check-in to render",
    () => readPage(document, "overview").state === "content"
  );
  view.unmount();
});

test("pending keeps the old payload and tag until a clipped answer for the requested window draws", async () => {
  const frame = spyOn(globalThis, "requestAnimationFrame").mockReturnValue(1);
  try {
    const pending = Promise.withResolvers<Response>();
    hold = (url) => (url.searchParams.get("hours") === "168" ? pending.promise : undefined);
    const view = open(experiment, short);
    await until(
      "the first fixture value to draw",
      () => view.container.textContent?.includes("Window sample 24") === true
    );
    expect(readPage(document, "experiment").contentWindow).toBe(windowKey(short.window));
    view.change(long);
    expect(readPage(document, "experiment")).toEqual({
      state: "content",
      contentWindow: windowKey(short.window),
      pendingWindow: windowKey(long.window),
    });
    expect(view.container.textContent).toContain("Window sample 24");
    const longRead = activityAddress(experimentFirstRead.read(long));
    expect(reads.find(({ address }) => address === longRead)?.tag).toEqual({
      role: "window",
      attempt: 1,
      window: windowKey(long.window),
    });
    const receipt = pageReceipt(long, 48);
    pending.resolve(Response.json(experimentAnswer(receipt, 168)));
    await until(
      "the new window's fixture value to draw",
      () => view.container.textContent?.includes("Window sample 168") === true
    );
    expect(readPage(document, "experiment")).toEqual({
      state: "content",
      contentWindow: windowKey(long.window),
      pendingWindow: null,
    });
    expect(view.container.querySelector("main")?.getAttribute(answerWindowAttribute)).toBe(
      answerWindowKey(receipt.window)
    );
    expect((Date.parse(receipt.window.to) - Date.parse(receipt.window.from)) / 3_600_000).toBe(48);
  } finally {
    frame.mockRestore();
  }
});

test.each([
  { page: "experiment", surface: experiment, selection: short, firstReads: 1 },
  { page: "timeline", surface: timeline, selection: issue, firstReads: 1 },
  { page: "overview", surface: overview, selection: issue, firstReads: 2 },
] as const)(
  "$page sends the declared number of distinct reads ahead",
  async ({ page, surface, selection, firstReads }) => {
    const queued = new Map<number, FrameRequestCallback>();
    let nextFrame = 0;
    const requestFrame = spyOn(globalThis, "requestAnimationFrame").mockImplementation((draw) => {
      queued.set(++nextFrame, draw);
      return nextFrame;
    });
    const cancelFrame = spyOn(globalThis, "cancelAnimationFrame").mockImplementation((id) => {
      queued.delete(id);
    });
    async function runFrame() {
      const callbacks = [...queued.values()];
      queued.clear();
      await act(async () => {
        for (const draw of callbacks) draw(performance.now());
      });
    }
    const view = open(surface, selection);
    try {
      await until(
        `the ${page} content to draw`,
        () => readPage(document, page).state === "content"
      );
      await until(`the ${page} read ahead to start`, async () => {
        await runFrame();
        return reads.some(({ tag }) => tag?.role === "ahead");
      });
      await until(`the ${page} reads to finish`, () => view.client.isFetching() === 0);
      await runFrame();
      requestFrame.mockRestore();
      cancelFrame.mockRestore();
      await flushReadAhead();
      expect(reads).toEqual([
        ...Array.from({ length: firstReads }, () =>
          expect.objectContaining({
            tag: { role: "first", attempt: 1, window: windowKey(selection.window) },
          })
        ),
        ...Array.from({ length: readAheadParts[page] }, () =>
          expect.objectContaining({
            tag: { role: "ahead", attempt: 1, window: windowKey(long.window) },
          })
        ),
      ]);
      const ahead = reads.slice(firstReads);
      expect(new Set(ahead.map(({ address }) => address)).size).toBe(readAheadParts[page]);
    } finally {
      view.unmount();
      requestFrame.mockRestore();
      cancelFrame.mockRestore();
    }
  }
);

test("expanding the Timeline group starts a press read", async () => {
  const view = open(timeline, issue);
  const selector = pressTargets.timeline.row?.other[0] ?? expect.unreachable();
  await until("the fold control to render", () => view.container.querySelector(selector) !== null);
  const button = view.container.querySelector(selector) ?? expect.unreachable();
  fireEvent.click(button);
  await until("the group press request", () =>
    reads.some(
      ({ address }) => new URL(address, location.origin).pathname === apiRoutes.timelineRoles
    )
  );
  expect(
    view.container.querySelector(`[${rowGroupAttribute}="DEMO-1"] button[aria-expanded="true"]`) !==
      null
  ).toBe(true);
  expect(
    reads.find(
      ({ address }) => new URL(address, location.origin).pathname === apiRoutes.timelineRoles
    )?.tag
  ).toEqual({ role: "press", attempt: 1, window: windowKey(issue.window) });
  await until(
    "the role row to draw",
    () => view.container.querySelector(`[${rowRoleAttribute}="builder"]`) !== null
  );
  view.unmount();
});

test("the real App marks an address with an invalid selection as empty", () => {
  history.replaceState(null, "", `${timeline.path}?hours=1`);
  render(
    <QueryClientProvider client={activityQueryClient()}>
      <App registry={registry} />
    </QueryClientProvider>
  );
  expect(readPage(document, "timeline").state).toBe("empty");
  expect(reads).toEqual([]);
});

test("choosing an experiment through the real App starts a press read", async () => {
  history.replaceState(
    null,
    "",
    `${experiment.path}?${selectionParams({ scope: { kind: "all" }, window: short.window })}`
  );
  const view = render(
    <QueryClientProvider client={activityQueryClient()}>
      <App registry={registry} />
    </QueryClientProvider>
  );
  const button = await until("the fixture experiment in the chooser", () =>
    [...view.container.querySelectorAll("main button")].find(
      (element) => element.textContent === "sample-24"
    )
  );
  fireEvent.click(button);
  // The chooser opens the experiment for the exact window its list answered, so the item read is
  // for those bounds: the fixture names a window read without `hours` "Window sample 12".
  const answered = pageReceipt({ scope: { kind: "all" }, window: short.window }, 24).window;
  await until(
    "the chosen experiment data to draw",
    () => view.container.textContent?.includes("Window sample 12") === true
  );
  const sent = reads.find(
    ({ address }) =>
      new URL(address, location.origin).searchParams.get("experiment") === "sample-24"
  );
  expect(sent?.tag).toEqual({ role: "press", attempt: 1, window: windowKey(answered) });
  view.unmount();
});

test.each([
  { scope: "experiments", selection: short, control: "BUTTON" },
  { scope: "other", selection: issue, control: "BUTTON" },
] as const)(
  "the Experiment press target resolves for $scope",
  async ({ scope, selection, control }) => {
    const view = open(experiment, selection);
    const selector = pressTargets.experiment.row?.[scope][0] ?? expect.unreachable();
    await until(
      "the Experiment content to draw",
      () => readPage(document, "experiment").state === "content"
    );
    expect(
      [...view.container.querySelectorAll(selector)].map((element) => element.tagName)
    ).toEqual([control]);
    view.unmount();
  }
);

test.each([true, false])(
  "Overview resolves the declared experiment disclosure with lagging=%s",
  async (lagging) => {
    hold = (url) => {
      if (url.pathname !== apiRoutes.overviewCheckin) return undefined;
      return answer(url).then(async (response) => {
        const checkin = checkinSchema.parse(await response.json());
        checkin.coverage = lagging
          ? [
              {
                source: "transcripts",
                host: "sample-host",
                through: checkin.checkpoint.at,
                state: "partial",
                detail: "Fixture import lag",
              },
            ]
          : [];
        return Response.json(checkin);
      });
    };
    const view = open(overview, short);
    await until(
      "the experiment check-in to draw",
      () => readPage(document, "overview").state === "content"
    );
    const selectors = pressTargets.overview.row?.experiments ?? expect.unreachable();
    expect(selectors.findIndex((selector) => view.container.querySelector(selector) !== null)).toBe(
      lagging ? 0 : 1
    );
    view.unmount();
  }
);

test("Overview links to the Experiment descriptor with the selected scope and window", async () => {
  const descriptor: FirstRead = experimentFirstRead;
  const originalPath = descriptor.path;
  descriptor.path = "/example-experiments";
  try {
    const view = open(overview, long);
    await until(
      "the Overview content to draw",
      () => readPage(document, "overview").state === "content"
    );
    const links = [...view.container.querySelectorAll("main a")];
    expect(links.map((link) => link.getAttribute("href"))).toContain(
      `${descriptor.path}?${selectionParams(long)}`
    );
    view.unmount();
  } finally {
    descriptor.path = originalPath;
  }
});

test("Overview resolves its issue check-in disclosure", async () => {
  const view = open(overview, issue);
  const selector = pressTargets.overview.row?.other[0] ?? expect.unreachable();
  await until(
    "a disclosure in the real check-in to draw",
    () => view.container.querySelector(selector) !== null
  );
  expect(view.container.querySelectorAll(selector).length).toBeGreaterThan(0);
  view.unmount();
});

test.each([
  { scope: "other", selection: issue, group: "DEMO-1" },
  { scope: "experiments", selection: short, group: "sample" },
] as const)(
  "the active inspector panel waits for its own transcript and skills on $scope",
  async ({ scope, selection, group }) => {
    const transcript = Promise.withResolvers<Response>();
    const skills = Promise.withResolvers<Response>();
    hold = (url) =>
      url.pathname === apiRoutes.timelineTranscript
        ? transcript.promise
        : url.pathname === apiRoutes.timelineSkills
          ? skills.promise
          : undefined;
    const view = open(timeline, selection);
    const selector = pressTargets.timeline;
    async function press(target: keyof typeof selector) {
      const control = selector[target]?.[scope][0] ?? expect.unreachable();
      const button = await until(`the Timeline ${target} control`, () =>
        view.container.querySelector<HTMLButtonElement>(control)
      );
      if (target === "inspect-session") {
        const row = button.closest(`[${rowRoleAttribute}]`);
        expect(row?.getAttribute(rowRoleAttribute)).toBe("builder");
        expect(row?.getAttribute(rowGroupAttribute)).toBe(group);
      }
      fireEvent.click(button);
      return button.value;
    }
    function activePanel(tab: string) {
      const selected = view.container.querySelector(
        `[role="tab"][aria-selected="true"][${tabAttribute}="${tab}"]`
      );
      const id = selected?.getAttribute("aria-controls");
      return id ? document.getElementById(id) : null;
    }
    await press("inspect");
    expect(
      view.container.querySelector(`[${inspectorAttribute}]`)?.getAttribute(inspectorAttribute)
    ).toBe(group);
    await press("tab-time");
    expect(activePanel("time") !== null).toBe(true);
    await press("row");
    await press("role");
    const sessionKey = await press("inspect-session");
    expect(sessionKey).not.toBe("");
    expect(
      view.container.querySelector(`[${inspectorAttribute}]`)?.getAttribute(inspectorAttribute)
    ).toBe(sessionKey);
    for (const test of [
      {
        press: "tab-transcript",
        tab: "transcript",
        path: apiRoutes.timelineTranscript,
        held: transcript,
        payload: "The transcript fixture entry",
      },
      {
        press: "tab-skills",
        tab: "skills",
        path: apiRoutes.timelineSkills,
        held: skills,
        payload: "fixture-skill",
      },
    ] as const) {
      await press(test.press);
      const path = await until(`the ${test.tab} read to start`, () =>
        reads.find(({ address }) => new URL(address, location.origin).pathname === test.path)
      );
      expect(path.tag?.role).toBe("press");
      expect(Boolean(activePanel(test.tab)?.querySelector(loadingSelector))).toBe(true);
      await act(async () => {
        test.held.resolve(await answer(new URL(path.address, location.origin)));
      });
      await until(`the ${test.tab} fixture payload to draw with no loading status`, () => {
        const panel = activePanel(test.tab);
        return (
          panel?.textContent?.includes(test.payload) === true &&
          !panel.querySelector(loadingSelector)
        );
      });
    }
    view.unmount();
  }
);

test("a 503 followed by a lost response preserves role and increments every attempt", async () => {
  let attempt = 0;
  const firstAddress = activityAddress(experimentFirstRead.read(short));
  hold = (url) => {
    if (`${url.pathname}${url.search}` !== firstAddress) return undefined;
    attempt++;
    if (attempt === 1)
      return Promise.resolve(
        Response.json(
          { error: { code: "busy", message: "Fixture read busy" } },
          { status: 503, headers: { "Retry-After": "1" } }
        )
      );
    if (attempt === 2) return Promise.reject(new TypeError("Fixture lost the response"));
    return undefined;
  };
  const view = open(experiment, short);
  await until(
    "the third attempt to draw the experiment",
    () => readPage(document, "experiment").state === "content"
  );
  expect(reads.filter(({ address }) => address === firstAddress).map(({ tag }) => tag)).toEqual(
    [1, 2, 3].map((attempt) => ({ role: "first", attempt, window: windowKey(short.window) }))
  );
  view.unmount();
});

test("returning to a drawn scope reads an uncached window with the window role", async () => {
  const frame = spyOn(globalThis, "requestAnimationFrame").mockReturnValue(1);
  try {
    const view = open(experiment, short);
    await until(
      "the first scope to draw",
      () => readPage(document, "experiment").state === "content"
    );
    view.change({ ...short, scope: { kind: "experiments", ids: ["other-sample"] } });
    await until(
      "the other scope to draw",
      () => readPage(document, "experiment").state === "content"
    );
    view.change(long);
    const read = await until("the uncached window read to start", () =>
      reads.find(({ address }) => address === activityAddress(experimentFirstRead.read(long)))
    );
    expect(read.tag?.role).toBe("window");
    await until(
      "the returned scope's window to draw",
      () => readPage(document, "experiment").contentWindow === windowKey(long.window)
    );
    view.unmount();
  } finally {
    frame.mockRestore();
  }
});

test.each([
  null,
  "role=unknown; attempt=1; window=24h",
  "role=first; attempt=0; window=24h",
  "role=first; attempt=1; window=2026-12-24T00:00:00Z/2026-12-23T00:00:00Z",
  "role=first; attempt=1; window=1/2",
])("a malformed read header gives no tag (%s)", (value) => {
  expect(parseReadTag(value)).toBeNull();
});
