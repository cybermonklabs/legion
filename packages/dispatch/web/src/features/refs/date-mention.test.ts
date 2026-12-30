import { expect, test } from "bun:test";
import { dateMention, savedDateMention } from "./date-mention";

const instant = "2026-03-08T06:30:45.250-04:00";

function saved() {
  const date = savedDateMention(`dispatch-time:${instant}`, instant);
  if (date === undefined) throw new Error("The stored Date mention did not reopen.");
  return date;
}

test("changing a saved Date's day keeps its written seconds and offset", () => {
  expect(dateMention("2026-03-09", "06:30", saved())?.words).toBe("2026-03-09T06:30:45.250-04:00");
});

test("picking a new minute keeps the saved offset and gives the new time zero seconds", () => {
  expect(dateMention("2026-03-08", "06:45", saved())?.words).toBe("2026-03-08T06:45:00-04:00");
});
