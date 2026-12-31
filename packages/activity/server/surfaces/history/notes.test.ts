import { describe, expect, test } from "bun:test";
import { causesOf, hoursOf, milestonesOf, noteLink, noteSource, readNotes } from "./notes";

const origin = "https://dispatch.example.test";

const causesFile = {
  issue: "DEMO-1",
  as_of: "2026-01-20T06:00:00Z",
  first_due: "2026-01-10T23:59:00Z",
  first_due_basis: "Given by the session that checked the plan, not by the issue's own agent.",
  first_due_ref: { label: "The first date", url: "dispatch://DEMO-1/comment/c-1" },
  overdue_hours: 222,
  lead: "Changes waited on each other, then the release failed.",
  notes: ["Other work ran beside each period."],
  periods: [
    {
      cause: "merge",
      title: "Changes that could only merge together",
      from: "2026-01-10T23:59:00Z",
      to: "2026-01-15T00:00:00Z",
      hours: 96,
      text: "Twelve branches changed the same part.",
      refs: [{ label: "Status", url: "dispatch://DEMO-1/comment/c-2" }],
    },
    {
      cause: "release",
      title: "Releasing it",
      from: "2026-01-15T00:00:00Z",
      to: "2026-01-17T00:00:00Z",
      hours: 48,
      text: "The install failed.",
      refs: [{ label: "Release", url: "https://github.com/acme/app/releases/tag/v1" }],
    },
    {
      cause: "rewrite",
      title: "Replacing the design",
      from: "2026-01-17T00:00:00Z",
      to: "2026-01-18T12:00:00Z",
      hours: 36,
      text: "The owner chose a new design.",
      refs: [{ label: "Decision", url: "dispatch://DEMO-1/ask/a-1" }],
    },
    {
      cause: "release",
      title: "Proving that it can close a real issue",
      from: "2026-01-18T12:00:00Z",
      to: "2026-01-20T06:00:00Z",
      hours: 42,
      text: "A test closed one issue.",
      refs: [],
    },
  ],
};

const milestonesFile = {
  issue: "DEMO-1",
  as_of: "2026-01-20T05:00:00Z",
  goal: "Ship it.",
  milestones: [
    {
      id: "m1",
      name: "First part merged",
      status: "done",
      started_at: "2026-01-01T00:00:00Z",
      done_at: "2026-01-12T00:00:00Z",
      ref: "dispatch://DEMO-1/comment/c-3",
    },
    {
      id: "m2",
      name: "It closes a real issue",
      status: "now",
      started_at: "2026-01-01T00:00:00Z",
      done_at: null,
    },
  ],
  promises: [
    {
      milestone_id: "m1",
      said_at: "2026-01-02T00:00:00Z",
      promised_for: "2026-01-08T00:00:00Z",
      kind: "estimate",
      outcome: "late",
      late_hours: 96,
      met_at: "2026-01-12T00:00:00Z",
      quote: "Merges by the 8th.",
      ref: "dispatch://DEMO-1/comment/c-4",
      scope: "part",
    },
    {
      milestone_id: "m2",
      said_at: "2026-01-09T00:00:00Z",
      promised_for: "2026-01-16T00:00:00Z",
      kind: "estimate",
      outcome: "late",
      late_hours: null,
      met_at: null,
      quote: "Done by the 16th.",
      ref: "dispatch://DEMO-1/comment/c-6",
      scope: "whole",
    },
    {
      milestone_id: "whole",
      said_at: "2026-01-03T00:00:00Z",
      promised_for: "2026-01-10T23:59:00Z",
      kind: "estimate",
      outcome: "late",
      late_hours: null,
      met_at: null,
      quote: "Ends about the 10th.",
      ref: "dispatch://DEMO-1/comment/c-5",
    },
  ],
  scope_changes: [],
};

/** A Dispatch reader over files kept on one issue: `files[slug]` lists each version's content. */
function fakeDispatch(files: Record<string, unknown[]>) {
  const paths: string[] = [];
  const read = async (path: string) => {
    paths.push(path);
    const match = /^\/api\/v1\/issues\/NOTES-1\/artifacts\/([^/]+)(?:\/versions\/(\d+))?$/.exec(
      path
    );
    const versions = match ? files[match[1] as string] : undefined;
    if (!match || !versions) throw new Error(`no such file: ${path}`);
    if (match[2] === undefined)
      return { versions: versions.map((_, index) => ({ number: index + 1 })) };
    return versions[Number(match[2]) - 1];
  };
  return { read, paths };
}

