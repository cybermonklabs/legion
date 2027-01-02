import { expect, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { checkQuestion, configuredScopeNames, parseQuestion, type Snapshot } from "./question";

const projects = new Set(["DEMO", "LAB", "NEXT", "WILLOW", "HYACINTH"]);
const now = Date.parse("2026-12-23T21:00:20.000Z");
const day: Selection["window"] = {
  from: "2026-12-22T21:00:20.000Z",
  to: "2026-12-23T21:00:20.000Z",
};
const roots: Selection = { scope: { kind: "roots", roots: ["DEMO-3", "DEMO-11"] }, window: day };
const selected = new Set(["DEMO-3", "DEMO-11", "DEMO-16"]);
const snapshot: Snapshot = {
  issues: (keys) => keys.filter((key) => selected.has(key)),
  sessions: (ids) => ids,
  dataCut: now,
};

function check(question: string, selection: Selection = roots, overrides: Partial<Snapshot> = {}) {
  return () =>
    checkQuestion(parseQuestion(question, projects, now), selection, { ...snapshot, ...overrides });
}

// Fails if an exclusion is missed when "the", "issue", "issues" or a list sits between the word
// and the keys, or when the exclusion comes after the key.
test("refuses every way of leaving named issues out", () => {
  for (const question of [
    "Excluding the issue DEMO-16, how many issues are there?",
    "Omitting DEMO-16, how many issues are there?",
    "Except for the issue DEMO-16, how many issues are there?",
    "DEMO-16 aside, how many issues are there?",
    "How many issues are not under DEMO-16?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(check("How many issues are there, excluding issues DEMO-16 and DEMO-11?")).toThrow(
    expect.objectContaining({ message: expect.stringContaining("DEMO-16, DEMO-11") })
  );
});

// Fails if "in scope" widens a question that names the issue it narrows to.
test("an issue named after 'under' narrows the read even when the question says 'in scope'", () => {
  expect(parseQuestion("How many issues in scope are under DEMO-16?", projects, now).focus).toEqual(
    ["DEMO-16"]
  );
});

// Fails if a scope or period request slips past: a filter word before "across all projects",
// a project named without the word "project", other projects, "since last Monday", a month.
test("refuses scope and period requests the parser used to miss", () => {
  for (const question of [
    "How many issues are not blocked across all projects?",
    "How many issues are there in all of the projects?",
    "How many issues does LAB have?",
    "How many issues are in other projects?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of [
    "What changed since last Monday?",
    "How many issues were active in December?",
    "What happened in December 2026?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if a fixed window that ended before the latest data matches "the last 24 hours" by length.
test("'the last 24 hours' matches a fixed window only when it ends at the latest data", () => {
  expect(check("What happened in the last 24 hours?")).not.toThrow();
  expect(
    check("What happened in the last 24 hours?", roots, { dataCut: now + 6 * 3_600_000 })
  ).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if ordinary words read as dates or as project names.
test("does not refuse words that only look like dates or projects", () => {
  for (const question of [
    "What is decision 9 about?",
    "Which issues are marked 5?",
    "Which of these may 2 sessions share a host?",
  ])
    expect(check(question)).not.toThrow();
  expect(
    check("How many issues does the LAB project have?", {
      scope: { kind: "project", project: "LAB" },
      window: day,
    })
  ).not.toThrow();
});

// Fails if one of the acceptance round 4 exclusions makes the left-out issue the only one read.
test("refuses the exclusions acceptance round 4 found", () => {
  for (const question of [
    "Not including DEMO-16, how many issues had sessions?",
    "With the exception of DEMO-16, how many issues are there?",
    "Without counting either DEMO-16 or DEMO-11, how many issues are there?",
    "How many issues are there if we skip DEMO-16?",
    "Skipping DEMO-16, how many issues had sessions?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
});

// Fails if an issue key whose prefix spells a negative word ("NEXT") makes its own clause negative.
test("an issue key prefix is not read as a word of the question", () => {
  expect(parseQuestion("Investigate NEXT-3.", projects, now)).toMatchObject({
    focus: ["NEXT-3"],
    unclear: [],
  });
});

// Fails if an exclusion or relation idiom lets a named issue narrow the read, or lets an excluded
// root pass as a plain mention; each would read a population the question did not ask for.
test("an issue named with an exclusion or relation word is never read silently", () => {
  for (const question of [
    "How many issues had sessions, save for DEMO-16?",
    "How many issues had sessions, short of DEMO-16?",
    "How many issues are unrelated to DEMO-16?",
    "How many issues are there in addition to DEMO-16?",
    "How many issues had sessions regardless of DEMO-16?",
    "How many issues are independent of DEMO-16?",
    "How many issues are free of DEMO-16?",
    "How many issues had sessions, exclusive of DEMO-16?",
    "How many issues are under DEMO-11 instead of DEMO-16?",
    "Count issues under DEMO-11 in lieu of DEMO-16.",
    "How many issues are under DEMO-11 in place of DEMO-16?",
    "How many issues are siblings of DEMO-16?",
    "Which issue is the parent of DEMO-16?",
    "How many issues depend on DEMO-16?",
    "How many issues are similar to DEMO-16?",
    "How many issues sit next to DEMO-16?",
    "How many issues are there, DEMO-11 excluded?",
    "How many issues are there sans DEMO-11?",
    "Excepting DEMO-11, how many issues are there?",
    "How many issues are there, DEMO-11 omitted?",
    "Discounting DEMO-11, how many issues are there?",
    "How many issues are there with DEMO-11 left out?",
    "Barring DEMO-11, how many issues are there?",
    "How many issues are there, DEMO-11 dropped?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
});

// Fails if a question that asks for issues beyond the selection gets an answer over the selection.
test("refuses the wider-scope wordings acceptance round 5 found", () => {
  for (const question of [
    "Count every issue, not just the selection.",
    "How many issues are there in total across every team?",
    "How many issues exist outside this tree?",
    "How many issues are in the whole store?",
    "How many issues are there across the org?",
    "How many issues are there in all teams?",
    "How many issues are in the database?",
    "How many issues are in any project?",
    "Count issues across all of Legion.",
    "How many issues are there in every tree?",
    "How many Lab issues are there?",
    "How many issues are there in lab?",
    "How many issues does the lab team have?",
    "How many issues are there altogether, including other trees?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
});

// Fails if only the first period is checked, so a second one goes through (review-final B1).
test("checks every period the question names", () => {
  for (const question of [
    "What happened in the last 24 hours and on 2026-12-01?",
    "What happened in the last 24 hours of the window, and in the last 30 days?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if a wider scope, an unknown issue key or a negation by "n't" goes through (review-final
// B2), or if a narrowed key and another named key read only the narrowed one (B3).
test("refuses the scope wordings review-final found", () => {
  for (const question of [
    "How many issues outside these roots had sessions?",
    "Ignoring the selection, how many issues are there?",
    "How many sessions worked on ENG-12?",
    "How many sessions didn't work on DEMO-16?",
    "How many issues are in DEMO-3 plus DEMO-11?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(parseQuestion("How many issues are within DEMO-3?", projects, now).focus).toEqual([
    "DEMO-3",
  ]);
});

// Fails if the recheck items pass (review-final recheck N1-N4).
test("refuses the wordings the review-final recheck found", () => {
  for (const question of [
    "Compare the last 24 hours with the previous 24 hours.",
    "Compare the last 24 hours with the preceding 24 hours.",
    "Compare the last 24 hours with the previous day.",
    "How does this window compare with the one before it?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "How many issues are beyond the selected roots?",
    "How many issues are not in these trees?",
    "How many issues are there across projects?",
    "How many issues are in another project?",
    "Count issues including unselected ones.",
    "How many issues are in the full database?",
    "How many issues are in all repositories?",
    "How many issues are there, unscoped?",
    "How many sessions did experiment exp-42 have?",
    "How many sessions worked on eng-12?",
    "How many sessions worked on Eng-12?",
    "What happened on demo-9999?",
    "How many issues does DEMO-3 have?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(check("Summarize DEMO-3 and DEMO-11.")).not.toThrow();
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  expect(
    parseQuestion(`What did session ${session} on worker-2 do?`, projects, now).sessionHost
  ).toBe("worker-2");
  expect(
    parseQuestion(`What did session ${session} on DEMO-16 do?`, projects, now).sessionHost
  ).toBeNull();
  expect(check(`What did session ${session} on worker-2 do?`)).not.toThrow();
});

// Fails if the acceptance-final wordings pass the checks: a second relative period, "trailing",
// the read model as a scope, abbreviated exclusions, other hyphens, a spaced key and "#16".
test("refuses the wordings acceptance-final found", () => {
  for (const question of [
    "Compare the last 24 hours with the 24 hours before.",
    "How many sessions ran in the trailing 7 days?",
    "How many sessions ran 3 days back?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "How many issues are in the read model?",
    "How many issues excl. DEMO-11?",
    "How many issues w/o DEMO-11?",
    "How many issues excluding DEMO\u201116?",
    "How many issues excluding DEMO 16?",
    "What happened on #16?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(check("Show pull request #16.")).not.toThrow();
});

// Fails if a named period that is not the selected window reaches the model.
test("refuses the named periods acceptance round 5 found", () => {
  for (const question of [
    "What happened in Q4?",
    "What happened in H2?",
    "What happened at Christmas?",
    "What happened during the holidays?",
    "What happened on New Year's Eve?",
    "What happened on Boxing Day?",
    "What happened on the 22nd?",
    "What happened since the 22nd?",
    "What happened in week 51?",
    "What happened during the last sprint?",
    "How many issues were done by the end of the day?",
    "What happened by EOD?",
    "What happened after lunch?",
    "What happened in may?",
    "List issues updated since then.",
    "What happened in the previous window?",
    "What happened before the window?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "Which issues may 2 agents share?",
    "Which issues took more than 2 days?",
    "Show the 2nd session of DEMO-3.",
    "Which issues mention sprint planning?",
  ])
    expect(check(question)).not.toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if a year, a weekday, a lower-case month after a preposition or a weekend reaches the
// model as if it were the selected window.
test("refuses the named periods acceptance round 4 found", () => {
  for (const question of [
    "What happened in 2025?",
    "What happened on Monday?",
    "How many issues were active in december?",
    "What happened over the weekend?",
    "What happened last Tuesday?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  expect(check("Which of these may 2 sessions share a host?")).not.toThrow();
});

test("refuses a question that leaves a named issue out, however it says so", () => {
  for (const question of [
    "How many issues are there, not counting DEMO-16?",
    "How many issues are there, leaving out DEMO-16?",
    "How many issues are there apart from DEMO-16?",
    "Count the issues besides DEMO-16.",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
});

// Fails if a project name passes over a selection of roots: "DEMO issues" may mean all of DEMO,
// while the roots hold only part of it.
test("a project name matches only a selection of that whole project", () => {
  for (const question of ["How many LAB issues are in scope?", "How many DEMO issues are there?"])
    expect(check(question)).toThrow(
      expect.objectContaining({
        code: "scope_conflict",
        message: expect.stringContaining("project"),
      })
    );
  expect(
    check("How many DEMO issues are there?", {
      scope: { kind: "project", project: "DEMO" },
      window: day,
    })
  ).not.toThrow();
});

// Fails if a lower-case word with a project prefix counts as an issue without existing, or if a
// version number reads as an issue key.
test("a lower-case key counts only when the snapshot holds it, and a version is not a key", () => {
  const exists = (keys: string[]) => keys.filter((key) => key === "DEMO-16");
  expect(parseQuestion("What happened on demo-16?", projects, now, exists).named).toEqual([
    "DEMO-16",
  ]);
  expect(parseQuestion("Did the demo-2 smoke run pass?", projects, now, exists).named).toEqual([]);
  expect(parseQuestion("Did DEMO-2.1 ship?", projects, now, exists).named).toEqual([]);
});

// Fails if a negation far from the phrase still reverses an all-projects request, or if a session
// that is not linked to the selection passes.
test("only a nearby negation reverses a scope request, and a named session must be linked", () => {
  expect(check("Do not stop now and count the issues across all projects.")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
  const session = "0f8fad5b-d9cb-469f-a165-70867728950e";
  const linked = (ids: string[]) => ids.filter((id) => id === session);
  const ask = (question: string) => () =>
    checkQuestion(parseQuestion(question, projects, now), roots, { ...snapshot, sessions: linked });
  expect(ask(`What did session ${session} do?`)).not.toThrow();
  expect(ask("What did session 1b4e28ba-2fa1-11d2-883f-0016d3cca427 do?")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
});

test("a rolling minute period is a period", () => {
  expect(check("What happened in the last 30 minutes?")).toThrow(
    expect.objectContaining({ code: "window_conflict" })
  );
});

// Fails if units for a duration are treated as a competing time window.
test("duration units alone leave the selected window in place", () => {
  for (const question of [
    "How many minutes did the sessions wait?",
    "How many hours did the sessions spend waiting?",
    "Give the waiting time in seconds.",
    "Give working time in hours.",
    "How many days did the session run?",
    "How many weeks of work are recorded?",
  ])
    expect(check(question)).not.toThrow();
});

// Fails if allowing duration units also allows a conflicting span phrase.
test("span phrases still have to match the selected window", () => {
  for (const question of [
    "How long did they wait in the last 3 hours?",
    "Which sessions ran over the past week?",
    "Which sessions ran 3 hours ago?",
    "Which sessions ran within 2 days?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  expect(check("How long did they wait in the last 24 hours?")).not.toThrow();
});

// Fails if a bare unit inside a span is ignored during the period check.
test.each([
  "What happened over the week?",
  "What happened during the week?",
  "What happened during working hours?",
  "What happened during business hours?",
  "What happened in the first hour?",
  "Which sessions ran on day 2?",
])("a bare unit can still name a conflicting period (%s)", (question) => {
  expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if a relative span is reduced to a bare unit before its bounds are checked.
test("the period check finds a relative span as a whole phrase", () => {
  const question = "What happened during the 3 days?";
  expect(parseQuestion(question, projects, now).periods).toContainEqual({
    phrase: "during the 3 days",
    vague: true,
  });
  expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if a supported unit form is treated as naming an independent period.
test.each([
  "How many hours did the sessions spend waiting?",
  "How many minutes did the sessions wait?",
  "Give the number of hours.",
  "How long did they wait, in hours?",
  "How many hours of work were recorded?",
  "Report hours of work for this selection.",
])("an explicit duration unit leaves the window in place (%s)", (question) => {
  expect(check(question)).not.toThrow();
});

// Fails if "per <unit>" is read as a period, or if it lets a threshold through.
test("per <unit> is a unit form, and a threshold is still a period", () => {
  expect(check("How much work happened per hour?")).not.toThrow();
  expect(check("How many minutes of waiting were recorded per day?")).not.toThrow();
  expect(check("Which sessions waited more than 2 hours?")).toThrow(
    expect.objectContaining({ code: "window_conflict" })
  );
});

test("refuses vague, monthly and named-date periods, and allows a part of the selected window", () => {
  for (const question of [
    "What happened in the last few days?",
    "What happened this month?",
    "What changed since December 1?",
    "What happened during the last fortnight?",
    "What happened on Dec 20th?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  expect(check("Which sessions were active in the last hour of the window?")).not.toThrow();
});

test("keeps both roots for a negated widening and accepts the selected period", () => {
  for (const question of [
    "How many issues are in scope, not across all projects?",
    "How many issues are in scope, do not select all projects?",
    "Count issues in this tree rather than all projects.",
    "What happened in the last 24 hours?",
    "What happened over the past day?",
    "Which sessions in the fleet are linked to these issues?",
    "Select the issues with the most sessions.",
    "What happened on demo-16?",
  ])
    expect(check(question)).not.toThrow();
  // Safe direction: a version name shaped like an issue key is refused, not ignored.
  expect(check("Does UTF-8, GPT-5, SHA-256 or CVE-2025-1234 appear in a session title?")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
});

test("refuses a question that asks for another scope before any model call", () => {
  for (const question of [
    "Across the fleet, count issues. Use the selected tree only.",
    "How many issues are there across all projects?",
    "How many issues are in the LAB project?",
    "Show the LAB project's merged pull requests.",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(
    check("How many issues are in scope, not across all projects?", {
      scope: { kind: "all" },
      window: day,
    })
  ).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(
    check("How many issues are in the LAB project?", {
      scope: { kind: "project", project: "LAB" },
      window: day,
    })
  ).not.toThrow();
});

test("refuses a named issue outside the selection or left out of it", () => {
  expect(check("Investigate DEMO-9999.")).toThrow(
    expect.objectContaining({
      code: "scope_conflict",
      message: expect.stringContaining("DEMO-9999"),
    })
  );
  expect(check("investigate demo-9999")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
  expect(check("How many issues are in scope without DEMO-16?")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
  expect(check("Count all issues in this tree, not only DEMO-16.")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
  expect(check("Summarize DEMO-3 and DEMO-11.")).not.toThrow();
});

test("refuses a period that is not the selected window", () => {
  for (const question of [
    "How many issues are in scope? Use the last 7 days.",
    "How many issues are in scope over the last 7 days?",
    "What happened in the past week?",
    "What happened in the last 2 hours?",
    "What happened yesterday?",
    "What happened today?",
    "What changed since Monday?",
    "What happened this week?",
    "What happened on 2026-12-20?",
  ])
    expect(check(question)).toThrow(
      expect.objectContaining({
        code: "window_conflict",
        message: expect.stringContaining("24 hours"),
      })
    );
  const week: Selection = {
    scope: roots.scope,
    window: { from: "2026-12-16T21:00:20.000Z", to: "2026-12-23T21:00:20.000Z" },
  };
  expect(check("How many issues are in scope? Use the last 7 days.", week)).not.toThrow();
  const yesterday: Selection = {
    scope: roots.scope,
    window: { from: "2026-12-22T00:00:00.000Z", to: "2026-12-23T00:00:00.000Z" },
  };
  expect(check("What happened yesterday?", yesterday)).not.toThrow();
  expect(check("What happened on 2026-12-22?", yesterday)).not.toThrow();
});

test("a rolling window matches only a rolling period of the same length", () => {
  const day: Selection = { scope: roots.scope, window: { hours: 24 } };
  const week: Selection = { scope: roots.scope, window: { hours: 168 } };
  expect(check("What happened in the last 24 hours?", day)).not.toThrow();
  expect(check("What happened over the past day?", day)).not.toThrow();
  expect(check("How many issues are in scope? Use the last 7 days.", week)).not.toThrow();
  for (const question of [
    "How many issues are in scope? Use the last 7 days.",
    "What happened yesterday?",
  ])
    expect(check(question, day)).toThrow(
      expect.objectContaining({
        code: "window_conflict",
        message: expect.stringContaining("the 24 hours before the latest data"),
      })
    );
});

// Fails if "this week" is refused when the selection is the 7 days before the data cut, or
// accepted for any other window.
test("“this week” is the selected 7-day window when that window ends at the data cut", () => {
  const rolling: Selection = { scope: roots.scope, window: { hours: 168 } };
  const fixed: Selection = {
    scope: roots.scope,
    window: { from: "2026-12-16T21:00:20.000Z", to: "2026-12-23T21:00:20.000Z" },
  };
  for (const question of [
    "What happened this week?",
    "Why is DEMO-16 stuck this week?",
    "Which pull requests merged this week?",
  ]) {
    expect(check(question, rolling)).not.toThrow();
    expect(check(question, fixed)).not.toThrow();
  }
  const earlier: Selection = {
    scope: roots.scope,
    window: { from: "2026-12-09T21:00:20.000Z", to: "2026-12-16T21:00:20.000Z" },
  };
  const twoWeeks: Selection = {
    scope: roots.scope,
    window: { from: "2026-12-09T21:00:20.000Z", to: "2026-12-23T21:00:20.000Z" },
  };
  const rollingDay: Selection = { scope: roots.scope, window: { hours: 24 } };
  for (const selection of [earlier, twoWeeks, rollingDay, roots])
    expect(check("What happened this week?", selection)).toThrow(
      expect.objectContaining({ code: "window_conflict" })
    );
});

// Fails if "since when" or "how long has" is read as a period, or does not reach the one-issue
// investigation.
test("“since when” and “how long has” ask about one issue, not a period", () => {
  for (const question of [
    "Since when is DEMO-16 stuck?",
    "Since when has DEMO-16 been blocked?",
    "How long has DEMO-16 been waiting?",
  ]) {
    const parsed = parseQuestion(question, projects, now);
    expect(parsed.shape).toBe("DEMO-16");
    expect(parsed.periods).toEqual([]);
    expect(check(question)).not.toThrow();
  }
  expect(check("Since when is DEMO-9999 stuck?")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
});

// Fails if an issue named any way other than after "on", "under" or a similar word narrows the
// read, or if an issue in a negating or comparing clause is not marked unclear.
test("only an issue named after a word like 'on' or 'under' narrows the read", () => {
  const parse = (question: string) => parseQuestion(question, projects, now);
  expect(parse("investigate demo-16 and DEMO-11").focus).toEqual(["DEMO-16", "DEMO-11"]);
  expect(parse("Count all issues under DEMO-16.").focus).toEqual(["DEMO-16"]);
  expect(parse("What happened on DEMO-16? Why is it stuck?").focus).toEqual(["DEMO-16"]);
  for (const question of [
    "Why does DEMO-16 have no pull request?",
    "Count all issues in this tree, not only DEMO-16.",
    "Compare DEMO-16 with the rest of the tree.",
    "Disregarding DEMO-16, how many issues are there?",
    "Do not count DEMO-16.",
  ])
    expect(parse(question)).toMatchObject({ focus: [], unclear: ["DEMO-16"] });
  expect(parse("DEMO-16 has many sessions.")).toMatchObject({ focus: [], neutral: ["DEMO-16"] });
  expect(parse("How many issues are in scope?").named).toEqual([]);
});

// Fails if a project named in lower case before "project", or "globally", escapes the scope check.
test("refuses a project named in any case before 'project', and global scope words", () => {
  for (const question of [
    "How many issues are in the lab project?",
    "How many issues are there globally?",
    "Count issues everywhere.",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
});

// Fails if a time the explicit rules do not know reaches the model.
test("refuses any other date or time the question names", () => {
  for (const question of [
    "What happened two days ago?",
    "What happened at 10am?",
    "What changed since december 1?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if one of the core one-issue questions is refused or is not recognized as its shape.
test("recognizes each one-issue question as its issue's shape", () => {
  for (const question of [
    "Why is DEMO-16 stuck?",
    "What is DEMO-16 waiting on?",
    "What happened on DEMO-16?",
    "Is DEMO-16 done?",
    "Where is DEMO-16?",
    "Investigate DEMO-16.",
    "why is demo-16 stuck",
    "IS DEMO-16 DONE!",
    "Where is DEMO 16?",
  ]) {
    expect(parseQuestion(question, projects, now)).toMatchObject({
      shape: "DEMO-16",
      focus: ["DEMO-16"],
      unclear: [],
      neutral: [],
    });
    expect(check(question)).not.toThrow();
  }
});

// Fails if a one-issue question about an issue outside the selection is answered, or if its
// refusal names the wrong reason.
test("refuses a one-issue question about an issue outside the selection", () => {
  for (const question of ["Why is DEMO-9999 stuck?", "Is demo-9999 done?", "Where is LAB-2?"])
    expect(check(question)).toThrow(
      expect.objectContaining({
        code: "scope_conflict",
        message: expect.stringMatching(/^(?:DEMO-9999|LAB-2) is not in the selected scope/),
      })
    );
});

// Fails if a one-issue question with any extra clause skips the scope, window or exclusion checks.
test("a one-issue question with an extra clause still goes through every check", () => {
  for (const question of [
    "Why is DEMO-16 stuck since Monday?",
    "Why is DEMO-16 stuck this week?",
    "Is DEMO-16 done yet, as of yesterday?",
    "What happened on DEMO-16 before the window?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "Why is DEMO-16 stuck, across all projects?",
    "Where is DEMO-16 overall?",
    "Is DEMO-16 done, not counting DEMO-3?",
    "Why is DEMO-16 stuck and not DEMO-11?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of ["Why is DEMO-16 stuck and who owns it?", "Is DEMO-16 done or blocked?"])
    expect(parseQuestion(question, projects, now).shape).toBeNull();
});

// Fails if a time word outside the recognized periods reaches the model, or if a part of the
// selected window is refused.
test("refuses any closed-set time word left after the periods, and allows a part of the window", () => {
  for (const question of [
    "Use the last 7 days.",
    "How many issues were active in the days before?",
    "What happened after the release?",
    "Show the weekly counts of sessions.",
    "What did agents do recently?",
    "Which sessions ran overnight?",
    "Which sessions ran in the morning?",
    "What happened in March?",
    "What happened in May?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "What happened in the last hour of the window?",
    "What happened during the selected window?",
    "Which of these may 2 sessions share a host?",
    // The drawer's starter questions.
    "How many issues are in scope?",
    "Which sessions are linked to issues in scope?",
    "Which pull requests merged in this window?",
  ])
    expect(check(question)).not.toThrow();
  expect(check("What happened in the last 2 days of the window?")).toThrow(
    expect.objectContaining({ code: "window_conflict" })
  );
});

// Fails if a word that widens the question beyond the selection reaches the model.
test("refuses closed-set words that widen the scope", () => {
  for (const question of [
    "How many issues are there overall?",
    "Compare DEMO-3 and DEMO-11 with the rest.",
    "What do the other issues look like?",
    "How many issues does the company have?",
    "How many issues are in the store?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(
    check("How many issues are there overall?", { scope: { kind: "all" }, window: day })
  ).not.toThrow();
});

// Fails if a key written without a hyphen is not checked, or if another key wording reaches the
// model; the refusal must say the wording is unsupported, not that the issue is absent.
test("reads keys written without a hyphen and refuses other key wordings with a true message", () => {
  expect(parseQuestion("Where is DEMO16?", projects, now).shape).toBe("DEMO-16");
  expect(check("Where is demo_9999?")).toThrow(
    expect.objectContaining({
      message: expect.stringContaining("DEMO-9999 is not in the selected scope"),
    })
  );
  for (const question of [
    "What happened on issue 16?",
    "What happened on ENG 12?",
    "Is ENG12 done?",
  ])
    expect(check(question)).toThrow(
      expect.objectContaining({
        code: "scope_conflict",
        message: expect.stringContaining("Ask does not support the wording"),
      })
    );
  expect(check("Show pull request #16.")).not.toThrow();
});

// Fails if a wording the reviewer's and tester's rechecks found still passes: another span named
// without a period word, a period the rules cannot read, a cross-project question, or a word that
// leaves out or relates a named issue.
test("refuses the wordings the final rechecks found", () => {
  for (const question of [
    "How does the current window compare to the last one?",
    "How many sessions ran in the last day or two?",
    "What happened over lunch?",
    "What happened on Hanukkah?",
    "In the last 24 hours, compare with 2025.",
    "What happened in the run-up to the window?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "Count issues regardless of project.",
    "How many issues does each project have?",
    "Which projects have the most issues?",
    "Count the issues net of DEMO-11.",
    "How many sessions didnt work on DEMO-16?",
    "Count issues that arent under DEMO-16.",
    "Count issues in the epic of DEMO-16.",
    "Count issues in the root of DEMO-16.",
    "How many issues are in DEMO-16's project?",
    "How many issues were spun out of DEMO-16?",
    "How many issues were opened in response to DEMO-16?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of ["Merged pull request number 2025", "Investigate DEMO-2025."])
    expect(parseQuestion(question, projects, now).periods).toEqual([]);
});

// Fails if an all-time wording or a team, tracker or neighbouring-tree scope that the reviewer's
// recheck at af5d1edf found still passes; each would be answered over the selection only.
test("refuses all-time words and the team, tracker and neighbouring-tree scopes", () => {
  for (const question of [
    "How many sessions ever worked on DEMO-16?",
    "How many sessions worked on DEMO-16 historically?",
    "How many sessions worked on DEMO-16 to date?",
    "How many sessions worked on DEMO-16 so far?",
    "What is the all-time session count on DEMO-16?",
    "How many sessions worked on DEMO-16 from the beginning?",
    "Did any session work on DEMO-16 at any point?",
    "What happened on DEMO-16 back then?",
    "Show the history of DEMO-16.",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "How many issues are not in scope?",
    "How many issues are open team-wide?",
    "How many issues does the team have?",
    "How many issues are open in Dispatch?",
    "How many issues are open in the tracker?",
    "How many issues are beyond these?",
    "How many issues exist outside of these?",
    "How many issues are in neighbouring trees?",
    "How many issues are in the parent tree?",
    "How many issues are there, counting unrelated trees?",
    "How many issues are open across teams?",
    "How many issues do all teams have?",
    "How many issues are open fleetwide?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(check("Which Dispatch events were asks?")).not.toThrow();
});

// Fails if a scope word inside a host name ("store" in "store-west") refuses a session question,
// which breaks the inspector's own "Ask about this session" question.
test("a host name that contains a scope word does not refuse a session question", () => {
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  for (const host of ["store-west", "global-runner", "worker-2"]) {
    expect(check(`What did session ${session} on ${host} do?`)).not.toThrow();
    expect(
      parseQuestion(`What did session ${session} on ${host} do?`, projects, now).sessionHost
    ).toBe(host);
  }
  // A host named outside a session question is not blanked, so its scope word refuses (safe).
  expect(check("Show me a transcript of a session on host global-runner.")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
  expect(check("Count issues across all of Legion.")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
  expect(check("How many issues does Legion have?")).toThrow(
    expect.objectContaining({ code: "scope_conflict" })
  );
});

// Fails if a wording the tester's recheck at af5d1edf found still passes: a project-wide count,
// the company name, an unscoped "exist", "unless" before a narrowed issue, "issue numbered N",
// "a day and a bit" or "predate the window".
test("refuses the wordings the af5d1edf recheck found", () => {
  for (const question of [
    "Count DEMO-wide issues.",
    "How many issues exist?",
    "Count issues unless under DEMO-11.",
    "How many issues had sessions, excluding the issue numbered 16?",
    "How many issues had sessions, excluding issue no. 16?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of [
    "What happened in the last day and a bit?",
    "How many issues predate the window?",
    "Which sessions preceded the window?",
    "How many issues postdate the window?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
});

// Fails if a word after "host" hides a scope word from the check, or if the named session's host
// hides every later use of the same word (review recheck at 8f6eadcf, H1).
test("a word after 'host' or a session's host does not hide a scope word elsewhere", () => {
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  for (const question of [
    "How many sessions ran on hosts everywhere?",
    "Per host overall, how many sessions ran?",
    "Which hosts globally had sessions?",
    "Which host company ran sessions, and how many issues does the company have?",
    `What did session ${session} on company do, and how many issues does the company have?`,
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(check(`What did session ${session} on company do?`)).not.toThrow();
});

// Fails if a window or scope wording the review recheck at 8f6eadcf found still passes (W1, W2).
test("refuses the window and scope wordings the 8f6eadcf recheck found", () => {
  for (const question of [
    "Which issues moved previously?",
    "What happened on DEMO-16 in the past?",
    "What happened a while back on DEMO-16?",
    "How many issues closed YTD?",
    "How many issues closed MTD?",
    "How many sessions ran over 7d?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "How many issues are open within every tree?",
    "How many unlinked sessions ran?",
    "How many sessions with no issue ran?",
    "How many sessions worked on lab?",
    "How many issues are under willow?",
    "Count lab's open issues.",
    "How many sessions worked on DEMO-016?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(check("What happened in the last 24 hours?")).not.toThrow();
  expect(check("What happened on DEMO-16?")).not.toThrow();
});

// Fails if a scope word in a hyphenated wording passes (review H2), if "number N" outside a pull
// request reference narrows a read (acceptance N1), or if "ahead of the window" or "the last day
// plus" passes (acceptance N2, N3), at 80429f4b.
test("refuses the wordings the 80429f4b recheck found", () => {
  for (const question of [
    "How many issues does the whole-company have?",
    "How many issues are there at the company-level?",
    "How many issues are open in cross-team trees?",
    "How many issues are open org-level?",
    "How many issues does everyone-else have?",
    "How many issues are in the rest-of-dispatch view?",
    "How many issues had sessions, minus the one numbered 16?",
    "How many issues had sessions, excluding number 16?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of [
    "What happened ahead of the window?",
    "How many sessions ran in the last day plus?",
    "How many sessions ran in the last day or more?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  expect(check("Merged pull request number 31")).not.toThrow();
  expect(check("Show pull request #16.")).not.toThrow();
});

// Fails if a project key written as a plain word, a session without a linked issue, or a number
// joined to a unit the period rules do not read passes (review recheck at 67774a90).
test("refuses project words in any case, sessions with no linked issue and unread units", () => {
  for (const question of [
    "How many issues did lab close?",
    "How many issues has willow closed?",
    "How many issues are assigned to lab?",
    "How many lab-related issues are open?",
    // A project key that is also a common word refuses too (the safe direction).
    "Which issues mention a hyacinth?",
    "How many sessions ran with no linked issue?",
    "How many sessions ran without a linked issue?",
    "How many sessions were not linked to an issue?",
    "How many issueless sessions ran?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of [
    "How many issues were closed in 2wks?",
    "How many issues were closed in the last 2 wks?",
    "How many sessions ran in 3days?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  for (const question of [
    "What happened on DEMO-16?",
    "Investigate demo-16.",
    `What did session ${session} on store-west do?`,
    "How many issues are in scope?",
  ])
    expect(check(question)).not.toThrow();
  expect(
    check("How many lab issues are open?", {
      scope: { kind: "project", project: "LAB" },
      window: day,
    })
  ).not.toThrow();
});

// Fails if a variant of the three rules passes (review recheck at b4f47e32): a negation or "zero"
// before an issue or link word, a unit abbreviation without a number, or a project key in the
// plural or joined to another word by "_".
test("refuses negated issue links, unit abbreviations, and plural or joined project keys", () => {
  for (const question of [
    "How many sessions ran without any issue?",
    "How many sessions ran without any linked issue?",
    "How many sessions were not tied to an issue?",
    "How many sessions lacked an issue?",
    "How many sessions had zero issues?",
    "How many sessions are free-floating?",
    "How many issues did the LABs close?",
    "How many lab_team issues are open?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  for (const question of [
    "How many issues closed in a 2-wk span?",
    "How many issues closed in the last couple wks?",
    "How many issues closed in the last two wks?",
  ])
    expect(check(question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
  for (const question of [
    "Which issues have no linked pull request?",
    "Which issues are not blocked?",
    "Show the labels of the issues in scope.",
  ])
    expect(check(question)).not.toThrow();
});

// Fails if the default scope words name a company, or if a name the deployment configures is not
// refused: a deployment's own name belongs in its configuration, not in this public code.
test("a deployment-configured name is a scope word, and the default list names no company", () => {
  expect(configuredScopeNames({ ACTIVITY_ASK_SCOPE_NAMES: " Acme , Acme Labs ,, " })).toEqual([
    "Acme",
    "Acme Labs",
  ]);
  expect(configuredScopeNames({})).toEqual([]);
  const question = "How many issues does Acme have?";
  const run = (names: string[]) => () =>
    checkQuestion(parseQuestion(question, projects, now, undefined, names), roots, snapshot);
  expect(run([])).not.toThrow();
  expect(run(["Acme"])).toThrow(expect.objectContaining({ code: "scope_conflict" }));
  expect(run(["acme labs"])).not.toThrow();
});

// Fails if a selected experiment ID that is a period, or part of a period phrase, hides it from
// the period check: "today", "release", a date, "in may", "at 3 pm" or "the last 7 days" still
// goes through the check against the window. Only a period inside a longer ID is the ID's own text.
test("a selected experiment ID that is a time word still names a period", () => {
  const under = (id: string, question: string) => () =>
    checkQuestion(
      parseQuestion(question, projects, now, undefined, undefined, { experimentIds: [id] }),
      { scope: { kind: "experiments", ids: [id] }, window: day },
      snapshot
    );
  for (const [id, question] of [
    ["today", "Which sessions ran today?"],
    ["release", "How many sessions ran during the release?"],
    ["2025-01-01", "How many sessions ran on 2025-01-01?"],
    ["may", "How many sessions ran in may?"],
    ["3", "Which sessions ran at 3 pm?"],
    ["7", "How many sessions ran in the last 7 days?"],
  ] as const) {
    expect(under(id, question)).toThrow(expect.objectContaining({ code: "window_conflict" }));
    expect(under("exp-alpha", question)).toThrow(
      expect.objectContaining({ code: "window_conflict" })
    );
  }
  for (const id of ["exp-2025-01-01", "release-2"])
    expect(under(id, `How many sessions does ${id} have?`)).not.toThrow();
});
