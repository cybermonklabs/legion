import { expect, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { checkQuestion, parseQuestion, type Snapshot } from "./question";

const projects = new Set(["DEMO", "LAB", "NEXT", "OPS", "ROADMAP"]);
const now = Date.parse("2026-12-23T21:00:15.895Z");
const day: Selection["window"] = {
  from: "2026-12-22T21:00:15.895Z",
  to: "2026-12-23T21:00:15.895Z",
};
const roots: Selection = { scope: { kind: "roots", roots: ["DEMO-3", "DEMO-11"] }, window: day };
const selected = new Set(["DEMO-3", "DEMO-11", "DEMO-16"]);
const snapshot: Snapshot = {
  issues: (keys) => keys.filter((key) => selected.has(key)),
  projects: (named) => named.filter((project) => project === "DEMO"),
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
    "Which issues have a roadmap?",
  ])
    expect(check(question)).not.toThrow();
  expect(
    check(
      "How many issues does the LAB project have?",
      { scope: { kind: "project", project: "LAB" }, window: day },
      { projects: (named) => named }
    )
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

test("refuses a project's issues that the selection does not hold, and allows its own", () => {
  expect(check("How many LAB issues are in scope?")).toThrow(
    expect.objectContaining({ code: "scope_conflict", message: expect.stringContaining("LAB") })
  );
  expect(check("How many DEMO issues are in scope?")).not.toThrow();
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
    check(
      "How many issues are in the LAB project?",
      { scope: { kind: "project", project: "LAB" }, window: day },
      { projects: (named) => named }
    )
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
    window: { from: "2026-12-16T21:00:15.895Z", to: "2026-12-23T21:00:15.895Z" },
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