describe("noteSource", () => {
  test("reads ISSUE:name and refuses anything else", () => {
    expect(noteSource("NOTES-1:why-{key}-json")).toEqual({
      issue: "NOTES-1",
      slug: "why-{key}-json",
    });
    expect(noteSource(undefined)).toBeNull();
    expect(noteSource("why-{key}-json")).toBeNull();
    expect(noteSource("NOTES-1:../etc")).toBeNull();
  });
});

describe("noteLink", () => {
  test("a dispatch link becomes the web page link; other links stay", () => {
    expect(noteLink("dispatch://DEMO-1/comment/c-1", origin)).toBe(
      `${origin}/issues/DEMO-1/comments/c-1`
    );
    expect(noteLink("dispatch://DEMO-1", origin)).toBe(`${origin}/issues/DEMO-1`);
    expect(noteLink("https://github.com/acme/app/pull/1", origin)).toBe(
      "https://github.com/acme/app/pull/1"
    );
  });
});

describe("readNotes", () => {
  test("reads the latest version of each file for the issue's key", async () => {
    const dispatch = fakeDispatch({
      "why-causes-demo-1-json": [{ wrong: true }, causesFile],
      "why-demo-1-json": [milestonesFile],
    });
    const notes = await readNotes(
      "DEMO-1",
      dispatch.read,
      {
        causes: { issue: "NOTES-1", slug: "why-causes-{key}-json" },
        milestones: { issue: "NOTES-1", slug: "why-{key}-json" },
      },
      origin
    );
    expect(notes.unknowns.map((item) => item.what)).toEqual(["Agent working hours"]);
    expect(notes.causes?.note.overdue_hours).toBe(222);
    expect(notes.causes?.source).toEqual({
      label: "NOTES-1 why-causes-demo-1-json v2",
      href: `${origin}/issues/NOTES-1/artifacts/why-causes-demo-1-json`,
    });
    expect(dispatch.paths).toContain(
      "/api/v1/issues/NOTES-1/artifacts/why-causes-demo-1-json/versions/2"
    );
    expect(notes.milestones?.note.milestones.length).toBe(2);
  });

  test("a file not set up, missing or of the wrong form is unknown with its reason", async () => {
    const dispatch = fakeDispatch({ "why-causes-demo-1-json": [{ wrong: true }] });
    const notes = await readNotes("DEMO-1", dispatch.read, {
      causes: { issue: "NOTES-1", slug: "why-causes-{key}-json" },
      milestones: null,
    });
    expect([notes.causes, notes.milestones]).toEqual([null, null]);
    expect(notes.unknowns.map((item) => item.what)).toEqual([
      "Why it is late (milestone history)",
      "Milestones and promised dates",
      "Agent working hours",
    ]);
    expect(notes.unknowns[0]?.reason).toStartWith(
      "Dispatch did not return why-causes-demo-1-json:"
    );
    expect(notes.unknowns[1]?.reason).toBe("No milestone history is set up for this page.");
  });
});

describe("agent hours", () => {
  const measured = {
    "DEMO-1": {
      as_of: "2026-01-09T10:00:00+00:00",
      unit: "One agent-hour is one agent working for one hour.",
      totals: { agent_hours: 1234.4, shared_hours: 5678.6, tied_share: 0.333 },
      overdue_periods: [
        { title: "Merging", share_of_time_with_an_agent_working: 0.5 },
        { title: "Releasing", share_of_time_with_an_agent_working: 0.875 },
      ],
    },
  };
  const sources = {
    causes: null,
    milestones: null,
    hours: { issue: "NOTES-1", slug: "agent-hours-json" },
  };

  test("the line says the hours, the share of each period past a promised date with an agent working, and the share tied to a milestone", async () => {
    const notes = await readNotes(
      "DEMO-1",
      fakeDispatch({ "agent-hours-json": [measured] }).read,
      sources,
      origin
    );
    expect(notes.unknowns.map((item) => item.what)).not.toContain("Agent working hours");
    if (!notes.hours) throw new Error("The hours file was not read.");
    expect(hoursOf(notes.hours)).toEqual({
      line: "Agents worked 1,234 hours on this issue, and 5,679 more in sessions that also worked on other issues. At least one agent was working during 50%, 87.5% of the 2 periods past a promised date. 33.3% of the hours can be tied to a milestone.",
      unit: "One agent-hour is one agent working for one hour.",
      asOf: "2026-01-09T10:00:00.000Z",
      source: {
        label: "NOTES-1 agent-hours-json v1",
        href: `${origin}/issues/NOTES-1/artifacts/agent-hours-json`,
      },
    });
  });

  test("a measurement that cannot be read, or that has no entry for the issue, is unknown with the reason", async () => {
    const missing = await readNotes("DEMO-1", fakeDispatch({}).read, sources);
    expect(missing.hours).toBeNull();
    expect(
      missing.unknowns.find((item) => item.what === "Agent working hours")?.reason
    ).toStartWith("Dispatch did not return agent-hours-json:");
    const other = await readNotes(
      "DEMO-2",
      fakeDispatch({ "agent-hours-json": [measured] }).read,
      sources
    );
    expect(other.hours).toBeNull();
    expect(other.unknowns.find((item) => item.what === "Agent working hours")?.reason).toBe(
      "Not read: NOTES-1 agent-hours-json v1 has no measurement of DEMO-2."
    );
  });
});

