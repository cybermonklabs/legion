import { expect, test } from "bun:test";
import { openChildBlockers } from "./child-blockers";

test("keeps open blockers with their title and status and omits done blockers", () => {
  expect(
    openChildBlockers({
      blockers: [
        { key: "CORE-7", status: "done", title: "Finished migration" },
        { key: "TOOLS-8", status: "in_progress", title: "Running migration" },
      ],
      needs: ["CORE-7", "TOOLS-8"],
    })
  ).toEqual([{ key: "TOOLS-8", status: "in_progress", title: "Running migration" }]);
});

test("an older issue read keeps its blocker links without inventing status", () => {
  expect(openChildBlockers({ needs: ["CORE-7"] })).toEqual([{ key: "CORE-7" }]);
  expect(openChildBlockers({ blockers: [], needs: ["CORE-7"] })).toEqual([]);
});
