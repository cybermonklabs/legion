import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue, getArtifactText, getArtifactVersion } from "../api";
import { processHook } from "../witness/surfaces";
import type { DrawingFixture } from "./fixtures";

export const WITH_TREES = { "Dispatch-Trees": "1" } as const;

export type PublishedWrite =
  | {
      readonly accepted: true;
      readonly issueKey: string;
      readonly artifactId: string;
    }
  | { readonly accepted: false; readonly refusal: string };

export async function publishedWrite(
  project: string,
  title: string,
  markdown: string
): Promise<PublishedWrite> {
  try {
    const issue = await createIssue({ force: true, project, spec: markdown, title });
    return { accepted: true, artifactId: issue.primary_artifact_id, issueKey: issue.key };
  } catch (error) {
    return { accepted: false, refusal: error instanceof Error ? error.message : String(error) };
  }
}

export interface SeededDocument {
  readonly fixture: DrawingFixture;
  readonly issueKey: string;
  readonly artifactId: string;
  readonly version: number;
  readonly provenance:
    | { readonly via: "published" }
    | {
        readonly via: "hook";
        readonly published: PublishedWrite;
      };
}

export async function seedDocument(
  fixture: DrawingFixture,
  project: string,
  via: "published" | "hook"
): Promise<SeededDocument> {
  const published = await publishedWrite(project, `Drawn ${fixture.name}`, fixture.markdown);
  if (via === "published" && published.accepted) {
    return {
      artifactId: published.artifactId,
      fixture,
      issueKey: published.issueKey,
      provenance: { via: "published" },
      version: 1,
    };
  }
  const issue = await createIssue({ force: true, project, title: `Seeded ${fixture.name}` });
  const stored = await storeVersion(
    issue.primary_artifact_id,
    fixture.markdown,
    fixture.yjs_update_v1_b64
  );
  return {
    artifactId: issue.primary_artifact_id,
    fixture,
    issueKey: issue.key,
    provenance: {
      published,
      via: "hook",
    },
    version: stored.version.number,
  };
}

export async function storeVersion(
  artifactId: string,
  markdown: string,
  yjsUpdate?: string
): Promise<{ readonly version: { readonly number: number } }> {
  return postStoredVersion(artifactId, { markdown, yjs_update_v1_b64: yjsUpdate });
}

/** Stores markdown alone as a document's latest version and records no task count for it
 *  (`task_progress: "uncounted"`). The hook counts the tree a version is seeded from, and markdown
 *  sent with no tree that renders none (a line only the browser editor reads as a block of HTML,
 *  a link reference definition) has no tree, so a counted store of it is refused: a row whose
 *  text is such markdown, and which reads no task count, stores it here. */
export async function storeUncountedVersion(
  artifactId: string,
  markdown: string
): Promise<{ readonly version: { readonly number: number } }> {
  return postStoredVersion(artifactId, { markdown, task_progress: "uncounted" });
}

async function postStoredVersion(
  artifactId: string,
  body: Readonly<Record<string, unknown>>
): Promise<{ readonly version: { readonly number: number } }> {
  const path = `/api/v1/artifacts/${artifactId}/_test/stored-version`;
  const answer = await processHook("a", "POST", path, { body });
  const stored = answer.body as { version?: { number?: unknown } } | null;
  if (answer.status !== 200 || typeof stored?.version?.number !== "number") {
    throw new Error(`POST ${path} answered ${answer.status}: ${JSON.stringify(answer.body)}`);
  }
  return stored as { version: { number: number } };
}

export async function latestText(
  artifactId: string
): Promise<{ readonly markdown: string; readonly tree: DocumentJSON }> {
  const text = (await getArtifactText(artifactId, { headers: WITH_TREES })) as {
    markdown: string;
    markdown_tree?: DocumentJSON;
  };
  if (text.markdown_tree === undefined) {
    throw new Error(`the text read of ${artifactId} carried no markdown_tree`);
  }
  return { markdown: text.markdown, tree: text.markdown_tree };
}

export async function storedVersion(
  artifactId: string,
  number: number
): Promise<{ readonly markdown: string; readonly tree: DocumentJSON }> {
  const version = (await getArtifactVersion(artifactId, number, { headers: WITH_TREES })) as {
    markdown?: string;
    markdown_tree?: DocumentJSON;
  };
  if (version.markdown === undefined || version.markdown_tree === undefined) {
    throw new Error(`version ${number} of ${artifactId} carried no markdown and tree`);
  }
  return { markdown: version.markdown, tree: version.markdown_tree };
}
