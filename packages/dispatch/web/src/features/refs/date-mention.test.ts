import { afterEach, beforeEach, describe, expect, test } from "bun:test";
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

describe("a date picked in Pacific/Apia", () => {
  let previousZone: string | undefined;

  beforeEach(() => {
    previousZone = process.env.TZ;
    process.env.TZ = "Pacific/Apia";
  });

  afterEach(() => {
    if (previousZone === undefined) delete process.env.TZ;
    else process.env.TZ = previousZone;
  });

  test("rejects noon on the skipped December 30, 2011", () => {
    expect(dateMention("2011-12-30", "12:00")).toBeUndefined();
  });

  test("accepts noon on both days bordering the skip", () => {
    expect(dateMention("2011-12-29", "12:00")?.href).toBe(
      "dispatch-time:2011-12-29T12:00:00-10:00"
    );
    expect(dateMention("2011-12-31", "12:00")?.href).toBe(
      "dispatch-time:2011-12-31T12:00:00+14:00"
    );
  });

  test("keeps the written day when there is no time", () => {
    expect(dateMention("2011-12-30", "")).toEqual({
      day: "2011-12-30",
      time: "",
      words: "2011-12-30",
      href: "dispatch-time:2011-12-30",
    });
  });

  test("editing a saved fixed-offset Date permits a day skipped by the reader's zone", () => {
    expect(dateMention("2011-12-30", "06:30", saved())?.href).toBe(
      "dispatch-time:2011-12-30T06:30:45.250-04:00"
    );
  });
});

test.each([
  ["2011-02-29", "12:00"],
  ["2011-12-31", "24:00"],
  ["2011-12-31", "12:60"],
])("rejects invalid Date input %s %s", (day, time) => {
  expect(dateMention(day, time)).toBeUndefined();
});
