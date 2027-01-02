import { expect, test } from "bun:test";
import { screen, within } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ACTIVITY_MAX_WINDOW_MS } from "../activity-shell/activity-address";
import { ActivityStuckPage } from "./ActivityStuckPage";
import type { ActivityStuckAnswer } from "./stuck-answer";
import { NONE_STUCK, ONE_STUCK, STUCK_ANSWER } from "./stuck-fixture";
import { stuckGroups } from "./stuck-groups";
import { STUCK_LIMIT, stuckActivityQuery } from "./stuck-read";

const ADDRESS =
  "/activity?project=INFRA&from=2026-12-26T05%3A42%3A00.000Z&to=2027-01-02T05%3A42%3A00.000Z";

const WORDS_THAT_MUST_NOT_APPEAR = [
  "lower bound",
  "recorded",
  "read model",
  "credited to",
  "could not verify",
  "selection",
  "next actor",
  "wait started",
];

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

test("the head states the count, the rule and the cut of the data, and the counts stand on one line", async () => {
  answerStuck(STUCK_ANSWER);
  mount();
  expect((await screen.findByRole("heading", { name: /stuck$/ })).textContent).toBe("58 stuck");
  expect(screen.getByText("nothing moved for 2 h")).toBeTruthy();
  expect(screen.getByText("Data from 05:42")).toBeTruthy();
  const counts = screen.getByText(/issues,/).parentElement?.textContent ?? "";
  expect(counts).toContain("1 finished today");
  expect(counts).toContain("7 open pull requests, 2 merged today");
  expect(counts).toContain("2 agents at work");
});

test("what is missing stands behind one mark, and nowhere else on the page", async () => {
  answerStuck(STUCK_ANSWER);
  const view = mount();
  await screen.findByRole("heading", { name: /stuck$/ });
  expect(screen.getAllByText("Envoy signs of life not read")).toHaveLength(1);
  expect(screen.getByLabelText("What is missing")).toBeTruthy();
  const page = view.container.textContent?.toLowerCase() ?? "";
  for (const word of WORDS_THAT_MUST_NOT_APPEAR) expect(page).not.toContain(word);
  expect(page).not.toContain("what counts as movement");
});

test("a pull request is an item of its own, in the group of its own wait", async () => {
  answerStuck(STUCK_ANSWER);
  mount();
  await screen.findByRole("heading", { name: /stuck$/ });
  const checks = within(screen.getByLabelText("Check failed"));
  expect(checks.getAllByText(/legion #208/).length).toBeGreaterThan(0);
});

test("a blocked item stands under the item that blocks it, and a chain nests again", () => {
  const groups = stuckGroups(STUCK_ANSWER.items);
  const people = groups.find((group) => group.name === "person");
  const held = people?.items.find((item) => item.id === "INFRA-9398");
  expect(held?.children.map((child) => child.id)).toEqual(["INFRA-9501"]);
  expect(held?.children[0]?.children.map((child) => child.id)).toEqual(["INFRA-9502"]);
  const orphan = groups.find((group) => group.name === "blocked");
  expect(orphan?.items.map((item) => item.id)).toEqual(["INFRA-9504"]);
});

test("the groups stand with the most held-up work first, and the longest wait first inside one", () => {
  const groups = stuckGroups(STUCK_ANSWER.items);
  expect(groups[0]?.name).toBe("person");
  const waits = groups[0]?.items.map((item) => item.waitAt) ?? [];
  expect([...waits].sort((one, other) => one - other)).toEqual(waits);
});

test("the page reads the whole list in one request, never longer than 7 days", () => {
  const query = stuckActivityQuery({
    project: "INFRA",
    root: "",
    window: { from: "2026-12-26T05:42:00.000Z", to: "2027-01-02T05:42:00.000Z" },
  });
  expect(query.limit).toBe(STUCK_LIMIT);
  expect(query.offset).toBe(0);
  expect(Date.parse(query.to) - Date.parse(query.from)).toBeLessThanOrEqual(ACTIVITY_MAX_WINDOW_MS);
});

test("one stuck item draws one item, and nothing stuck says so", async () => {
  answerStuck(ONE_STUCK);
  const one = mount();
  await screen.findByRole("heading", { name: /stuck$/ });
  expect(one.container.querySelectorAll("[data-stuck-item]")).toHaveLength(1);
  one.unmount();

  answerStuck(NONE_STUCK);
  mount();
  expect(await screen.findByText("Nothing is stuck.")).toBeTruthy();
  expect(screen.getByText(/0 issues,/)).toBeTruthy();
});

test("a count that is not complete is written with a +", async () => {
  answerStuck({ ...STUCK_ANSWER, total: null });
  mount();
  expect((await screen.findByRole("heading", { name: /stuck$/ })).textContent).toBe("58+ stuck");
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
