import { expect, test } from "bun:test";

import { valueStore } from "./value-store";

test("a change tells each listener once, the same value tells none, and a listener that left hears nothing", () => {
  const store = valueStore("first");
  const heard: string[] = [];
  const leave = store.subscribe(() => heard.push(`one ${store.get()}`));
  store.subscribe(() => heard.push(`two ${store.get()}`));

  store.set("second");
  store.set("second");
  expect(heard).toEqual(["one second", "two second"]);

  leave();
  store.set("third");
  expect(heard.slice(2)).toEqual(["two third"]);
});
