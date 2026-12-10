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
 *    tree. The near set records no update, so its tree is written into one here, element by
 *    element as y-prosemirror writes a ProseMirror node (`prosemirrorToYXmlFragment`). A version
 *    the hook stores is fixture provenance and says nothing of what a writer accepts.
 *
 *  The hook runs on Dispatch A alone: the round-robin proxy sends every `/_test/` request to both
 *  processes (`e2e/round-robin-proxy.ts`), which would store the version twice, and the pinned
 *  build B has no such hook. So it is called on A's own port with the dashboard's `Host`, as
 *  `e2e/witness/surfaces.ts` calls a process's hooks. */

import { request } from "node:http";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { baseUrl, createIssue, e2eAgentToken, getArtifactText, getArtifactVersion } from "../api";
import { harnessPorts } from "../harness-ports";
import { harnessProcessCount } from "../harness-processes";
import { FRAGMENT } from "../witness/shadow";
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
        readonly yjs: "generator update" | "written from the generator's tree";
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
  const yjs = fixture.yjs ?? yjsUpdateOf(fixture.tree);
  const version = await storeVersion(issue.primary_artifact_id, fixture.markdown, yjs);
  return {
    artifactId: issue.primary_artifact_id,
    fixture,
    issueKey: issue.key,
    provenance: {
      published,
      via: "hook",
      yjs: fixture.yjs === undefined ? "written from the generator's tree" : "generator update",
    },
    version,
  };
}

/** Stores `markdown` byte for byte as a version of the document `artifactId`, with `yjs`, a
 *  document's whole state in base64, as its live tree where one is given; answers the version's
 *  number. Called on Dispatch A's own port (the head of this file). */
export async function storeVersion(
  artifactId: string,
  markdown: string,
  yjs?: string
): Promise<number> {
  const path = `/api/v1/artifacts/${artifactId}/_test/stored-version`;
  const answer = await postHookOnA(
    path,
    yjs === undefined ? { markdown } : { markdown, yjs_update_v1_b64: yjs }
  );
  const stored = JSON.parse(answer) as { version?: { number?: unknown } };
  const number = stored.version?.number;
  if (typeof number !== "number") throw new Error(`POST ${path} answered no version: ${answer}`);
  return number;
}

/** POSTs `body` as JSON, authenticated as the suite's agent, to the test hook at `path` on
 *  Dispatch A's own port with the dashboard's `Host` (the head of this file), and answers the
 *  text of its 200 answer; any other status throws, naming the path and the answer. */
export async function postHookOnA(path: string, body: object): Promise<string> {
  const ports = harnessPorts();
  const port = harnessProcessCount === 1 ? ports.dispatch.port : ports.dispatchA.port;
  const sent = JSON.stringify(body);
  const { promise, reject, resolve } = Promise.withResolvers<{ status: number; text: string }>();
  const call = request(
    {
      headers: {
        Authorization: `Bearer ${e2eAgentToken}`,
        "Content-Length": Buffer.byteLength(sent),
        "Content-Type": "application/json",
        Host: new URL(baseUrl).host,
      },
      host: "127.0.0.1",
      method: "POST",
      path,
      port,
      timeout: 30_000,
    },
    (response) => {
      let text = "";
      response.setEncoding("utf8");
      response.on("data", (chunk: string) => {
        text += chunk;
      });
      response.on("end", () => resolve({ status: response.statusCode ?? 0, text }));
      response.on("error", reject);
    }
  );
  call.on("timeout", () => call.destroy(new Error(`POST ${path} timed out`)));
  call.on("error", reject);
  call.end(sent);
  const answer = await promise;
  if (answer.status !== 200) {
    throw new Error(`POST ${path} answered ${answer.status}: ${answer.text}`);
  }
  return answer.text;
}

/** The whole state, in base64, of a Yjs document whose `prosemirror` fragment holds `tree`, each
 *  node written as y-prosemirror writes one (`prosemirrorToYXmlFragment`): an element named by
 *  the node's type with each attribute that is not null, and each run of text nodes as one text
 *  whose formatting is its marks. */
function yjsUpdateOf(tree: DocumentJSON): string {
  const elementOf = (node: DocumentJSON): Y.XmlElement => {
    const element = new Y.XmlElement(node.type);
    // y-prosemirror stores an attribute's value as it is - a boolean `checked` included - which
    // the generic of `Y.XmlElement` does not spell.
    const attributes = element as unknown as { setAttribute(name: string, value: unknown): void };
    for (const [key, value] of Object.entries(node.attrs ?? {})) {
      if (value !== null && value !== undefined) attributes.setAttribute(key, value);
    }
    element.insert(0, childrenOf(node.content ?? []));
    return element;
  };
  const childrenOf = (nodes: readonly DocumentJSON[]): (Y.XmlElement | Y.XmlText)[] => {
    const children: (Y.XmlElement | Y.XmlText)[] = [];
    let run: DocumentJSON[] = [];
    const endRun = (): void => {
      if (run.length === 0) return;
      const text = new Y.XmlText();
      text.applyDelta(
        run.map((node) => ({
          attributes: Object.fromEntries(
            (node.marks ?? []).map((mark) => [mark.type, mark.attrs ?? {}])
          ),
          insert: node.text ?? "",
        }))
      );
      children.push(text);
      run = [];
    };
    for (const node of nodes) {
      if (node.type === "text") {
        run.push(node);
        continue;
      }
      endRun();
      children.push(elementOf(node));
    }
    endRun();
    return children;
  };
  const doc = new Y.Doc();
  doc.getXmlFragment(FRAGMENT).insert(0, childrenOf(tree.content ?? []));
  return Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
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
