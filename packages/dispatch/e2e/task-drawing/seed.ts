/** How the task-comment drawing rows put a fixture into Dispatch, and read back what the server
 *  stored and answers for it.
 *
 *  A document is seeded one of two ways, and the row records which:
 *
 *  - `published`: the real write a person or agent makes, `POST /api/v1/issues` with the file as
 *    its spec. Its tree is the one the server's own parse writes into the document's live tree,
 *    and its version is the one the server writes.
 *  - `hook`: for a shape the published write refuses, or a row that needs the fixture's own block
 *    ids on two builds, the published write's answer is recorded first, and then the authenticated
 *    test hook `POST /api/v1/artifacts/{id}/_test/stored-version` (`api/stored_version_hook.go`,
 *    mounted only under `DISPATCH_TEST_HOOKS=1`) stores the file's exact bytes as a version of an
 *    issue created with no spec, with the Yjs update the generator recorded as the document's live
 *    tree. Both the corpus and the near set carry that update. A version the hook stores is
 *    fixture provenance and says nothing of what a writer accepts.
 *
 *  The hook runs on Dispatch A alone: the round-robin proxy sends every `/_test/` request to both
 *  processes (`e2e/round-robin-proxy.ts`), which would store the version twice, and the pinned
 *  build B has no such hook. So it is called on A's own port with the dashboard's `Host`, through
 *  `processHook` or `hookAt` with the fleet's target (`e2e/witness/surfaces.ts`). */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createIssue, getArtifactText, getArtifactVersion } from "../api";
import { type HookTarget, hookAt, processHook } from "../witness/surfaces";
import type { DrawingFixture } from "./fixtures";

/** The header that asks Dispatch for the display tree of every stored text it answers with. */
export const WITH_TREES = { "Dispatch-Trees": "1" } as const;

/** What a published write answered: the issue it made, or the refusal it gave. */
export type PublishedWrite =
  | {
      readonly accepted: true;
      readonly issueKey: string;
      readonly artifactId: string;
    }
  | { readonly accepted: false; readonly refusal: string };

/** The real write of `markdown` as an issue's spec, answered as accepted or refused. */
export async function publishedWrite(
  project: string,
  title: string,
  markdown: string
): Promise<PublishedWrite> {
  try {
    // Rows write one fixture more than once. Without `force`, a later write's possible-duplicate
    // refusal would be recorded here as the write refusing the fixture's text.
    const issue = await createIssue({ force: true, project, spec: markdown, title });
    return { accepted: true, artifactId: issue.primary_artifact_id, issueKey: issue.key };
  } catch (error) {
    return { accepted: false, refusal: error instanceof Error ? error.message : String(error) };
  }
}

/** A document a row draws, with how it came to hold its fixture. */
export interface SeededDocument {
  readonly fixture: DrawingFixture;
  readonly issueKey: string;
  readonly artifactId: string;
  /** The version holding the fixture's bytes. */
  readonly version: number;
  readonly provenance:
    | { readonly via: "published" }
    | {
        readonly via: "hook";
        readonly published: PublishedWrite;
      };
}

/** Seeds `fixture` as a document of `project`: by its published write where that is accepted and
 *  `via` is `published`, and by the test hook otherwise (the head of this file). */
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

/** Stores fixture bytes and the generator's whole Yjs state on Dispatch A's own listener. */
export async function storeVersion(
  artifactId: string,
  markdown: string,
  yjsUpdate?: string,
  target?: HookTarget
): Promise<{ readonly version: { readonly number: number } }> {
  return postStoredVersion(artifactId, { markdown, yjs_update_v1_b64: yjsUpdate }, target);
}

/** Stores markdown alone as a document's latest version and records no task count for it
 *  (`task_progress: "uncounted"`). The hook counts the tree a version is seeded from, and markdown
 *  sent with no tree that renders none (block HTML, a link reference definition) has no tree, so
 *  a counted store of it is refused: a row whose text is such markdown, and which reads no task
 *  count, stores it here. */
export async function storeUncountedVersion(
  artifactId: string,
  markdown: string
): Promise<{ readonly version: { readonly number: number } }> {
  return postStoredVersion(artifactId, { markdown, task_progress: "uncounted" });
}

async function postStoredVersion(
  artifactId: string,
  body: Readonly<Record<string, unknown>>,
  target?: HookTarget
): Promise<{ readonly version: { readonly number: number } }> {
  const path = `/api/v1/artifacts/${artifactId}/_test/stored-version`;
  const options = { body };
  const answer =
    target === undefined
      ? await processHook("a", "POST", path, options)
      : await hookAt(target, "POST", path, options);
  const stored = answer.body as { version?: { number?: unknown } } | null;
  if (answer.status !== 200 || typeof stored?.version?.number !== "number") {
    throw new Error(`POST ${path} answered ${answer.status}: ${JSON.stringify(answer.body)}`);
  }
  return stored as { version: { number: number } };
}

/** The document's live text as the dashboard reads it, with its display tree (`DisplayLatest`). */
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

/** Version `number` of the document as stored, with its display tree (`DisplayVersion`). */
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
