import { test } from "bun:test";
import { act } from "react";

test("an async act nothing awaits fails its row", async () => {
  void act(async () => {});
  await Bun.sleep(0);
});
