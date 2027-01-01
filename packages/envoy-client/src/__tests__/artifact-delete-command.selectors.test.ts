import { beforeEach, expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { ArtifactDeleteFixture } from "./artifact-delete-fixture";

const makeDirectory = temporaryDirectories("artifact-delete-command-selectors");

let fixture: ArtifactDeleteFixture;

beforeEach(() => {
  fixture = new ArtifactDeleteFixture(makeDirectory());
});

const collisionId = "ca24f538-8c7e-4185-9936-a92b52c92959";
const idSpellings = [
  collisionId,
  collisionId.toUpperCase(),
  collisionId.replaceAll("-", ""),
  `urn:uuid:${collisionId}`,
  `URN:UUID:${collisionId.replaceAll("-", "").toUpperCase()}`,
  `{${collisionId}}`,
  `{${collisionId.toUpperCase()}}`,
];
const idCases = (
  [
    ["--issue", "DSP-1", "DSP-1"],
    ["--project", "DSP", null],
  ] as const
).flatMap(([flag, owner, issue]) =>
  idSpellings.map((reference) => [flag, owner, issue, reference] as const)
);

test.each([
  ["DSP-1", "DSP-1"],
  ["DSP", null],
] as const)(
  "doc-read refuses an ID and a ref that name different fixture.documents (%s)",
  async (owner, issue) => {
    fixture.documents.push(
      {
        id: collisionId,
        slug: "real-id",
        name: "Real ID.md",
        kind: "doc",
        primary: false,
        issue,
        markdown: "# Real ID body",
      },
      {
        id: "alias-7",
        slug: collisionId,
        name: collisionId,
        kind: "doc",
        primary: false,
        issue,
        markdown: "# Alias body",
      }
    );
    const ref = `dispatch://${owner}/artifact/${collisionId}`;
    const ownerFlags = [issue === null ? "--project" : "--issue", owner];
    const byId = await fixture.run(["doc-read", ...ownerFlags, "--artifact", collisionId]);
    const byRef = await fixture.run(["doc-read", "--ref", ref]);
    expect(byId.code, byId.stdout).toBe(0);
    expect(byId.stdout).toContain("# Real ID body");
    expect(byRef.code, byRef.stdout).toBe(0);
    expect(byRef.stdout).toContain("# Alias body");
    fixture.requests = [];

    const result = await fixture.run([
      "doc-read",
      ...(issue === null ? ownerFlags : []),
      "--artifact",
      collisionId,
      "--ref",
      ref,
    ]);

    expect(result.code, result.stdout).not.toBe(0);
    expect(result.stdout).toContain(ref);
    expect(result.stdout).toContain(`--artifact ${collisionId}`);
    expect(result.stdout).toContain(`Real ID.md (${collisionId})`);
    expect(result.stdout).toContain("alias-7");
    expect(fixture.requests.filter((request) => request.includes("/text"))).toEqual([]);
  }
);

test("doc-read accepts both selectors when their ID and slug name the same document", async () => {
  fixture.documents.push({
    id: collisionId,
    slug: collisionId,
    name: "Same document.md",
    kind: "doc",
    primary: false,
    issue: "DSP-1",
    markdown: "# Same body",
  });
  const result = await fixture.run([
    "doc-read",
    "--artifact",
    collisionId,
    "--ref",
    `dispatch://DSP-1/artifact/${collisionId}`,
  ]);

  expect(result.code, result.stdout).toBe(0);
  expect(result.stdout).toContain("# Same body");
  expect(fixture.requests.filter((request) => request.includes("/text"))).toEqual([
    `GET /api/v1/artifacts/${collisionId}/text`,
  ]);
});

test("doc-read names the found slug and missing ID without reading the slug document", async () => {
  fixture.documents.push({
    id: "alias-7",
    slug: collisionId,
    name: "Canonical-only.md",
    kind: "doc",
    primary: false,
    issue: "DSP-1",
  });
  const ref = `dispatch://DSP-1/artifact/${collisionId}`;
  const result = await fixture.run(["doc-read", "--artifact", collisionId, "--ref", ref]);

  expect(result.code, result.stdout).not.toBe(0);
  expect(result.stdout).toContain(`--artifact ${collisionId} names no document`);
  expect(result.stdout).toContain(`--ref ${ref} names Canonical-only.md (alias-7)`);
  expect(fixture.requests.filter((request) => request.includes("/text"))).toEqual([]);
});

test.each(idCases)(
  "restore by ID ignores a live title matching the ID (%s %s, issue %s, spelling %s)",
  async (flag, owner, issue, reference) => {
    fixture.markedDeleteEnabled = true;
    const id = collisionId;
    fixture.documents.push(
      { id, slug: "witness-md", name: "Witness.md", kind: "doc", primary: false, issue },
      { id: "alias-7", slug: "alias-md", name: reference, kind: "doc", primary: false, issue }
    );
    fixture.deletedBefore(id);

    const restored = await fixture.run(["artifact-restore", flag, owner, "--artifact", reference]);

    expect(restored.code, restored.stdout).toBe(0);
    expect(fixture.stored(id).deleted).toBeUndefined();
    expect(fixture.requests.filter((request) => request.startsWith("POST "))).toEqual([
      `POST /api/v2/artifacts/${id}/restores`,
    ]);
  }
);

test("project read by ID ignores a deleted document whose slug matches the ID", async () => {
  const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
  const markdown = "# The live project document";
  fixture.documents.push(
    {
      id,
      slug: "witness-md",
      name: "Witness.md",
      kind: "doc",
      primary: false,
      issue: null,
      markdown,
    },
    { id: "alias-7", slug: id, name: id, kind: "doc", primary: false, issue: null }
  );
  fixture.deletedBefore("alias-7");

  const result = await fixture.run(["doc-read", "--project", "DSP", "--artifact", id]);

  expect(result.code, result.stdout).toBe(0);
  expect(result.stdout).toContain(markdown);
  expect(fixture.requests).not.toContain(`GET /api/v1/projects/DSP/artifacts/${id}`);
  expect(fixture.requests).toContain(`GET /api/v1/artifacts/${id}/text`);
  expect(fixture.stored("alias-7").deleted).toBeDefined();
});

test("project read of a full ID does not use the ambiguous filename route", async () => {
  const id = collisionId;
  const markdown = "# The exact ID";
  fixture.documents.push(
    { id, slug: "exact", name: "Exact.md", kind: "doc", primary: false, issue: null, markdown },
    { id: "alias-7", slug: `${id}-1`, name: id, kind: "doc", primary: false, issue: null },
    { id: "alias-8", slug: `${id}-2`, name: id, kind: "doc", primary: false, issue: null }
  );

  const result = await fixture.run(["doc-read", "--project", "DSP", "--artifact", id]);

  expect(result.code, result.stdout).toBe(0);
  expect(result.stdout).toContain(markdown);
  expect(fixture.requests).not.toContain(`GET /api/v1/projects/DSP/artifacts/${id}`);
  expect(fixture.requests).toContain(`GET /api/v1/artifacts/${id}/text`);
});

test("rename by marked ID refuses instead of mutating a live title alias", async () => {
  const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
  fixture.documents.push(
    { id, slug: "witness-md", name: "Witness.md", kind: "doc", primary: false, issue: "DSP-1" },
    { id: "alias-7", slug: "alias-md", name: id, kind: "doc", primary: false, issue: "DSP-1" }
  );
  fixture.deletedBefore(id);

  const renamed = await fixture.run([
    "artifact-rename",
    "--issue",
    "DSP-1",
    "--artifact",
    id,
    "--name",
    "New title.md",
  ]);

  expect(renamed.code).toBe(1);
  expect(renamed.stdout).toContain("ARTIFACT_DELETED:");
  expect(fixture.requests.some((request) => request.startsWith("PATCH "))).toBe(false);
});

test.each(idCases)(
  "a missing full ID cannot delete a namesake (%s %s, issue %s, spelling %s)",
  async (flag, owner, issue, reference) => {
    fixture.markedDeleteEnabled = true;
    fixture.documents.push({
      id: "alias-7",
      slug: collisionId,
      name: reference,
      kind: "doc",
      primary: false,
      issue,
    });

    const removed = await fixture.run(["artifact-delete", flag, owner, "--artifact", reference]);

    expect(removed.code, removed.stdout).toBe(1);
    expect(fixture.requests.some((request) => request.startsWith("DELETE "))).toBe(false);
    expect(fixture.stored("alias-7").deleted).toBeUndefined();
  }
);

test("a bare missing full ID cannot read a matching slug, but a canonical reference can", async () => {
  const id = "ca24f538-8c7e-4185-9936-a92b52c92959";
  fixture.documents.push({
    id: "alias-7",
    slug: id,
    name: id,
    kind: "doc",
    primary: false,
    issue: "DSP-1",
    markdown: "# This is a different document.",
  });

  const byId = await fixture.run(["doc-read", "--issue", "DSP-1", "--artifact", id]);
  expect(byId.code, byId.stdout).toBe(1);

  const bySlug = await fixture.run(["doc-read", "--ref", `dispatch://DSP-1/artifact/${id}`]);
  expect(bySlug.code, bySlug.stdout).toBe(0);
  expect(bySlug.stdout).toContain("# This is a different document.");
});
