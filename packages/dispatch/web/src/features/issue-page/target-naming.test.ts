import { beforeAll, expect, test } from "bun:test";
import type {
  Artifact,
  DisplayTree,
  IssueChild,
  IssueDetails,
  ReferenceTarget,
} from "@legion/contracts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { knownTo, namesOf } from "./projection-fixture";
import { knownIssueKeys, rowReferences, rowReferenceWords } from "./row-references";
import { targetNaming } from "./target-naming";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-1";

function artifact(id: string, slug: string, name: string, primary = false): Artifact {
  return {
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id,
    issue_key: KEY,
    kind: "doc",
    name,
    primary,
    project: "CORE",
    ref_key: `artifact:${id}`,
    session_id: null,
    slug,
    versions: [],
  };
}

function issueDetails(artifacts: readonly Artifact[]): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [...artifacts],
    assignee: null,
    blocked_by: [],
    needs: [],
    children: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    design_gates: [],
    due_date: null,
    external_links: [],
    key: KEY,
    labels: [],
    last_seq: 1,
    number: 1,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    decisions_artifact_id: "",
    primary_artifact_id: artifacts.find((one) => one.primary)?.id ?? "",
    verification_artifact_id: "",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    project: "CORE",
    progress: { children: null, tasks: null },
    rank: "U",
    referenced_by_count: null,
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    status: "todo",
    title: "The issue page draws one ordered body",
    updated_at: "2026-11-05T00:00:00Z",
  };
}

function readingOf(words: string): DisplayTree {
  return {
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}

test("an ambiguous short reference is published as ambiguous, and a gone target as gone", () => {
  const ambiguous = `dispatch://${KEY}/artifact/plan-md#b-abcd1234`;
  const gone = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const named = "dispatch://CORE-7";
  const title = "Read the names once";
  const reads = {
    issue: issueDetails([]),
    targets: [
      { ambiguous: true, gone: true, kind: "block", name: "", ref: ambiguous },
      { gone: true, kind: "block", name: "", ref: gone },
      { gone: false, kind: "issue", name: title, ref: named, status: "in_progress" },
    ] satisfies ReferenceTarget[],
  };

  const naming = targetNaming(reads);
  expect([...naming.ambiguous]).toEqual([ambiguous]);
  expect([...naming.gone]).toEqual([gone]);
  expect([...namesOf(reads)]).toEqual([[named, title]]);
  expect([...naming.statuses]).toEqual([[named, "in_progress"]]);
});

test("a block is named by its reading, whose line is the first one that holds words", () => {
  const ref = `dispatch://${KEY}/spec#b-r2`;
  const paragraph = (words: string): DisplayTree => ({
    content: [{ text: words, type: "text" }],
    type: "paragraph",
  });
  for (const [tree, line] of [
    [
      {
        content: [
          {
            content: [
              { marks: [{ type: "strong" }], text: "R2.", type: "text" },
              { text: " The second statement. It goes on.", type: "text" },
            ],
            type: "paragraph",
          },
        ],
        type: "doc",
      },
      "R2. The second statement. It goes on.",
    ],
    [
      {
        content: [{ type: "horizontal_rule" }, paragraph("Keep the model pure.")],
        type: "doc",
      },
      "Keep the model pure.",
    ],
    [
      {
        content: [
          { attrs: { level: 2 }, content: [{ text: "Keep it", type: "text" }], type: "heading" },
          paragraph("Keep the model pure."),
        ],
        type: "doc",
      },
      "Keep it",
    ],
  ] as const satisfies readonly (readonly [DisplayTree, string])[]) {
    const { lines } = knownTo({
      issue: issueDetails([]),
      targets: [
        { gone: false, kind: "block", name: ":::requirement{#r2}\nR2.\n:::", ref, text_tree: tree },
      ],
    });
    expect(lines.get(ref)).toBe(line);
  }
});

test("a block the read sends no words for is published as unnamed", () => {
  const bare = `dispatch://${KEY}/artifact/plan-md#b-t0`;
  const ruled = `dispatch://${KEY}/artifact/plan-md#b-t2`;
  const naming = targetNaming({
    issue: issueDetails([]),
    targets: [
      { gone: false, kind: "block", name: ":::plan_task{#t0}\nAdd the routes.\n:::", ref: bare },
      {
        gone: false,
        kind: "block",
        name: ":::plan_task{#t2}\n---\n:::",
        ref: ruled,
        text_tree: { content: [{ type: "horizontal_rule" }], type: "doc" },
      },
    ],
  });
  expect([...naming.unnamed]).toEqual([bare, ruled]);
  expect([...naming.readings]).toEqual([]);
});

test("a document of the issue carries its role word, and the title of the issue's spec is the issue's", () => {
  const spec = artifact("artifact-spec", "spec", "spec.md", true);
  const notes = artifact("artifact-notes", "notes-md", "Notes");
  const issue = issueDetails([spec, notes]);
  const whole = `dispatch://${KEY}/spec`;
  const other = `dispatch://${KEY}/artifact/notes-md`;
  const { readings } = targetNaming({
    issue,
    targets: [
      { gone: false, kind: "artifact", name: "spec.md", ref: whole },
      { gone: false, kind: "artifact", name: "Notes", ref: other },
    ],
  });
  expect(readings.get(whole)?.chipWord).toBe("Spec");
  expect(readings.get(other)?.chipWord).toBe("document");
});

test("an ask, a comment or a message is named by its citation, an issue by its title", () => {
  const issueRef = "dispatch://CORE-7";
  const title = "Load __init__.py first";
  const words = { ask: "question", comment: "comment", message: "message" } as const;
  for (const kind of ["ask", "comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const names = namesOf({
      issue: issueDetails([]),
      targets: [
        {
          author: { id: "alice", kind: "user" },
          gone: false,
          kind,
          name: "**Hold** the `deploy` until [the plan](https://example.com/plan) lands",
          ref,
        },
        { gone: false, kind: "issue", name: title, ref: issueRef },
      ],
    });
    expect([...names], kind).toEqual([
      [ref, `${KEY} · ${words[kind]} by alice`],
      [issueRef, title],
    ]);
  }
});

