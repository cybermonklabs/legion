import { test } from "bun:test";
import { act } from "react";

test("two async acts that end out of order fail their row", async () => {
  await Promise.all([
    act(async () => {}),
    act(async () => {
      await Bun.sleep(10);
    }),
  ]);
});
