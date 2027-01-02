import { afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { screen, within } from "@testing-library/react";

import { realClock, tick } from "../../../__tests__/fake-clock";
import { ApiError, NetworkError } from "../../../api/client";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import {
  type Bar,
  flush,
  give,
  openBar,
  planFoot,
  planSeen,
  runOf,
  runView,
  threeRows,
} from "./plan-bar-fixture";
import { changePlan } from "./plan-fixture";
import { resetKeptRun } from "./run-store";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  realClock();
  resetKeptRun();
});

const REVIEW = "PUT /api/v2/going-runs/run-1/plan-review";

function reviews(bar: Bar): number {
  return bar.sent.filter(
    (one) => one.method === "PUT" && one.path === "/api/v2/going-runs/run-1/plan-review"
  ).length;
}

function endedOnce(bar: Bar, refusal: ApiError): void {
  let answered = 0;
  bar.answers.set(REVIEW, () => {
    answered += 1;
    if (answered === 1) throw refusal;
    return changePlan(
      threeRows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    );
  });
}

for (const [name, refusal] of [
  ["a 401", new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" })],
  [
    "SIGNIN_UNAVAILABLE",
    new ApiError(503, { code: "SIGNIN_UNAVAILABLE", error: "the sign-in could not be confirmed" }),
  ],
] as const) {
  test(`an approval refused with ${name} is not sent again by itself once the person signs in again, and asks them to approve again`, async () => {
    const bar = openBar();
    endedOnce(bar, refusal);
    try {
      await planSeen(bar);
      await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
      await flush();
      await tick(60_000, 120);
      expect(reviews(bar)).toBe(1);
      expect(runView().textContent).toContain(
        "Your approval was not saved because your sign-in had ended. Nothing was changed. Approve again."
      );
      expect(screen.getByRole("button", { name: "Approve 3 changes" })).toBeDefined();

      bar.reopen();
      await flush();
      await bar.user.click(
        within(screen.getByTestId("kept-run")).getByRole("button", { name: "Open" })
      );
      await flush();
      expect(runView().textContent).toContain(
        "Your approval was not saved because your sign-in had ended. Nothing was changed. Approve again."
      );
      await tick(1_000, 10);
      await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
      await flush();
      expect(reviews(bar)).toBe(2);
      expect(runView().textContent).not.toContain("Your approval was not saved");
    } finally {
      bar.restore();
    }
  });
}

const NOT_KNOWN_CHANGED = "It is not known whether anything was changed.";

function lostThenEnded(bar: Bar, route: string, answer: () => unknown): void {
  let answered = 0;
  bar.answers.set(route, () => {
    answered += 1;
    if (answered === 1) throw new NetworkError(route, new TypeError("Failed to fetch"));
    if (answered === 2) {
      throw new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" });
    }
    return answer();
  });
}

for (const [press, decision] of [
  ["Approve 3 changes", "an approval"],
  ["Discard", "a discard"],
] as const) {
  test(`${decision} whose answer was lost and whose repeat meets an ended sign-in says it is not known whether anything was changed`, async () => {
    const bar = openBar();
    lostThenEnded(bar, REVIEW, () => changePlan(threeRows, { state: "approved" }));
    try {
      await planSeen(bar);
      await bar.user.click(screen.getByRole("button", { name: press }));
      await flush();
      await tick(60_000, 120);
      expect(reviews(bar)).toBe(2);
      const text = runView().textContent ?? "";
      expect(text).toContain(NOT_KNOWN_CHANGED);
      expect(text).not.toContain("Nothing was changed");
    } finally {
      bar.restore();
    }
  });
}

test("an undo whose answer was lost and whose repeat meets an ended sign-in says it is not known whether anything was undone", async () => {
  const bar = openBar();
  const reversal = "PUT /api/v2/going-runs/run-1/reversal";
  bar.answers.set(REVIEW, () =>
    changePlan(
      threeRows.map((row) => ({ ...row, state: "approved" as const })),
      { state: "approved" }
    )
  );
  lostThenEnded(bar, reversal, () => ({ lines: [], run: "run-1" }));
  try {
    await planSeen(bar);
    await bar.user.click(screen.getByRole("button", { name: "Approve 3 changes" }));
    await flush();
    bar.runs.set("run-1", {
      ...runOf(bar, "run-1"),
      plan: changePlan(
        threeRows.map((row) => ({ ...row, state: "done" as const })),
        { state: "done" }
      ),
      state: "done",
      undoable: true,
    });
    await give(bar, "run-1", "end", { offers: [], state: "done" });
    const undos = () =>
      bar.sent.filter((one) => one.method === "PUT" && one.path.endsWith("/reversal")).length;
    await bar.user.click(within(planFoot()).getByRole("button", { name: "Undo" }));
    await flush();
    await tick(60_000, 120);
    expect(undos()).toBe(2);
    const text = runView().textContent ?? "";
    expect(text).toContain("It is not known whether anything was undone.");
    expect(text).not.toContain("Nothing was undone");
  } finally {
    bar.restore();
  }
});