const TITLES: readonly (readonly [title: string, name: string])[] = [
  ["1. Migrate the table", "1. Migrate the table"],
  ["Add `x` flag", "Add `x` flag"],
  ["Fix <script> handling", "Fix <script> handling"],
  ["Follow dispatch://CORE-3 up", "Follow CORE-3 up"],
  ["1. Fix `x` for dispatch://CORE-3/spec#b-r1", "1. Fix `x` for CORE-3 spec block"],
  ["Migrate the table\n- then drop it", "Migrate the table - then drop it"],
  ["  Migrate   the\n\ntable  ", "Migrate the table"],
  [
    `${"a".repeat(225)} dispatch://CORE-3/spec#b-r1 then dispatch://CORE-4 up`,
    `${"a".repeat(225)} CORE-3 spec block then CORE-4 up`,
  ],
];

function childIssue(key: string, title: string): IssueChild {
  return {
    active_at: "2026-11-05T00:00:00Z",
    blockers: [],
    external_links: [],
    key,
    status: "todo",
    subtree_done: 0,
    subtree_total: 0,
    title,
  };
}

test("the issue and a child issue are named by their whole titles, in a row's link too", () => {
  const own = `dispatch://${KEY}`;
  const cited = "dispatch://CORE-2";
  for (const [title, name] of TITLES) {
    const head = [...title].slice(0, 240).join("");
    const reads = {
      issue: { ...issueDetails([]), children: [childIssue("CORE-2", title)], title },
      targets: [
        { gone: false, kind: "issue", name: head, ref: own, status: "in_progress" },
        { gone: false, kind: "issue", name: head, ref: cited, status: "in_progress" },
      ] satisfies ReferenceTarget[],
    };
    const names = namesOf(reads);
    expect([...names], title).toEqual([
      [own, name],
      [cited, name],
    ]);
    const statuses = targetNaming(reads).statuses;
    expect([...statuses], title).toEqual([
      [own, "in_progress"],
      [cited, "in_progress"],
    ]);
    const links = rowReferences(`See ${cited} first.`, knownIssueKeys(names));
    expect(
      links.map((link) => rowReferenceWords(link, { names, statuses }, KEY)),
      title
    ).toEqual([{ key: "CORE-2", status: "in_progress", title: name }]);
  }
});

test("a deleted comment or message is published by its delete, and a post that stands is not", () => {
  const deletion = { at: "2026-11-05T12:00:00Z", by: { id: "alice", kind: "user" } } as const;
  for (const kind of ["comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const standing = `dispatch://${KEY}/${kind}/${kind}-8`;
    const reads = {
      issue: issueDetails([]),
      targets: [
        {
          deleted_at: deletion.at,
          deleted_by: deletion.by,
          edited_at: "2026-11-05T11:00:00Z",
          gone: false,
          kind,
          name: "Hold the deploy until Friday.",
          ref,
        },
        {
          deleted_at: deletion.at,
          deleted_by: deletion.by,
          gone: true,
          kind: "block",
          name: "",
          ref: `${ref}#b-p1`,
        },
        { gone: false, kind, name: "Ship it.", ref: standing },
      ] satisfies ReferenceTarget[],
    };

    const naming = targetNaming(reads);
    expect([...namesOf(reads)], kind).toEqual([
      [ref, `${KEY} · ${kind} · Deleted by alice`],
      [standing, `${KEY} · ${kind}`],
    ]);
    expect([...naming.deleted], kind).toEqual([[ref, deletion]]);
    expect([...naming.edited], kind).toEqual([]);
  }
});

test("an edited comment, message or block of one is published as edited", () => {
  const block = `dispatch://${KEY}/comment/comment-9#b-p1`;
  const unedited = `dispatch://${KEY}/comment/comment-8`;
  for (const kind of ["comment", "message"] as const) {
    const ref = `dispatch://${KEY}/${kind}/${kind}-9`;
    const reads = {
      issue: issueDetails([]),
      targets: [
        {
          author: { id: "alice", kind: "user" },
          edited_at: "2026-11-05T11:00:00Z",
          gone: false,
          kind,
          name: "**Hold** it.",
          ref,
        },
        {
          edited_at: "2026-11-05T11:00:00Z",
          gone: false,
          kind: "block",
          name: "Hold the deploy.",
          ref: block,
          text_tree: readingOf("Hold the deploy."),
        },
        {
          author: { id: "bob", kind: "user" },
          gone: false,
          kind: "comment",
          name: "Ship it.",
          ref: unedited,
        },
      ] satisfies ReferenceTarget[],
    };

    const naming = targetNaming(reads);
    expect([...namesOf(reads)], kind).toEqual([
      [ref, `${KEY} · ${kind} by alice`],
      [block, `${KEY} · block of a comment`],
      [unedited, `${KEY} · comment by bob`],
    ]);
    expect([...naming.edited], kind).toEqual([ref, block]);
    const [link] = rowReferences(`see ${ref}`, [], naming.ambiguous);
    if (link === undefined) throw new Error("the text holds one reference");
    expect(
      rowReferenceWords(
        link,
        { edited: naming.edited, names: namesOf(reads), statuses: naming.statuses },
        undefined
      ),
      kind
    ).toEqual({ key: undefined, words: `${KEY} · ${kind} by alice · edited` });
  }
});
