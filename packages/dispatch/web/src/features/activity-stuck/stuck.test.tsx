import { expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ACTIVITY_MAX_WINDOW_MS } from "../activity-shell/activity-address";
import { ActivityStuckPage } from "./ActivityStuckPage";
import type { ActivityStuckAnswer } from "./stuck-answer";
import { STUCK_ANSWER } from "./stuck-fixture";
import { stuckActivityQuery } from "./stuck-read";

const ADDRESS =
  "/activity?project=DEMO&root=DEMO-2&from=2027-01-01T05%3A00%3A00.000Z&to=2027-01-02T05%3A00%3A00.000Z";

function answerStuck(answer: ActivityStuckAnswer, asked: URL[] = []) {
  answerRequests(
    http.get("/api/v2/activity", ({ request }) => {
      asked.push(new URL(request.url));
      return Response.json(answer);
    })
  );
  return asked;
}

function mount(address = ADDRESS) {
  return renderWithQueries(
    <MemoryRouter initialEntries={[address]}>
      <ActivityStuckPage />
    </MemoryRouter>
  );
}

test("the list shows the recorded stuck work, and reads the activity route once for the scope", async () => {
  const asked = answerStuck(STUCK_ANSWER);
  mount();
  const table = await screen.findByRole("table", { name: "Stuck work" });
  expect(within(table).getByRole("link", { name: "DEMO-2" })).toBeTruthy();
  expect(within(table).getByRole("link", { name: "Blocked by DEMO-9" }).getAttribute("href")).toBe(
    "/issues/DEMO-9"
  );
  expect(asked).toHaveLength(1);
  const query = asked[0]?.searchParams;
  expect(query?.get("project")).toBe("DEMO");
  expect(query?.get("root")).toBe("DEMO-2");
  expect(query?.get("by")).toBe("issue");
  expect(query?.get("state")).toBe("stuck");
  expect(query?.get("from")).toBe("2027-01-01T05:00:00.000Z");
  expect(query?.get("to")).toBe("2027-01-02T05:00:00.000Z");
});

test("the page asks for its own window, and can never ask for one longer than 7 days", () => {
  const query = stuckActivityQuery(
    {
      project: "DEMO",
      root: "",
      window: { from: "2026-12-01T00:00:00.000Z", to: "2027-01-01T00:00:00.000Z" },
    },
    { page: 0, pageSize: 50 }
  );
  expect(query.from).toBe("2026-12-01T00:00:00.000Z");
  const longest = stuckActivityQuery(
    {
      project: "DEMO",
      root: "",
      window: {
        from: new Date(Date.parse("2027-01-01T00:00:00Z") - ACTIVITY_MAX_WINDOW_MS).toISOString(),
        to: "2027-01-01T00:00:00.000Z",
      },
    },
    { page: 0, pageSize: 50 }
  );
  expect(Date.parse(longest.to) - Date.parse(longest.from)).toBe(ACTIVITY_MAX_WINDOW_MS);
});

