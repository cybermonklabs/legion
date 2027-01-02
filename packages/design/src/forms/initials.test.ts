import { expect, test } from "bun:test";
import { initialsOf } from "./initials";

test.each([
  ["Planner Bot", "PB"],
  ["mirror watcher", "MW"],
  ["Release", "R"],
  ["Ada Kim", "AK"],
  ["ada kim williams", "AK"],
  ["  Planner", "P"],
  ["🚦 SIGNAL: relay watcher", "🚦"],
  ["🚦SIGNAL relay", "🚦"],
  ["🚦 Blue", "🚦"],
  ["👩‍💻 Pair coder", "👩‍💻"],
  ["🇫🇷 Paris ops", "🇫🇷"],
  ["👍🏽 Go team", "👍🏽"],
  ["1️⃣ First responder", "1️⃣"],
  ["❤️ Care desk", "❤️"],
  ["☎ Switchboard", "☎"],
  ["[bot] Planner", "BP"],
  ["(SIGNAL) relay", "SR"],
  ["— draft writer", "DW"],
  ["#ops pager", "OP"],
  ["ops 🚦 pager", "OP"],
  ["山田 太郎", "山太"],
  ["ßeta tester", "ßT"],
  ["e\u0301 Kim", "E\u0301K"],
  ["?!", "?"],
])("the initials of %s are %s", (name, initials) => {
  expect(initialsOf(name)).toBe(initials);
});
