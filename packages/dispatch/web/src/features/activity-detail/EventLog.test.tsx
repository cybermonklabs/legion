import { afterEach, expect, type Mock, mock, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { EventLog } from "./EventLog";
import type { LogEntry, LogMore } from "./event-log-model";

const EMPTY = "No events in these days.";
const MINUTE = 60_000;
const NEWEST = Date.parse("2026-12-30T06:12:00Z");
const originalMatchMedia = window.matchMedia;

afterEach(() => {
  window.matchMedia = originalMatchMedia;
});

function entry(id: string, at: string, fields: Partial<LogEntry> = {}): LogEntry {
  return {
    at,
    author: "architect-1",
    id,
    kind: "comment.created",
    person: false,
    who: { label: "architect" },
    words: { text: `words of ${id}`, tone: "plain" },
    ...fields,
  };
}

function minutesBack(count: number): LogEntry[] {
  return Array.from({ length: count }, (_, index) =>
    entry(`e${index}`, new Date(NEWEST - index * MINUTE).toISOString())
  );
}

function shownRows(container: HTMLElement): Element[] {
  return [...container.querySelectorAll("[data-event-id]")].filter(
    (row) => row.closest("details") === null
  );
}

function phoneWidth(): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => false,
      matches: query === "(max-width: 719px)",
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

function more(
  fields: Partial<Pick<LogMore, "busy" | "failed">> = {}
): LogMore & { readonly onMore: Mock<() => void> } {
  return { busy: false, failed: false, onMore: mock(() => {}), ...fields };
}

test("day headings follow the entries newest first, one for each UTC day", () => {
  const { container } = render(
    <EventLog
      empty={EMPTY}
      entries={[
        entry("a", "2026-12-30T05:37:00Z"),
        entry("b", "2026-12-30T00:10:00Z"),
        entry("c", "2026-12-29T23:50:00Z"),
        entry("d", "2026-12-28T12:00:00Z"),
      ]}
    />
  );
  const headings = screen.getAllByRole("heading", { level: 3 });
  expect(headings.map((heading) => heading.textContent)).toEqual([
    "Wed 30 Dec",
    "Tue 29 Dec",
    "Mon 28 Dec",
  ]);
  const wednesday = headings[0]?.parentElement;
  expect(
    [...(wednesday?.querySelectorAll("[data-event-id]") ?? [])].map((row) =>
      row.getAttribute("data-event-id")
    )
  ).toEqual(["a", "b"]);
  expect(container.querySelector('[data-event-id="a"] time')?.textContent).toBe("05:37");
  expect(container.querySelector('[data-event-id="b"] time')?.textContent).toBe("00:10");
});

test("a run of one kind by one author on one day is one row, and comments never fold", () => {
  const approval = (id: string, at: string, author = "sami") =>
    entry(id, at, {
      author,
      kind: "artifact.approved",
      person: true,
      who: { label: author },
      words: { text: `approved a document: ${id}.md`, tone: "done" },
    });
  const claim = (id: string, at: string) =>
    entry(id, at, { kind: "issue.claimed", words: { text: "claimed the issue", tone: "plain" } });
  const result = (id: string, at: string) =>
    entry(id, at, {
      kind: "result.recorded",
      words: { text: "result: tester successor fail", tone: "bad" },
    });
  const comment = (id: string, at: string) =>
    entry(id, at, { words: { text: "Still working on it", tone: "plain" } });
  const { container } = render(
    <EventLog
      empty={EMPTY}
      entries={[
        approval("p3", "2026-12-30T05:30:00Z"),
        approval("p2", "2026-12-30T05:20:00Z"),
        approval("p1", "2026-12-30T05:10:00Z"),
        approval("q1", "2026-12-30T05:05:00Z", "tewaro"),
        claim("k2", "2026-12-30T04:00:00Z"),
        claim("k1", "2026-12-30T03:00:00Z"),
        result("r2", "2026-12-30T02:00:00Z"),
        result("r1", "2026-12-30T01:00:00Z"),
        comment("c3", "2026-12-30T00:30:00Z"),
        comment("c2", "2026-12-30T00:20:00Z"),
        comment("c1", "2026-12-30T00:10:00Z"),
        approval("p0", "2026-12-29T23:00:00Z"),
      ]}
    />
  );
  const rowWords = shownRows(container).map((row) => [
    row.getAttribute("data-event-id"),
    within(row as HTMLElement).getByRole("button").textContent,
  ]);
  expect(rowWords).toEqual([
    ["p3", "approved 3 documents"],
    ["q1", "approved a document: q1.md"],
    ["k2", "claimed the issue ×2"],
    ["r2", "result: tester successor fail ×2"],
    ["c3", "Still working on it"],
    ["c2", "Still working on it"],
    ["c1", "Still working on it"],
    ["p0", "approved a document: p0.md"],
  ]);
});

test("an open group shows each folded event with its time, and role changes of one minute keep their words", async () => {
  const user = userEvent.setup();
  const approval = (id: string, at: string) =>
    entry(id, at, {
      author: "sami",
      kind: "artifact.approved",
      person: true,
      who: { label: "sami" },
      words: { text: `approved a document: ${id}.md`, tone: "done" },
    });
  const holders = (id: string, at: string, roles: string) =>
    entry(id, at, {
      author: "Legion",
      kind: "issue.role_holders_changed",
      who: { label: "Legion" },
      words: { text: `now held by ${roles}`, tone: "plain" },
    });
  const { container } = render(
    <EventLog
      empty={EMPTY}
      entries={[
        approval("spec", "2026-12-30T05:30:00Z"),
        approval("plan", "2026-12-30T05:20:00Z"),
        holders("h2", "2026-12-30T04:00:40Z", "reviewer"),
        holders("h1", "2026-12-30T04:00:10Z", "tester"),
      ]}
    />
  );
  const rows = shownRows(container);
  expect(rows.map((row) => row.getAttribute("data-event-id"))).toEqual(["spec", "h2"]);
  expect(within(rows[1] as HTMLElement).getByRole("button").textContent).toBe(
    "now held by reviewer; now held by tester"
  );
  await user.click(within(rows[0] as HTMLElement).getByRole("button"));
  expect(within(rows[0] as HTMLElement).getByRole("button").textContent).toBe(
    "05:30 approved a document: spec.md05:20 approved a document: plan.md"
  );
});

test("31 rows show the newest 30 and fold the oldest into one line with its time", () => {
  const { container } = render(<EventLog empty={EMPTY} entries={minutesBack(31)} />);
  expect(shownRows(container)).toHaveLength(30);
  expect(container.querySelector("details summary")?.textContent).toBe(
    "1 older event · to 30 Dec 05:42"
  );
  expect(container.querySelector("details [data-event-id]")?.getAttribute("data-event-id")).toBe(
    "e30"
  );
});

test("the fold counts the events in its folded groups, not the groups", () => {
  const approvals = Array.from({ length: 3 }, (_, index) =>
    entry(`a${index}`, new Date(NEWEST - (30 + index) * MINUTE).toISOString(), {
      kind: "artifact.approved",
      words: { text: `approved a document: doc-${index}.md`, tone: "plain" },
    })
  );
  const { container } = render(
    <EventLog empty={EMPTY} entries={[...minutesBack(30), ...approvals]} />
  );
  expect(shownRows(container)).toHaveLength(30);
  expect(container.querySelector("details summary")?.textContent).toMatch(/^3 older events · /u);
});

test("a phone shows the newest 15 rows before the fold", () => {
  phoneWidth();
  const { container } = render(<EventLog empty={EMPTY} entries={minutesBack(31)} />);
  expect(shownRows(container)).toHaveLength(15);
  expect(container.querySelector("details summary")?.textContent).toBe(
    "16 older events · to 30 Dec 05:42"
  );
});

test("a click or Enter on a row shows its whole text in place, and again gives one line back", async () => {
  const user = userEvent.setup();
  const words = "A long comment that the row cuts to one line until the reader opens it";
  render(
    <EventLog
      empty={EMPTY}
      entries={[entry("a", "2026-12-30T05:37:00Z", { words: { text: words, tone: "bad" } })]}
    />
  );
  const row = screen.getByRole("button", { name: words });
  expect(row.getAttribute("aria-expanded")).toBe("false");
  expect(screen.getByTitle(words).className).toContain("truncate");
  await user.click(row);
  expect(row.getAttribute("aria-expanded")).toBe("true");
  expect(screen.queryByTitle(words)).toBeNull();
  expect(within(row).getByText(words).className).not.toContain("truncate");
  await user.click(row);
  expect(row.getAttribute("aria-expanded")).toBe("false");
  row.focus();
  await user.keyboard("{Enter}");
  expect(row.getAttribute("aria-expanded")).toBe("true");
});

test("who is bold for a person, carries its title, and a link to an agent's page still works", async () => {
  const user = userEvent.setup();
  render(
    <MemoryRouter
      future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
      initialEntries={["/activity/issues/OSSV-472"]}
    >
      <Routes>
        <Route
          element={
            <EventLog
              empty={EMPTY}
              entries={[
                entry("a", "2026-12-30T05:37:00Z", {
                  author: "sami",
                  person: true,
                  who: { label: "sami", title: "sami@theorem.dev" },
                }),
                entry("b", "2026-12-30T05:30:00Z", {
                  who: {
                    label: "architect",
                    title: "OSSV-472 architect",
                    to: "/activity/sessions/s-1",
                  },
                }),
              ]}
            />
          }
          path="/activity/issues/:key"
        />
        <Route element={<p>The architect's page</p>} path="/activity/sessions/:id" />
      </Routes>
    </MemoryRouter>
  );
  expect(screen.getByTitle("sami@theorem.dev").className).toContain("font-semibold");
  expect(screen.getByTitle("OSSV-472 architect").className).not.toContain("font-semibold");
  await user.click(screen.getByRole("link", { name: "architect" }));
  expect(screen.getByText("The architect's page")).toBeTruthy();
});

test("with older pages on the server, the fold counts the rows loaded and ends with a button that loads them", async () => {
  const user = userEvent.setup();
  const older = more();
  const { container } = render(<EventLog empty={EMPTY} entries={minutesBack(31)} more={older} />);
  expect(container.querySelector("details summary")?.textContent).toBe(
    "1 older event loaded · to 30 Dec 05:42"
  );
  const load = screen.getByRole("button", { name: "Show older events" });
  expect(load.closest("details")).not.toBeNull();
  await user.click(load);
  expect(older.onMore).toHaveBeenCalledTimes(1);
});

test("a short list with older pages still offers the button, with no fold", () => {
  const { container } = render(<EventLog empty={EMPTY} entries={minutesBack(2)} more={more()} />);
  expect(container.querySelector("details")).toBeNull();
  expect(screen.getByRole("button", { name: "Show older events" })).toBeTruthy();
});

test("a failed load offers a retry, and a load in flight waits", async () => {
  const user = userEvent.setup();
  const failed = more({ failed: true });
  const { rerender } = render(<EventLog empty={EMPTY} entries={minutesBack(2)} more={failed} />);
  expect(screen.getByText("Could not load them.")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Try again" }));
  expect(failed.onMore).toHaveBeenCalledTimes(1);
  const busy = more({ busy: true, failed: true });
  rerender(<EventLog empty={EMPTY} entries={minutesBack(2)} more={busy} />);
  expect(screen.queryByText("Could not load them.")).toBeNull();
  const waiting = screen.getByRole("button", { name: "Loading…" });
  expect(waiting.getAttribute("aria-disabled")).toBe("true");
  await user.click(waiting);
  expect(busy.onMore).not.toHaveBeenCalled();
});

test("the empty words show when no entry is left", () => {
  const { container } = render(<EventLog empty={EMPTY} entries={[]} />);
  expect(screen.getByText(EMPTY)).toBeTruthy();
  expect(container.querySelector("[data-event-id]")).toBeNull();
});
