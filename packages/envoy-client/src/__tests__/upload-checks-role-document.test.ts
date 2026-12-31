import { describe, expect, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { artifactKindConflictRule } from "@legion/contracts";
import { artifactNameExistsProblem } from "../dispatch-commands/upload-checks";

const OWNER = "issue DSP-1";

function heldArtifact(
  slug: string,
  name: string,
  kind: Artifact["kind"],
  issueKey: string | null,
  token?: string
): Artifact {
  return {
    id: `artifact-${slug}`,
    issue_key: issueKey,
    project: "DSP",
    session_id: null,
    ref_key: `${issueKey ?? "DSP"}/${slug}`,
    slug,
    name,
    kind,
    primary: false,
    created_by: { kind: "session", id: "ses-0" },
    created_at: "2026-11-24T00:00:00Z",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [{ kind: "session", id: "ses-0" }],
        created_at: "2026-11-24T00:00:00Z",
        ...(token === undefined ? {} : { token }),
      },
    ],
  };
}

const problemOver = (held: Artifact, upload: Artifact["kind"]) =>
  artifactNameExistsProblem(held, held.versions?.at(-1), OWNER, upload);

const TOKEN = `sha256:${"a".repeat(64)}`;

const ROLE_DOCUMENTS = [
  ["plan-md", "plan.md"],
  ["verification-md", "verification.md"],
] as const;

const HELD_AS = [
  ["a file whose version states a token", "file", TOKEN],
  ["a file whose version states no token", "file", undefined],
  ["a picture whose version states a token", "image", TOKEN],
] as const;

describe("artifactNameExistsProblem for a Markdown upload over an issue's role document held as a file", () => {
  // If this test fails because it is brittle, delete it.
  test.each(
    ROLE_DOCUMENTS.flatMap(([slug, name]) =>
      HELD_AS.map(([label, kind, token]) => [slug, label, name, kind, token] as const)
    )
  )("%s held as %s advises --force alone and no other name", (slug, _label, name, kind, token) => {
    const text = problemOver(heldArtifact(slug, name, kind, "DSP-1", token), "doc");
    expect(text).toStartWith(
      `${OWNER} already holds ${name} (slug ${slug}, kind ${kind}) at version 1, which session ses-0 wrote.`
    );
    expect(text).toContain("(--force) alone");
    expect(text).toContain(`next version and makes the ${kind === "image" ? "picture" : "file"}`);
    expect(text).not.toContain("--precondition-json");
    expect(text).not.toContain("sha256:");
    expect(text).not.toContain("another name");
    expect(text).not.toContain("with force or without");
    expect(text).not.toContain("doc-edit");
  });
});

describe("artifactNameExistsProblem for every other upload of another kind than the name holds", () => {
  // If this test fails because it is brittle, delete it.
  test.each([
    [
      "a Markdown upload over a project's plan-md held as a file",
      heldArtifact("plan-md", "plan.md", "file", null, TOKEN),
      "doc",
    ],
    [
      "a Markdown upload over an issue's notes-md held as a file",
      heldArtifact("notes-md", "notes.md", "file", "DSP-1", TOKEN),
      "doc",
    ],
    [
      "a file over an issue's plan-md held as a document",
      heldArtifact("plan-md", "plan.md", "doc", "DSP-1"),
      "file",
    ],
    [
      "a picture over an issue's plan-md held as a document",
      heldArtifact("plan-md", "plan.md", "doc", "DSP-1"),
      "image",
    ],
  ] as const)("%s is told to take another name", (_label, held, upload) => {
    const text = problemOver(held, upload);
    expect(text).toEndWith(` ${artifactKindConflictRule(held.kind, upload)}`);
    expect(text).toContain("Choose another name.");
    expect(text).not.toContain("--force");
  });
});