test("each line shows its wait, wait start, last movement and next actor, and the page states the rule", async () => {
  answerStuck(STUCK_ANSWER);
  mount();
  const table = await screen.findByRole("table", { name: "Stuck work" });
  const facts = screen.getByLabelText("Stuck work facts");

  expect(facts.textContent).toContain("Listed when no record moved it for at least 2 hours");
  expect(facts.textContent).toContain("9 issues with stuck work, 10 stuck lines");
  expect(within(facts).getByText("What counts as movement")).toBeTruthy();
  expect(facts.textContent).toContain("a comment, an ask, an answer, a state change");
  expect(facts.textContent).toContain("a commit, a review, a check result");

  const rows = within(table).getAllByRole("row").slice(1);
  expect(rows).toHaveLength(10);

  const blocked = rows[0];
  expect(blocked?.textContent).toContain("The block was recorded on DEMO-2.");
  expect(blocked?.textContent).toContain("Moved by Session stuck-list-worker");
  expect(blocked?.textContent).toContain("The session wrote the plan.");
  expect(
    within(blocked as HTMLElement)
      .getByRole("link", { name: "Session stuck-list-worker" })
      .getAttribute("href")
  ).toBe("/agents/01JQ8Z3M7K9P2R4T6V8X0Y2A4C/live");

  const pull = rows[1];
  expect(
    within(pull as HTMLElement)
      .getByRole("link", { name: "theorem/legion #20881" })
      .getAttribute("href")
  ).toBe("https://github.com/theorem/legion/pull/20881");
  expect(pull?.textContent).toContain("Credited to DEMO-4");
  expect(
    within(pull as HTMLElement)
      .getByRole("link", { name: "Check dispatch-web is failing" })
      .getAttribute("href")
  ).toBe("https://github.com/theorem/legion/pull/20881/checks");
  expect(
    within(pull as HTMLElement)
      .getByRole("link", { name: "Rhea Okafor" })
      .getAttribute("href")
  ).toBe("/people/rokafor");

  const ask = rows[2];
  expect(
    within(ask as HTMLElement)
      .getByRole("link", { name: "Ask: which window does the list read?" })
      .getAttribute("href")
  ).toBe("/issues/DEMO-4/asks/8af1836c-7367-4dbf-a291-70ed2258c7a5");
  expect(ask?.textContent).toContain("The wait start is not known");
  expect(ask?.textContent).toContain("The ask holds no opened-at time in the record.");

  const changes = rows[3];
  expect(changes?.textContent).toContain("The reviewer asked for changes and no push followed.");
  expect(changes?.textContent).toContain("No next actor is named");
  expect(changes?.textContent).toContain(
    "No session holds the issue and the record names no reviewer."
  );

  expect(
    within(rows[4] as HTMLElement)
      .getByRole("link", { name: "Merge queue" })
      .getAttribute("href")
  ).toBe("https://github.com/theorem/legion/queue/main");
  expect(rows[7]?.textContent).toContain("Agent stopped: Session window-reader");
  expect(rows[8]?.textContent).toContain("No one has claimed it");
  expect(rows[9]?.textContent).toContain("Nothing is named as the wait");

  for (const label of ["Item", "Waiting on", "Wait started", "Last movement", "Next actor"]) {
    expect(within(table).getAllByText(label).length).toBeGreaterThanOrEqual(2);
  }
});

test("a count beside an Unknown is not known with its reason, never 0, with rows and without", async () => {
  const unknown = {
    detail: "Some issue records could not be read from the store.",
    reason: "issue_rows_partial",
  };
  answerStuck({ ...STUCK_ANSWER, total: null, total_unknown: unknown });
  const withRows = mount();
  const facts = await screen.findByLabelText("Stuck work facts");
  expect(facts.textContent).toContain("Issues with stuck work: not known");
  expect(facts.textContent).toContain(unknown.detail);
  expect(facts.textContent).not.toContain("0 issues with stuck work");
  expect(
    within(await screen.findByRole("table", { name: "Stuck work" })).getAllByRole("row")
  ).toHaveLength(11);
  withRows.unmount();

  answerStuck({ ...STUCK_ANSWER, items: [], total: null, total_unknown: unknown });
  mount();
  const empty = await screen.findByLabelText("Stuck work facts");
  expect(empty.textContent).toContain("Issues with stuck work: not known");
  expect(empty.textContent).toContain(unknown.detail);
  expect(empty.textContent).not.toContain("0 issues with stuck work");
  expect(screen.queryByRole("table", { name: "Stuck work" })).toBeNull();
});

test("control: a proved count is the number, with no reason beside it", async () => {
  answerStuck(STUCK_ANSWER);
  mount();
  const facts = await screen.findByLabelText("Stuck work facts");
  expect(facts.textContent).toContain("9 issues with stuck work, 10 stuck lines");
  expect(facts.textContent).not.toContain("Issues with stuck work: not known");
  expect(facts.textContent).not.toContain("could not be read");
});

test("a telemetry state that is not configured shows its note as a plain line", async () => {
  answerStuck({
    ...STUCK_ANSWER,
    telemetry: {
      note: "The movement records were not read: the store refused the read.",
      state: "failed",
    },
  });
  mount();
  const facts = await screen.findByLabelText("Stuck work facts");
  expect(facts.textContent).toContain(
    "The movement records were not read: the store refused the read."
  );
});

test("a read that fails shows the failure with a way to read again", async () => {
  answerRequests(
    http.get("/api/v2/activity", () =>
      Response.json({ code: "INTERNAL", error: "the reader failed" }, { status: 500 })
    )
  );
  mount();
  expect(await screen.findByText(/Could not load the stuck work/)).toBeTruthy();
});
