import { afterAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Checkin } from "../../../../server/surfaces/overview/checkin/contract";
import { fixtureQuery, overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import type { Overview } from "../../../../server/surfaces/overview/contract";
import type { Coverage, Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { formatUtc } from "./present";

const { render, fireEvent, waitFor, within } = await registerDom("http://activity.test/");
// The components need the DOM globals that registerDom installs, so they load after them.
const surface = (await import("./index")).default;
const { OverviewFacts } = await import("./facts");

const fixture = await overviewFixture();
afterAll(() => fixture.close());

const windowStart = fixtureQuery.from;
const wait = { timeout: 10_000 };
const slow = 30_000;
const hidden = /Lower bound|recorded|read model|could not verify|selection|in normal running/i;
const claim = (state: Coverage["state"], detail: string | null): Coverage => ({
  source: "test",
  host: null,
  through: state === "unknown" ? null : fixtureQuery.to,
  state,
  detail,
});

type Mount = {
  scope?: Selection["scope"];
  window?: Selection["window"];
  overview?: (body: Overview) => Overview;
  checkin?: (body: Checkin) => Checkin;
  hold?: (url: URL) => Promise<void> | undefined;
  fail?: (url: URL) => string | undefined;
};

function mount({
  scope = { kind: "roots", roots: ["DEMO-1"] },
  window = { from: fixtureQuery.from, to: fixtureQuery.to },
  ...edits
}: Mount = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const realFetch = globalThis.fetch;
  const reads: URL[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(
      typeof input === "string" ? input : input.toString(),
      "http://activity.test"
    );
    reads.push(url);
    await edits.hold?.(url);
    const message = edits.fail?.(url);
    if (message !== undefined)
      return Response.json({ error: { code: "internal", message } }, { status: 500 });
    const result = await fixture.get(url.pathname, {
      root: null,
      ...Object.fromEntries(url.searchParams),
    });
    let body = result.body;
    if (result.status === 200 && url.pathname === "/api/overview" && edits.overview)
      body = edits.overview(body as Overview);
    if (result.status === 200 && url.pathname === "/api/overview/checkin" && edits.checkin)
      body = edits.checkin(body as Checkin);
    return Response.json(body, { status: result.status });
  }) as typeof fetch;
  const mounted = render(
    <QueryClientProvider client={client}>
      <surface.Component
        selection={{ scope, window }}
        queryParameters={new URLSearchParams()}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
  const row = () => {
    const found = mounted.container.querySelector<HTMLElement>("[data-overview-facts]");
    if (!found) throw new Error("No counts line");
    return found;
  };
  const line = () => row().querySelector("[data-counts-line]")?.textContent ?? null;
  const factElement = (id: string) => {
    const found = row().querySelector<HTMLElement>(`[data-fact="${id}"]`);
    if (!found) throw new Error(`No count ${id}`);
    return found;
  };
  const fact = (id: string) => {
    const found = factElement(id);
    return { state: found.getAttribute("data-fact-state"), text: found.textContent ?? "" };
  };
  const mark = () => within(row()).queryByRole("button", { name: "What the counts miss" });
  const gaps = async () => {
    const button = mark();
    if (!button) throw new Error("No mark opens the gaps");
    fireEvent.click(button);
    const list = await waitFor(() => {
      const found = document.querySelector<HTMLElement>("[data-gaps]");
      if (!found) throw new Error("The gaps did not open");
      return found;
    }, wait);
    return [...list.querySelectorAll("[data-gap]")].map((item) => [
      item.getAttribute("data-gap"),
      item.textContent,
    ]);
  };
  return {
    container: mounted.container,
    reads,
    row,
    line,
    fact,
    factElement,
    mark,
    gaps,
    ready: () =>
      waitFor(() => expect(row().getAttribute("data-overview-facts")).toBe("ready"), wait),
    close() {
      mounted.unmount();
      globalThis.fetch = realFetch;
      client.clear();
    },
  };
}

test(
  "the line reads the check-in from the window's start and states each gap once behind its mark",
  async () => {
    const view = mount();
    try {
      await view.ready();
      expect(view.line()).toBe(
        "5 issues, 1 finished today · 1+ open pull request, 1+ merged today · 2 agents at work ?"
      );
      expect(view.fact("issues")).toEqual({ state: "complete", text: "5 issues" });
      expect(view.fact("merged")).toEqual({ state: "partial", text: "1+ merged today" });
      const overview = view.reads.find(({ pathname }) => pathname === "/api/overview");
      const checkin = view.reads.find(({ pathname }) => pathname === "/api/overview/checkin");
      expect(overview?.searchParams.get("root")).toBe("DEMO-1");
      expect(checkin?.searchParams.get("root")).toBe("DEMO-1");
      expect(checkin?.searchParams.get("since")).toBe(windowStart);
      expect(checkin?.searchParams.get("from")).toBe(fixtureQuery.from);
      expect(checkin?.searchParams.get("to")).toBe(fixtureQuery.to);
      expect(checkin?.searchParams.get("generation")).toBe(fixture.generation());
      expect(checkin?.searchParams.get("observedAt")).toBeNull();
      expect(await view.gaps()).toEqual([
        ["openPulls merged", "open pull requests, merged: some merge credits may be missing"],
        ["production", "in production: current deploys not known"],
      ]);
      const popup = document.querySelector("[data-gaps]")?.textContent ?? "";
      expect(`${view.row().textContent} ${popup}`).not.toMatch(hidden);
      expect(view.row().querySelector("[role=alert]")).toBeNull();
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "the line shows for a project and for all projects, each read for its own scope",
  async () => {
    for (const [scope, name, value] of [
      [{ kind: "project", project: "DEMO" }, "project", "DEMO"],
      [{ kind: "all" }, "scope", "all"],
    ] as const) {
      const view = mount({ scope });
      try {
        await view.ready();
        expect(view.fact("issues").text).toBe("5 issues");
        const checkin = view.reads.find(({ pathname }) => pathname === "/api/overview/checkin");
        expect(checkin?.searchParams.get(name)).toBe(value);
        expect(checkin?.searchParams.get("root")).toBeNull();
        expect(checkin?.searchParams.get("since")).toBe(windowStart);
      } finally {
        view.close();
      }
    }
  },
  slow
);

test(
  "a partial count ends in a plus and its gap stands behind the mark, in a few words",
  async () => {
    const issuesGap = "DEMO-7 and DEMO-8 have no retained snapshot.";
    const sessionsGap =
      "The count can miss sessions on hosts whose agent records are not complete. beta: agent records read through 23 Dec 19:00 UTC.";
    const finishedGap = "The check-in data of this window is read through 23 Dec 20:00 UTC.";
    const view = mount({
      overview: (body) => ({
        ...body,
        claims: { issues: claim("partial", issuesGap), sessions: claim("partial", sessionsGap) },
      }),
      checkin: (body) => ({
        ...body,
        claims: { ...body.claims, finished: claim("partial", finishedGap) },
      }),
    });
    try {
      await view.ready();
      expect(view.fact("issues")).toEqual({ state: "partial", text: "5+ issues" });
      expect(view.fact("sessions")).toEqual({ state: "partial", text: "2+ agents at work" });
      expect(view.fact("finished")).toEqual({ state: "partial", text: "1+ finished today" });
      expect(view.line()).not.toContain("snapshot");
      const gaps = await view.gaps();
      expect(gaps).toContainEqual(["issues", `issues: ${issuesGap}`]);
      expect(gaps).toContainEqual(["finished", `finished: ${finishedGap}`]);
      expect(gaps).toContainEqual([
        "sessions",
        "agents at work: host beta read to 23 Dec 19:00 UTC",
      ]);
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "an unknown count is its name with a question mark, never 0, and its reason stands behind the mark",
  async () => {
    const view = mount({
      overview: (body) => ({
        ...body,
        activity: { issues: 0, linkedSessions: null },
        claims: {
          issues: claim("unknown", "No issue snapshot proves which issues this root holds."),
          sessions: claim("partial", "No session periods are ready."),
        },
      }),
      checkin: (body) => ({
        ...body,
        counts: body.counts && { ...body.counts, finished: 0 },
        claims: {
          ...body.claims,
          finished: claim("unknown", "The check-in data is not ready: its refresh failed."),
        },
      }),
    });
    try {
      await view.ready();
      expect(view.fact("issues")).toEqual({ state: "unknown", text: "issues ?" });
      expect(view.fact("sessions")).toEqual({ state: "unknown", text: "agents at work ?" });
      expect(view.fact("finished")).toEqual({ state: "unknown", text: "finished today ?" });
      expect(view.line()).not.toContain("refresh failed");
      expect(within(view.factElement("finished")).queryByRole("button")).toBeNull();
      const gaps = await view.gaps();
      expect(gaps).toContainEqual([
        "issues",
        "issues: No issue snapshot proves which issues this root holds.",
      ]);
      expect(gaps).toContainEqual(["sessions", "agents at work: No session periods are ready."]);
      expect(gaps).toContainEqual([
        "finished",
        "finished: The check-in data is not ready: its refresh failed.",
      ]);
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "the finished count opens the issues that reached done",
  async () => {
    const issue = (key: string, done: boolean) => ({
      key,
      title: `Example ${key}`,
      href: `dispatch://${key}`,
      done,
      merges: done ? 0 : 1,
      newestMerge: null,
      pulls: [],
      openByReason: [],
      agentMs: null,
    });
    const view = mount({
      checkin: (body) => ({
        ...body,
        counts: body.counts && { ...body.counts, finished: 4 },
        doneByIssue: {
          total: 5,
          rows: [issue("DEMO-3", true), issue("DEMO-4", false), issue("DEMO-5", true)],
        },
      }),
    });
    try {
      await view.ready();
      expect(view.fact("finished")).toEqual({ state: "complete", text: "4 finished today" });
      expect(document.querySelector("[data-finished-issues]")).toBeNull();
      fireEvent.click(
        within(view.factElement("finished")).getByRole("button", { name: "4 finished today" })
      );
      const list = await waitFor(() => {
        const found = document.querySelector<HTMLElement>("[data-finished-issues]");
        if (!found) throw new Error("The finished issues did not open");
        return found;
      }, wait);
      const links = within(list)
        .getAllByRole("link")
        .map((link) => [link.textContent, link.getAttribute("href")]);
      expect(links).toEqual([
        ["DEMO-3 Example DEMO-3", "dispatch://DEMO-3"],
        ["DEMO-5 Example DEMO-5", "dispatch://DEMO-5"],
      ]);
      expect(list.parentElement?.textContent).toContain("and 2 more");
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "while the reads are pending, each count reads …",
  async () => {
    const overviewRead = Promise.withResolvers<void>();
    const checkinRead = Promise.withResolvers<void>();
    const view = mount({
      hold: ({ pathname }) =>
        pathname === "/api/overview"
          ? overviewRead.promise
          : pathname === "/api/overview/checkin"
            ? checkinRead.promise
            : undefined,
    });
    try {
      const row = view.row();
      expect(row.getAttribute("data-overview-facts")).toBe("loading");
      expect(row.getAttribute("aria-busy")).toBe("true");
      expect(view.line()).toBe(
        "… issues, … finished today · … open pull requests, … merged today · … agents at work"
      );
      expect(view.mark()).toBeNull();
      overviewRead.resolve();
      await waitFor(() => expect(view.fact("issues").text).toBe("5 issues"), wait);
      expect(view.line()).toBe(
        "5 issues, … finished today · … open pull requests, … merged today · 2 agents at work"
      );
      checkinRead.resolve();
      await view.ready();
      expect(view.fact("finished").text).toBe("1 finished today");
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a failed read leaves every count without a number, names the error once and reads again on Retry",
  async () => {
    let failing = true;
    const view = mount({
      fail: ({ pathname }) =>
        failing && pathname === "/api/overview" ? "The server is closed." : undefined,
    });
    try {
      const alert = await within(view.row()).findByRole("alert", undefined, wait);
      expect(alert.textContent).toContain("The server is closed.");
      expect(view.row().getAttribute("data-overview-facts")).toBe("failed");
      expect(view.line()).toBe(
        "issues ?, finished today ? · open pull requests ?, merged today ? · agents at work ?"
      );
      expect(view.mark()).toBeNull();
      expect(view.reads.some(({ pathname }) => pathname === "/api/overview/checkin")).toBe(false);
      failing = false;
      fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
      await view.ready();
      expect(view.fact("issues").text).toBe("5 issues");
      expect(within(view.row()).queryByRole("alert")).toBeNull();
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a failed check-in read keeps the issue and agent counts and leaves the other three without a number",
  async () => {
    const view = mount({
      fail: ({ pathname }) =>
        pathname === "/api/overview/checkin" ? "The check-in read failed." : undefined,
    });
    try {
      const alert = await within(view.row()).findByRole("alert", undefined, wait);
      expect(alert.textContent).toContain("The check-in read failed.");
      expect(view.line()).toBe(
        "5 issues, finished today ? · open pull requests ?, merged today ? · 2 agents at work"
      );
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a scope with no issues reads its proved 0",
  async () => {
    const view = mount({ scope: { kind: "roots", roots: ["DEMO-99"] } });
    try {
      await view.ready();
      expect(view.fact("issues")).toEqual({ state: "complete", text: "0 issues" });
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "pull requests of unknown state, merges not placed and hosts not read stand behind the mark",
  async () => {
    const sessionsGap =
      "The count can miss sessions on hosts whose agent records are not complete. beta: agent records read through 23 Dec 19:00 UTC.";
    const host = (name: string, through: string | null): Coverage => ({
      source: "transcripts",
      host: name,
      through,
      state: through === null ? "unknown" : "partial",
      detail: null,
    });
    const view = mount({
      overview: (body) => ({
        ...body,
        claims: { ...body.claims, sessions: claim("partial", sessionsGap) },
      }),
      checkin: (body) => ({
        ...body,
        claims: {
          ...body.claims,
          openPulls: claim("complete", null),
          production: claim("complete", null),
        },
        pullCounts: body.pullCounts && { ...body.pullCounts, unknown: 3 },
        production: {
          inProduction: 2,
          partly: 0,
          waiting: 0,
          notKnown: 1,
          reasons: [{ reason: "No deploy record names the merge commit", merges: 1 }],
          repositories: [],
          newestDeployAt: null,
        },
        coverage: [...body.coverage, host("beta", "2026-12-23T19:00:00.000Z"), host("gamma", null)],
      }),
    });
    try {
      await view.ready();
      expect(view.fact("openPulls")).toEqual({ state: "partial", text: "1+ open pull request" });
      expect(view.row().querySelector('[data-fact="production"]')).toBeNull();
      const gaps = await view.gaps();
      expect(gaps).toContainEqual(["openPulls", "open pull requests: 3 of unknown state"]);
      expect(gaps).toContainEqual(["production", "in production: 1 merge not placed"]);
      expect(gaps).toContainEqual([
        "sessions",
        "agents at work: host beta read to 23 Dec 19:00 UTC; host gamma not read",
      ]);
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a window that is not a day drops today from its counts and names the window behind the mark",
  async () => {
    const from = new Date(Date.parse(fixtureQuery.to) - 7 * 86_400_000).toISOString();
    const view = mount({ window: { from, to: fixtureQuery.to } });
    try {
      await view.ready();
      expect(view.line()).not.toContain("today");
      expect(view.fact("finished").text).toMatch(/^\d+\+? finished$/);
      expect(view.fact("merged").text).toMatch(/^\d+\+? merged$/);
      const checkin = view.reads.find(({ pathname }) => pathname === "/api/overview/checkin");
      expect(checkin?.searchParams.get("since")).toBe(from);
      expect(await view.gaps()).toContainEqual([
        "window",
        `finished, merged: ${formatUtc(from).replace(" UTC", "")} to ${formatUtc(fixtureQuery.to)}`,
      ]);
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "an observed time is read for both routes",
  async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const realFetch = globalThis.fetch;
    const reads: URL[] = [];
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = new URL(
        typeof input === "string" ? input : input.toString(),
        "http://activity.test"
      );
      reads.push(url);
      const result = await fixture.get(url.pathname, {
        root: null,
        ...Object.fromEntries(url.searchParams),
      });
      return Response.json(result.body, { status: result.status });
    }) as typeof fetch;
    const observedAt = fixtureQuery.to;
    const mounted = render(
      <QueryClientProvider client={client}>
        <surface.Component
          selection={{
            scope: { kind: "roots", roots: ["DEMO-1"] },
            window: { from: fixtureQuery.from, to: fixtureQuery.to },
          }}
          queryParameters={new URLSearchParams({ observedAt })}
          setQueryParameters={() => undefined}
          setSelection={() => undefined}
          onWindowRead={() => undefined}
          ask={() => undefined}
        />
      </QueryClientProvider>
    );
    try {
      await waitFor(() => {
        const read = reads.find(({ pathname }) => pathname === "/api/overview/checkin");
        expect(read?.searchParams.get("observedAt")).toBe(observedAt);
      }, wait);
      const overview = reads.find(({ pathname }) => pathname === "/api/overview");
      expect(overview?.searchParams.get("observedAt")).toBe(observedAt);
    } finally {
      mounted.unmount();
      globalThis.fetch = realFetch;
      client.clear();
    }
  },
  slow
);

test(
  "an experiments selection shows no counts line and reads neither count route",
  async () => {
    const view = mount({ scope: { kind: "experiments", ids: ["case-one"] } });
    try {
      await waitFor(() => {
        if (!view.container.querySelector("[data-overview-ready]"))
          throw new Error("The page did not settle");
      }, wait);
      expect(view.container.querySelector("[data-overview-facts]")).toBeNull();
      const counts = view.reads.filter(({ pathname }) =>
        ["/api/overview", "/api/overview/checkin"].includes(pathname)
      );
      expect(counts).toEqual([]);
    } finally {
      view.close();
    }
  },
  slow
);

test("a gap that several counts share is stated once, naming each count it affects", async () => {
  const shared = "6 issues have a parent outside this scope";
  const fact = (id: string, words: string, value: number | null, gaps: string[]) => ({
    id,
    name: [words, words] as const,
    label: words,
    value,
    partial: gaps.length > 0,
    gaps,
  });
  const { container } = render(
    <OverviewFacts
      facts={[
        fact("issues", "issues", 11, [shared]),
        fact("merged", "merged today", 2, ["some merge credits may be missing", shared]),
        fact("openPulls", "open pull requests", 4, []),
        fact("sessions", "agents at work", null, [shared, "host beta not read"]),
      ]}
    />
  );
  expect(container.querySelector("[data-counts-line]")?.textContent).toBe(
    "11+ issues · 4 open pull requests, 2+ merged today · agents at work ? ?"
  );
  fireEvent.click(within(container).getByRole("button", { name: "What the counts miss" }));
  const list = await waitFor(() => {
    const found = document.querySelector<HTMLElement>("[data-gaps]");
    if (!found) throw new Error("The gaps did not open");
    return found;
  }, wait);
  const items = [...list.querySelectorAll("[data-gap]")].map((item) => item.textContent);
  expect(items).toEqual([
    `issues, merged today, agents at work: ${shared}`,
    "merged today: some merge credits may be missing",
    "agents at work: host beta not read",
  ]);
  expect(list.textContent?.split(shared).length).toBe(2);
});
