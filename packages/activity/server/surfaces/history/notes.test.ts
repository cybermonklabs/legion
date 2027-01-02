import { describe, expect, test } from "bun:test";
import { milestonesOf, noteLink, noteSource, readNotes } from "./notes";

const origin = "https://dispatch.example.test";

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
  // Fails if an older version is read, or the issue's key does not fill the name.
  test("reads the latest version of the milestone file for the issue's key", async () => {
    const dispatch = fakeDispatch({ "why-demo-1-json": [{ wrong: true }, milestonesFile] });
    const notes = await readNotes(
      "DEMO-1",
      dispatch.read,
      { issue: "NOTES-1", slug: "why-{key}-json" },
      origin
    );
    expect(notes.unknowns).toEqual([]);
    expect(notes.milestones?.source).toEqual({
      label: "NOTES-1 why-demo-1-json v2",
      href: `${origin}/issues/NOTES-1/artifacts/why-demo-1-json`,
    });
    expect(dispatch.paths).toContain("/api/v1/issues/NOTES-1/artifacts/why-demo-1-json/versions/2");
    expect(notes.milestones?.note.milestones.length).toBe(2);
  });

  // Fails if a file not set up, missing or of the wrong form reads as no milestones.
  test("a file not set up, missing or of the wrong form is unknown with its reason", async () => {
    const wrong = await readNotes(
      "DEMO-1",
      fakeDispatch({ "why-demo-1-json": [{ wrong: true }] }).read,
      { issue: "NOTES-1", slug: "why-{key}-json" }
    );
    expect(wrong.milestones).toBeNull();
    expect(wrong.unknowns[0]?.what).toBe("Milestones traced by hand");
    expect(wrong.unknowns[0]?.reason).toStartWith("Dispatch did not return why-demo-1-json:");
    const unset = await readNotes("DEMO-1", fakeDispatch({}).read, null);
    expect(unset.unknowns).toEqual([
      { what: "Milestones traced by hand", reason: "No milestone file is set up." },
    ]);
  });
});

describe("milestonesOf", () => {
  test("each milestone keeps its done record and its link; the dates promised for it are not read onto the page", () => {
    const source = { label: "file", href: `${origin}/issues/NOTES-1/artifacts/file` };
    const milestones = milestonesOf({ note: milestonesFile, source }, origin);
    expect(milestones.items.map((item) => [item.id, item.doneAt])).toEqual([
      ["m1", "2026-01-12T00:00:00.000Z"],
      ["m2", null],
    ]);
    expect(milestones.items[0]?.ref?.href).toBe(`${origin}/issues/DEMO-1/comments/c-3`);
    expect(JSON.stringify(milestones)).not.toMatch(/promis|2026-01-08|2026-01-10T23|2026-01-16/);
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
