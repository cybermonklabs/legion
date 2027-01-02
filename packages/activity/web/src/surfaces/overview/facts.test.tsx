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

// One published read model serves every test; each test edits the response bodies it reads.
const fixture = await overviewFixture();
afterAll(() => fixture.close());

const windowStart = fixtureQuery.from;
// The fixture reads the real routes; a loaded machine can take seconds to answer them.
const wait = { timeout: 10_000 };
const slow = 30_000;
const claim = (state: Coverage["state"], detail: string | null): Coverage => ({
  source: "test",
  host: null,
  through: state === "unknown" ? null : fixtureQuery.to,
  state,
  detail,
});

type Mount = {
  scope?: Selection["scope"];
  overview?: (body: Overview) => Overview;
  checkin?: (body: Checkin) => Checkin;
  /** A read whose answer waits for the promise this returns. */
  hold?: (url: URL) => Promise<void> | undefined;
  /** The message of the error a read answers with, or undefined to read the fixture. */
  fail?: (url: URL) => string | undefined;
};

function mount({ scope = { kind: "roots", roots: ["DEMO-1"] }, ...edits }: Mount = {}) {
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
    // The fixture adds its default root unless the query names one; the page names its own scope.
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
        selection={{ scope, window: { from: fixtureQuery.from, to: fixtureQuery.to } }}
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
    if (!found) throw new Error("No counts row");
    return found;
  };
  const factElement = (id: string) => {
    const found = row().querySelector<HTMLElement>(`[data-fact="${id}"]`);
    if (!found) throw new Error(`No fact ${id}`);
    return found;
  };
  // Plain values only: a failed match prints this object, and a DOM node in it would print the
  // whole document.
  const fact = (id: string) => {
    const found = factElement(id);
    return {
      state: found.getAttribute("data-fact-state"),
      value: found.querySelector("[data-fact-value]")?.textContent ?? null,
      reason: found.querySelector("[data-fact-reason]")?.textContent ?? null,
      text: found.textContent ?? "",
    };
  };
  return {
    container: mounted.container,
    reads,
    row,
    fact,
    factElement,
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
  "the counts row reads the check-in from the window's start and shows each complete count alone",
  async () => {
    const view = mount();
    try {
      await view.ready();
      expect(view.fact("issues")).toMatchObject({ state: "complete", value: "5", reason: null });
      expect(view.fact("sessions")).toMatchObject({ state: "complete", value: "2", reason: null });
      expect(view.fact("finished")).toMatchObject({ state: "complete", value: "1", reason: null });
      // Each label says what its fact counts.
      const labels = [...view.row().querySelectorAll("dt")].map((term) => term.textContent);
      expect(labels).toEqual([
        "Issues in scope",
        "Issues finished in the window",
        "Pull requests merged in the window",
        "Open pull requests",
        "Merges running in production",
        "Sessions linked to these issues",
      ]);
      // The row states the window its counts cover.
      expect(view.row().querySelector("h2")?.textContent).toBe(
        "Counts for 22 Dec 21:00 to 23 Dec 21:00 UTC"
      );
      const overview = view.reads.find(({ pathname }) => pathname === "/api/overview");
      const checkin = view.reads.find(({ pathname }) => pathname === "/api/overview/checkin");
      expect(overview?.searchParams.get("root")).toBe("DEMO-1");
      expect(checkin?.searchParams.get("root")).toBe("DEMO-1");
      expect(checkin?.searchParams.get("since")).toBe(windowStart);
      expect(checkin?.searchParams.get("from")).toBe(fixtureQuery.from);
      expect(checkin?.searchParams.get("to")).toBe(fixtureQuery.to);
      expect(checkin?.searchParams.get("generation")).toBe(fixture.generation());
      // The fixture's own partial and unknown claims: the credit gap that the merged and open
      // pull request counts share stands once under the row, naming both.
      expect(view.fact("merged")).toMatchObject({ state: "gap", value: "1", reason: null });
      expect(view.fact("merged").text).toContain("Lower bound");
      const credit = [...view.row().querySelectorAll("[data-shared-gap]")].filter((gap) =>
        gap.textContent?.includes(
          "The store could not verify that it has every pull request credit."
        )
      );
      expect(credit.map((gap) => gap.getAttribute("data-shared-gap"))).toEqual([
        "merged openPulls",
      ]);
      expect(view.fact("production")).toMatchObject({
        state: "not-ready",
        value: "Not ready",
        reason: "the store could not verify the current deployments",
      });
      expect(view.row().querySelector("[role=alert]")).toBeNull();
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "the counts row shows for a project and for all projects, each read for its own scope",
  async () => {
    for (const [scope, name, value] of [
      [{ kind: "project", project: "DEMO" }, "project", "DEMO"],
      [{ kind: "all" }, "scope", "all"],
    ] as const) {
      const view = mount({ scope });
      try {
        await view.ready();
        expect(view.fact("issues").value).toBe("5");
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
  "a partial count shows its number with the claim's gap beside it",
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
      expect(view.fact("issues")).toMatchObject({ state: "gap", value: "5", reason: issuesGap });
      expect(view.fact("sessions")).toMatchObject({
        state: "gap",
        value: "2",
        reason: sessionsGap,
      });
      expect(view.fact("finished")).toMatchObject({
        state: "gap",
        value: "1",
        reason: finishedGap,
      });
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "an unknown count says Not ready with the claim's reason and never shows 0",
  async () => {
    const view = mount({
      overview: (body) => ({
        ...body,
        // A count the claim does not allow, as a broken server might send it, is not shown.
        activity: { issues: 0, linkedSessions: null },
        claims: {
          issues: claim("unknown", "No issue snapshot proves which issues this root holds."),
          // A partial claim with no count is not ready either.
          sessions: claim("partial", "The read model has no session periods for these issues."),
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
      const expected = {
        issues: "No issue snapshot proves which issues this root holds.",
        sessions: "The read model has no session periods for these issues.",
        finished: "The check-in data is not ready: its refresh failed.",
      };
      for (const [id, reason] of Object.entries(expected)) {
        const fact = view.fact(id);
        expect([id, fact.state, fact.value, fact.reason]).toEqual([
          id,
          "not-ready",
          "Not ready",
          reason,
        ]);
        expect(fact.text).not.toMatch(/\d/);
      }
      // An unknown count has nothing to list.
      expect(within(view.factElement("finished")).queryByRole("button")).toBeNull();
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "the finished issues open from their fact and list only the issues that reached done",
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
        // A tree that only had a merge is a row too; the check-in holds 5 rows in all.
        doneByIssue: {
          total: 5,
          rows: [issue("DEMO-3", true), issue("DEMO-4", false), issue("DEMO-5", true)],
          next: "more",
        },
      }),
    });
    try {
      await view.ready();
      expect(view.fact("finished")).toMatchObject({ state: "complete", value: "4" });
      expect(document.querySelector("[data-finished-issues]")).toBeNull();
      fireEvent.click(
        within(view.factElement("finished")).getByRole("button", {
          name: "Details of Issues finished in the window",
        })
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
      expect(list.parentElement?.textContent).toContain("2 more finished issues are not listed.");
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "while the reads are pending, each count says it is loading",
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
      for (const id of ["issues", "finished", "merged", "openPulls", "production", "sessions"])
        expect([id, view.fact(id).value, view.fact(id).reason]).toEqual([
          id,
          "Not ready",
          "Loading…",
        ]);
      overviewRead.resolve();
      await waitFor(() => expect(view.fact("issues").value).toBe("5"), wait);
      expect(view.fact("sessions").value).toBe("2");
      for (const id of ["finished", "merged", "openPulls", "production"])
        expect([id, view.fact(id).reason]).toEqual([id, "Loading…"]);
      checkinRead.resolve();
      await view.ready();
      expect(view.fact("finished").value).toBe("1");
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a failed read says so in each count, names the error once and reads again on Retry",
  async () => {
    let failing = true;
    const view = mount({
      fail: ({ pathname }) =>
        failing && pathname === "/api/overview" ? "The read model is closed." : undefined,
    });
    try {
      const alert = await within(view.row()).findByRole("alert", undefined, wait);
      expect(alert.textContent).toContain("The read model is closed.");
      expect(view.row().getAttribute("data-overview-facts")).toBe("failed");
      for (const id of ["issues", "finished", "merged", "openPulls", "production", "sessions"])
        expect([id, view.fact(id).value, view.fact(id).reason]).toEqual([
          id,
          "Not ready",
          "The read failed.",
        ]);
      // The check-in needs the Overview's receipt, so it is not read after a failed Overview read.
      expect(view.reads.some(({ pathname }) => pathname === "/api/overview/checkin")).toBe(false);
      failing = false;
      fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
      await view.ready();
      expect(view.fact("issues").value).toBe("5");
      expect(within(view.row()).queryByRole("alert")).toBeNull();
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a failed check-in read keeps the issue and session counts and says so for the other four",
  async () => {
    const view = mount({
      fail: ({ pathname }) =>
        pathname === "/api/overview/checkin" ? "The check-in read failed." : undefined,
    });
    try {
      const alert = await within(view.row()).findByRole("alert", undefined, wait);
      expect(alert.textContent).toContain("The check-in read failed.");
      expect(view.fact("issues").value).toBe("5");
      expect(view.fact("sessions").value).toBe("2");
      for (const id of ["finished", "merged", "openPulls", "production"])
        expect([id, view.fact(id).value, view.fact(id).reason]).toEqual([
          id,
          "Not ready",
          "The read failed.",
        ]);
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "a scope with no issues says so beside its proved 0",
  async () => {
    const view = mount({ scope: { kind: "roots", roots: ["DEMO-99"] } });
    try {
      await view.ready();
      expect(view.fact("issues")).toMatchObject({
        value: "0",
        reason: "No issue is in this scope.",
      });
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "pull requests with no known state, merges not known in production and hosts with incomplete records stand beside their numbers",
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
    let pullsObservedAt = "";
    const view = mount({
      overview: (body) => ({
        ...body,
        claims: { ...body.claims, sessions: claim("partial", sessionsGap) },
      }),
      checkin: (body) => {
        pullsObservedAt = body.pullsObservedAt;
        return {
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
          coverage: [
            ...body.coverage,
            host("beta", "2026-12-23T19:00:00.000Z"),
            host("gamma", null),
          ],
        };
      },
    });
    try {
      await view.ready();
      expect(view.fact("openPulls")).toMatchObject({
        state: "gap",
        value: "1",
        reason: `3 more pull requests have no known state at ${formatUtc(pullsObservedAt)}.`,
      });
      expect(view.fact("production")).toMatchObject({
        state: "gap",
        value: "2",
        reason: "1 merge is not known: No deploy record names the merge commit (1).",
      });
      // The claim already names beta, so beta stands once; gamma, which it does not name, follows.
      expect(view.fact("sessions")).toMatchObject({
        state: "gap",
        value: "2",
        reason: `${sessionsGap} gamma: no agent records read.`,
      });
    } finally {
      view.close();
    }
  },
  slow
);

test(
  "an experiments selection shows no counts row and reads neither count route",
  async () => {
    const view = mount({ scope: { kind: "experiments", ids: ["case-one"] } });
    try {
      await within(view.container).findByText(
        "Stuck work is not known for this selection",
        undefined,
        wait
      );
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

test(
  "the facts row keeps any caller's facts: a number alone, a number with its gap, Not ready with its reason, and a detail",
  async () => {
    const { container } = render(
      <OverviewFacts
        facts={[
          { id: "proved", label: "Proofs checked", value: 1234, reason: null },
          { id: "lower", label: "Sessions recorded", value: 7, reason: "Host beta is behind." },
          { id: "open", label: "Proofs pending", value: null, reason: "The checker has not run." },
          {
            id: "listed",
            label: "Files changed",
            value: 2,
            reason: null,
            detail: <p data-listed="">a.v and b.v</p>,
          },
        ]}
      />
    );
    const shown = (id: string) => {
      const fact = container.querySelector(`[data-fact="${id}"]`);
      return [
        fact?.getAttribute("data-fact-state"),
        fact?.querySelector("dt")?.textContent,
        fact?.querySelector("[data-fact-value]")?.textContent,
        fact?.querySelector("[data-fact-reason]")?.textContent ?? null,
      ];
    };
    expect(shown("proved")).toEqual(["complete", "Proofs checked", "1,234", null]);
    expect(shown("lower")).toEqual(["gap", "Sessions recorded", "7", "Host beta is behind."]);
    expect(shown("open")).toEqual([
      "not-ready",
      "Proofs pending",
      "Not ready",
      "The checker has not run.",
    ]);
    fireEvent.click(within(container).getByRole("button", { name: "Details of Files changed" }));
    await waitFor(
      () => expect(document.querySelector("[data-listed]")?.textContent).toBe("a.v and b.v"),
      wait
    );
    const empty = render(<OverviewFacts facts={[]} />);
    expect(empty.container.textContent).toBe("No counts to show.");
  },
  slow
);

// Fails if a gap that several counts share repeats beside each number, if a count's own gap
// leaves its number, or if a Not ready count loses its reason.
test("a gap that several counts share stands once under the row and names the counts it affects", () => {
  const shared = "6 issues have a parent outside this selection. Activity cannot verify them.";
  const { container } = render(
    <OverviewFacts
      facts={[
        { id: "issues", label: "Issues in scope", value: 11, reason: shared },
        {
          id: "merged",
          label: "Pull requests merged",
          value: 2,
          reason: `The store could not verify every credit. ${shared}`,
        },
        { id: "alone", label: "Checks passed", value: 4, reason: null },
        { id: "waiting", label: "Proofs graded", value: null, reason: shared },
      ]}
    />
  );
  const own = (id: string) =>
    container.querySelector(`[data-fact="${id}"] [data-fact-reason]`)?.textContent ?? null;
  const lowered = (id: string) =>
    container.querySelector(`[data-fact="${id}"] [data-lower-bound]`) !== null;
  const gaps = [...container.querySelectorAll("[data-shared-gap]")].map((gap) => gap.textContent);
  expect(gaps).toEqual([`Lower bound for Issues in scope, Pull requests merged: ${shared}`]);
  expect(own("issues")).toBeNull();
  expect(own("merged")).toBe("The store could not verify every credit.");
  expect([lowered("issues"), lowered("merged"), lowered("alone"), lowered("waiting")]).toEqual([
    true,
    true,
    false,
    false,
  ]);
  expect(own("waiting")).toBe(shared);
  expect(container.textContent?.split("6 issues have a parent outside").length).toBe(3);
});