describe("causesOf", () => {
  const source = { label: "file", href: `${origin}/issues/NOTES-1/artifacts/file` };

  test("the sentence splits the time past the first date by cause, largest first, one cause's periods together", () => {
    const causes = causesOf({ note: causesFile, source }, origin);
    expect(causes.sentence).toBe(
      "9.3 days past the first date given for the whole issue: 4 on changes that could only merge together, 3.8 on releasing it and proving that it can close a real issue, 1.5 on replacing the design."
    );
    expect(causes.periods.map((period) => [period.cause, period.hours])).toEqual([
      ["merge", 96],
      ["release", 48],
      ["rewrite", 36],
      ["release", 42],
    ]);
  });

  test("the first date keeps who gave it, and every link opens the record", () => {
    const causes = causesOf({ note: causesFile, source }, origin);
    expect([causes.firstDue, causes.firstDueBasis]).toEqual([
      "2026-01-10T23:59:00.000Z",
      causesFile.first_due_basis,
    ]);
    expect(causes.firstDueRef.href).toBe(`${origin}/issues/DEMO-1/comments/c-1`);
    expect(causes.periods[2]?.refs[0]?.href).toBe(`${origin}/issues/DEMO-1/asks/a-1`);
    expect(causes.periods[1]?.refs[0]?.href).toBe("https://github.com/acme/app/releases/tag/v1");
    expect([causes.asOf, causes.lead]).toEqual(["2026-01-20T06:00:00.000Z", causesFile.lead]);
  });
});

describe("milestonesOf", () => {
  test("each milestone has its own promised dates in time order; dates for the whole issue are apart", () => {
    const source = { label: "file", href: `${origin}/issues/NOTES-1/artifacts/file` };
    const milestones = milestonesOf({ note: milestonesFile, source }, origin);
    expect(
      milestones.items.map((item) => [
        item.id,
        item.doneAt,
        item.promises.map((p) => p.promisedFor),
      ])
    ).toEqual([
      ["m1", "2026-01-12T00:00:00.000Z", ["2026-01-08T00:00:00.000Z"]],
      ["m2", null, []],
    ]);
    expect(milestones.whole.map((item) => [item.milestone, item.promisedFor])).toEqual([
      ["whole", "2026-01-10T23:59:00.000Z"],
      ["m2", "2026-01-16T00:00:00.000Z"],
    ]);
    expect(milestones.items[0]?.ref?.href).toBe(`${origin}/issues/DEMO-1/comments/c-3`);
    expect(milestones.whole[0]?.ref.href).toBe(`${origin}/issues/DEMO-1/comments/c-5`);
  });

  test("a milestone starts at its own start record; the issue itself counts only for the first milestone", () => {
    const source = { label: "file", href: `${origin}/issues/NOTES-1/artifacts/file` };
    const item = (id: string, started_ref?: string | null) => ({
      id,
      name: `Milestone ${id}`,
      status: "done",
      started_at: "2026-01-01T00:00:00Z",
      ...(started_ref === undefined ? {} : { started_ref }),
      done_at: "2026-01-12T00:00:00Z",
    });
    const note = {
      ...milestonesFile,
      milestones: [
        item("m1", "dispatch://DEMO-1"),
        item("m2", "https://github.com/example-org/example-repo/pull/7"),
        item("m3", "dispatch://DEMO-1/comment/c-9"),
        item("m4", "dispatch://DEMO-1"),
        item("m5"),
      ],
      promises: [],
    };
    expect(milestonesOf({ note, source }, origin).items.map((m) => [m.id, m.startedAt])).toEqual([
      ["m1", "2026-01-01T00:00:00.000Z"],
      ["m2", "2026-01-01T00:00:00.000Z"],
      ["m3", "2026-01-01T00:00:00.000Z"],
      // Its start on record is only the issue's creation: no start of its own.
      ["m4", null],
      // An older note names no start record: its start stands as the note gives it.
      ["m5", "2026-01-01T00:00:00.000Z"],
    ]);
  });
});
