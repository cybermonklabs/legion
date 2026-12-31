import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";

test("an unchecked project removal logs once and tells the host nothing", async () => {
  const bench = new Bench();
  bench.start();
  await bench.run(100);
  bench.service.store(SESSION, {
    id: "a".repeat(64),
    body: "",
    project: "ACME",
    kind: "project_removed",
  });
  await bench.run(100);
  expect(bench.seen).toEqual([]);
  expect(
    bench.notices.some(
      (notice) =>
        typeof notice === "object" &&
        notice !== null &&
        "kind" in notice &&
        notice.kind === "project-gone"
    )
  ).toBe(false);
  expect(bench.logs.filter((line) => line.includes("project-removed:ACME"))).toHaveLength(1);
  bench.mail.crash();
});
